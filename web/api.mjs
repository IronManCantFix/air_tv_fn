const CLIENT_HEADER = { "X-AirTV-Client": "web" };

function networkError() {
  const err = new Error("网络请求失败，请检查 NAS 服务是否在线");
  err.code = "network_error";
  return err;
}

export async function apiRequest(url, options = {}, fetchImpl = globalThis.fetch) {
  const { timeoutMs, signal: externalSignal, ...requestOptions } = options;
  const controller = new AbortController();
  const abortFromExternal = () => controller.abort(externalSignal.reason);
  let timer = null;
  try {
    if (externalSignal) {
      if (externalSignal.aborted) {
        abortFromExternal();
      } else {
        externalSignal.addEventListener("abort", abortFromExternal, { once: true });
      }
    }
    if (timeoutMs !== undefined) {
      timer = setTimeout(() => controller.abort(), timeoutMs);
    }
    const init = {
      credentials: "same-origin",
      ...requestOptions,
      headers: {
        Accept: "application/json",
        ...CLIENT_HEADER,
        ...(requestOptions.body ? { "Content-Type": "application/json" } : {}),
        ...(requestOptions.headers || {}),
      },
      signal: controller.signal,
    };
    let resp;
    try {
      resp = await fetchImpl(url, init);
    } catch {
      throw networkError();
    }

    let data = null;
    const contentType = resp.headers.get("content-type") || "";
    if (contentType.includes("application/json")) {
      try {
        data = await resp.json();
      } catch {
        if (controller.signal.aborted) {
          throw networkError();
        }
        data = null;
      }
    }

    if (!resp.ok) {
      const errObj = data && data.error ? data.error : null;
      const err = new Error(
        (errObj && errObj.message) || `请求失败（HTTP ${resp.status}）`
      );
      err.status = resp.status;
      err.code = (errObj && errObj.code) || `http_${resp.status}`;
      throw err;
    }
    return data;
  } finally {
    if (timer !== null) {
      clearTimeout(timer);
    }
    if (externalSignal) {
      externalSignal.removeEventListener("abort", abortFromExternal);
    }
  }
}
