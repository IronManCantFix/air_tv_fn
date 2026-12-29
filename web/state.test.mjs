import test from "node:test";
import assert from "node:assert/strict";
import {
  statusLabel,
  statusTone,
  remoteAvailability,
  formatCapture,
  remoteErrorMessage,
} from "./state.mjs";

test("TestStatusLabel", () => {
  assert.equal(statusLabel("stopped"), "已停止");
  assert.equal(statusLabel("connecting"), "连接中");
  assert.equal(statusLabel("awaiting_authorization"), "等待电视确认");
  assert.equal(statusLabel("starting"), "启动中");
  assert.equal(statusLabel("streaming"), "实时");
  assert.equal(statusLabel("screen_off"), "电视已息屏");
  assert.equal(statusLabel("backoff"), "重连中");
  assert.equal(statusLabel("offline"), "电视离线");
  assert.equal(statusLabel("error"), "异常");
  assert.notEqual(statusLabel("error"), "加载中");
  assert.notEqual(statusLabel("unknown_state"), "加载中");

  // Also supports passing a full status object.
  assert.equal(statusLabel({ capture: { phase: "streaming" } }), "实时");
  assert.equal(statusLabel({ phase: "awaiting_authorization" }), "等待电视确认");

  // Tone classification
  assert.equal(statusTone("streaming"), "ok");
  assert.equal(statusTone("awaiting_authorization"), "warn");
  assert.equal(statusTone("screen_off"), "warn");
  assert.equal(statusTone("error"), "error");
  assert.equal(statusTone("offline"), "error");
  assert.equal(statusTone("stopped"), "neutral");
});

test("TestRemoteAvailability", () => {
  assert.equal(remoteAvailability(null), false);
  assert.equal(remoteAvailability(undefined), false);
  assert.equal(remoteAvailability({ configured: false, actions: [{ action: "power" }] }), false);
  assert.equal(remoteAvailability({ configured: true, actions: [] }), false);
  assert.equal(remoteAvailability({ configured: true }), false);
  assert.equal(
    remoteAvailability({
      configured: true,
      actions: [{ action: "power", label: "电源", group: "top", enabled: true }],
    }),
    true
  );
});

test("TestFormatCapture", () => {
  assert.equal(formatCapture(null), "--");
  assert.equal(formatCapture({}), "--");
  assert.equal(formatCapture({ resolution: "1080P", fps: 30 }), "1080P · 30 FPS");
  assert.equal(formatCapture({ resolution: "720P", fps: 25 }), "720P · 25 FPS");
  assert.equal(
    formatCapture({ resolution: "1080P", fps: 30, actualWidth: 1920, actualHeight: 1080 }),
    "1080P · 30 FPS (1920×1080)"
  );
  assert.equal(
    formatCapture({ resolution: "4K", fps: 15, actual_width: 3840, actual_height: 2160 }),
    "4K · 15 FPS (3840×2160)"
  );
});

test("TestRemoteErrorMessage", () => {
  assert.match(remoteErrorMessage("remote_not_configured"), /未配置/);
  assert.match(remoteErrorMessage("ha_unreachable"), /无法连接 Home Assistant/);
  assert.match(remoteErrorMessage("ha_unauthorized"), /令牌无效/);
  assert.match(remoteErrorMessage("ha_timeout"), /8 秒内响应/);
  assert.match(remoteErrorMessage("ha_timeout"), /无法确认/);
  assert.match(remoteErrorMessage("ha_entity_not_found"), /遥控实体不存在/);
  assert.match(remoteErrorMessage("ha_bad_request"), /拒绝该按键选项/);
  assert.match(remoteErrorMessage("remote_busy"), /正在发送|仍在发送/);
  assert.match(remoteErrorMessage("remote_invalid_action"), /不支持/);
  assert.match(remoteErrorMessage("ha_error"), /Home Assistant 返回错误/);
  assert.equal(remoteErrorMessage("unexpected_code", "自定义错误"), "自定义错误");
  assert.equal(remoteErrorMessage("unexpected_code"), "Home Assistant 返回错误");
});
