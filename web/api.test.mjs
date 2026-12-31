import test from "node:test";
import assert from "node:assert/strict";
import { apiRequest } from "./api.mjs";

function jsonResponse(body, status = 200) {
  return {
    ok: status >= 200 && status < 300,
    status,
    headers: new Headers({ "content-type": "application/json" }),
    json: async () => body,
  };
}

function abortError() {
  return new DOMException("The operation was aborted", "AbortError");
}

test("normal JSON responses and request defaults stay unchanged", async () => {
  const payload = { capture: { phase: "streaming" }, version: "1.2.3" };
  let request;
  const fakeFetch = async (url, init) => {
    request = { url, init };
    return jsonResponse(payload);
  };

  assert.deepEqual(await apiRequest("./api/v1/status", {}, fakeFetch), payload);
  assert.equal(request.url, "./api/v1/status");
  assert.equal(request.init.credentials, "same-origin");
  assert.equal(request.init.headers.Accept, "application/json");
  assert.equal(request.init.headers["X-AirTV-Client"], "web");
});

test("custom headers preserve required client and JSON headers", async () => {
  let requestHeaders;
  const fakeFetch = async (url, init) => {
    requestHeaders = init.headers;
    return jsonResponse({ ok: true });
  };

  await apiRequest("./api/v1/config", {
    method: "POST",
    body: JSON.stringify({}),
    headers: { "X-Request-ID": "request-1" },
  }, fakeFetch);

  assert.deepEqual(requestHeaders, {
    Accept: "application/json",
    "X-AirTV-Client": "web",
    "Content-Type": "application/json",
    "X-Request-ID": "request-1",
  });
});

test("HTTP errors keep the backend code and message", async () => {
  const fakeFetch = async () => jsonResponse({
    error: { code: "remote_busy", message: "上一按键仍在发送" },
  }, 409);

  await assert.rejects(
    apiRequest("./api/v1/remote/actions", { method: "POST" }, fakeFetch),
    (err) => {
      assert.equal(err.status, 409);
      assert.equal(err.code, "remote_busy");
      assert.equal(err.message, "上一按键仍在发送");
      return true;
    }
  );
});

test("a never-settling request aborts after timeoutMs and the next request can run", async () => {
  let calls = 0;
  let firstSignal;
  const fakeFetch = (url, init) => {
    calls += 1;
    if (calls > 1) {
      return Promise.resolve(jsonResponse({ ready: true }));
    }
    firstSignal = init.signal;
    return new Promise((resolve, reject) => {
      if (!init.signal) return;
      init.signal.addEventListener("abort", () => reject(abortError()), { once: true });
    });
  };

  let guardTimer;
  const guard = new Promise((resolve, reject) => {
    guardTimer = setTimeout(() => reject(new Error("request was not aborted")), 100);
  });
  try {
    await assert.rejects(
      Promise.race([
        apiRequest("./api/v1/status", { timeoutMs: 5 }, fakeFetch),
        guard,
      ]),
      { code: "network_error" }
    );
  } finally {
    clearTimeout(guardTimer);
  }

  assert.equal(firstSignal.aborted, true);
  assert.deepEqual(
    await apiRequest("./api/v1/status", { timeoutMs: 5 }, fakeFetch),
    { ready: true }
  );
  assert.equal(calls, 2);
});

test("an external AbortSignal still cancels a request with a timeout", async () => {
  const external = new AbortController();
  let requestSignal;
  const fakeFetch = (url, init) => {
    requestSignal = init.signal;
    return new Promise((resolve, reject) => {
      if (init.signal.aborted) {
        reject(abortError());
        return;
      }
      init.signal.addEventListener("abort", () => reject(abortError()), { once: true });
    });
  };

  const request = apiRequest(
    "./api/v1/status",
    { signal: external.signal, timeoutMs: 1000 },
    fakeFetch
  );
  external.abort();

  await assert.rejects(request, { code: "network_error" });
  assert.equal(requestSignal.aborted, true);
});

test("the timeout remains armed through JSON parsing", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  let requestSignal;
  const fakeFetch = async (url, init) => {
    requestSignal = init.signal;
    return {
      ok: true,
      status: 200,
      headers: new Headers({ "content-type": "application/json" }),
      json: () => new Promise((resolve, reject) => {
        init.signal.addEventListener("abort", () => reject(abortError()), { once: true });
      }),
    };
  };

  const request = apiRequest("./api/v1/status", { timeoutMs: 10 }, fakeFetch);
  await new Promise(setImmediate);

  t.mock.timers.tick(10);
  assert.equal(requestSignal.aborted, true);
  await assert.rejects(request, { code: "network_error" });
});

test("the timeout is cleared after JSON parsing finishes", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  let parseBody;
  let requestSignal;
  const payload = { ready: true };
  const fakeFetch = async (url, init) => {
    requestSignal = init.signal;
    return {
      ok: true,
      status: 200,
      headers: new Headers({ "content-type": "application/json" }),
      json: () => new Promise((resolve) => {
        parseBody = resolve;
      }),
    };
  };

  const request = apiRequest("./api/v1/status", { timeoutMs: 10 }, fakeFetch);
  await new Promise(setImmediate);

  parseBody(payload);
  assert.deepEqual(await request, payload);

  t.mock.timers.tick(20);
  assert.equal(requestSignal.aborted, false);
});

test("setup failures remove an external abort listener", async (t) => {
  const listeners = new Set();
  const externalSignal = {
    aborted: false,
    addEventListener(type, listener) {
      listeners.add(listener);
    },
    removeEventListener(type, listener) {
      listeners.delete(listener);
    },
  };
  t.mock.method(globalThis, "setTimeout", () => {
    throw new Error("timer setup failed");
  });

  await assert.rejects(
    apiRequest("./api/v1/status", {
      signal: externalSignal,
      timeoutMs: 5,
    }, async () => jsonResponse({ ok: true })),
    /timer setup failed/
  );
  assert.equal(listeners.size, 0);
});
