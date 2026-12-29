const STATUS_LABELS = {
  stopped: "已停止",
  connecting: "连接中",
  awaiting_authorization: "等待电视确认",
  starting: "启动中",
  streaming: "实时",
  screen_off: "电视已息屏",
  backoff: "重连中",
  offline: "电视离线",
  error: "异常",
  unconfigured: "未配置",
};

const REMOTE_ERROR_MESSAGES = {
  remote_not_configured: "遥控器未配置，请先填写 HA 地址和令牌",
  remote_invalid_action: "不支持该遥控按键，请刷新页面后重试",
  remote_busy: "上一个遥控命令仍在发送，请稍候再试",
  ha_unreachable: "无法连接 Home Assistant，请检查地址和网络",
  ha_unauthorized: "Home Assistant 令牌无效，请重新设置",
  ha_timeout: "Home Assistant 未在 8 秒内响应；电视是否收到命令无法确认",
  ha_entity_not_found: "遥控实体不存在，请检查 HA 实体映射",
  ha_bad_request: "Home Assistant 拒绝该按键选项，请检查实体键表是否一致",
  ha_error: "Home Assistant 返回错误",
};

function extractPhase(input) {
  if (typeof input === "string") {
    return input;
  }
  if (input && typeof input === "object") {
    if (input.capture && typeof input.capture.phase === "string") {
      return input.capture.phase;
    }
    if (typeof input.phase === "string") {
      return input.phase;
    }
    if (typeof input.state === "string") {
      return input.state;
    }
  }
  return "";
}

export function statusLabel(phase) {
  const key = extractPhase(phase);
  if (Object.prototype.hasOwnProperty.call(STATUS_LABELS, key)) {
    return STATUS_LABELS[key];
  }
  return "状态未知";
}

export function statusTone(phase) {
  const key = extractPhase(phase);
  if (key === "streaming") {
    return "ok";
  }
  if (
    key === "connecting" ||
    key === "starting" ||
    key === "backoff" ||
    key === "awaiting_authorization" ||
    key === "screen_off"
  ) {
    return "warn";
  }
  if (key === "error" || key === "offline") {
    return "error";
  }
  return "neutral";
}

export function remoteAvailability(remote) {
  return Boolean(
    remote &&
      remote.configured &&
      Array.isArray(remote.actions) &&
      remote.actions.length > 0
  );
}

export function formatCapture(capture) {
  if (!capture || typeof capture !== "object") {
    return "--";
  }
  const parts = [];
  if (capture.resolution) {
    parts.push(String(capture.resolution));
  }
  if (typeof capture.fps === "number" && capture.fps > 0) {
    parts.push(`${capture.fps} FPS`);
  }
  let text = parts.join(" · ");
  const actualW = Number(capture.actualWidth ?? capture.actual_width ?? 0);
  const actualH = Number(capture.actualHeight ?? capture.actual_height ?? 0);
  if (actualW > 0 && actualH > 0) {
    const dim = `${actualW}×${actualH}`;
    text = text ? `${text} (${dim})` : dim;
  }
  return text || "--";
}

export function remoteErrorMessage(code, fallback) {
  if (code && Object.prototype.hasOwnProperty.call(REMOTE_ERROR_MESSAGES, code)) {
    return REMOTE_ERROR_MESSAGES[code];
  }
  if (typeof fallback === "string" && fallback.trim() !== "") {
    return fallback.trim();
  }
  return REMOTE_ERROR_MESSAGES.ha_error;
}
