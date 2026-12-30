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

// A WebRTC failure describes the current network path, not the page. After a while
// (or on a manual refresh) it is worth trying WebRTC again: moving from an external
// connection back onto the LAN can restore the direct UDP media path, which is much
// lower latency than the HLS fallback.
export const WEBRTC_RETRY_AFTER_MS = 60000;

/**
 * Decides whether a remembered WebRTC failure should stop suppressing attempts.
 * `issueAt` of Number.MAX_SAFE_INTEGER marks a permanent capability problem
 * (browser has no RTCPeerConnection) that must never be retried.
 */
export function shouldRetryWebRTC(issue, issueAt, now = Date.now(), retryAfterMs = WEBRTC_RETRY_AFTER_MS) {
  if (!issue) {
    return false;
  }
  if (!Number.isFinite(issueAt)) {
    return true;
  }
  if (issueAt === Number.MAX_SAFE_INTEGER) {
    return false;
  }
  return now - issueAt >= retryAfterMs;
}

/**
 * Decides which transport to try first for a new playback attempt.
 * Returns "hls" only while a recent WebRTC failure should suppress it.
 */
export function preferredTransport(issue, issueAt, manual = false, now = Date.now(), retryAfterMs = WEBRTC_RETRY_AFTER_MS) {
  // A browser that cannot do WebRTC never can, so manual refresh does not change it.
  if (issue && issueAt === Number.MAX_SAFE_INTEGER) {
    return "hls";
  }
  if (manual) {
    return "webrtc";
  }
  if (shouldRetryWebRTC(issue, issueAt, now, retryAfterMs)) {
    return "webrtc";
  }
  if (issue) {
    return "hls";
  }
  return "webrtc";
}

/**
 * Decides what the page should do with the player for a given pipeline state.
 *
 * "reconnect" matters: a manual refresh (or an automatic attempt) can fail while the
 * stream is still restarting, leaving the player in "error". Previously only "idle"
 * triggered a connect, so once the pipeline came back the page stayed on the error
 * overlay until the user pressed refresh again. Now a live stream re-arms the retry.
 */
export function playerActionFor(phase, streamReady, playerState) {
  const live = phase === "streaming" && streamReady !== false;
  if (!live) {
    return playerState === "idle" ? "none" : "teardown";
  }
  if (playerState === "idle") {
    return "connect";
  }
  if (playerState === "error") {
    return "reconnect";
  }
  return "none";
}

/**
 * Formats a bitrate measured in kbps as a human-readable Mbps or kbps string.
 */
export function formatBitrateKbps(kbps) {
  const num = Number(kbps);
  if (!Number.isFinite(num) || num <= 0) {
    return "--";
  }
  if (num >= 1000) {
    return `${(num / 1000).toFixed(2)} Mbps`;
  }
  return `${Math.round(num)} kbps`;
}

/**
 * Formats a latency measured in milliseconds.
 */
export function formatLatencyMs(ms) {
  const num = Number(ms);
  if (!Number.isFinite(num) || num < 0) {
    return "--";
  }
  if (num >= 1000) {
    return `${(num / 1000).toFixed(1)} s`;
  }
  return `${Math.round(num)} ms`;
}

/**
 * Builds structured key-value rows for the live player telemetry HUD.
 */
export function formatStatsHUD(metrics) {
  const m = metrics && typeof metrics === "object" ? metrics : {};
  const modeLabel = m.mode === "webrtc"
    ? "WebRTC"
    : m.mode === "hls"
      ? "HLS"
      : "未连接";

  const width = Number(m.width || 0);
  const height = Number(m.height || 0);
  const resolution = width > 0 && height > 0 ? `${width}×${height}` : "--";

  const fpsNum = Number(m.fps);
  const fps = Number.isFinite(fpsNum) && fpsNum > 0 ? `${fpsNum.toFixed(1)} FPS` : "--";

  const rows = [
    { label: "协议", value: m.audioActive ? `${modeLabel} · 音画` : modeLabel },
    { label: "画面", value: `${resolution} · ${fps}` },
    { label: "接收速率", value: formatBitrateKbps(m.recvKbps) },
    { label: "源端码率", value: formatBitrateKbps(m.sourceKbps) },
    { label: "延迟", value: formatLatencyMs(m.latencyMs) },
  ];

  if (m.mode === "webrtc") {
    const lost = Number(m.packetsLost);
    const jitter = Number(m.jitterMs);
    const parts = [];
    if (Number.isFinite(lost) && lost >= 0) {
      parts.push(`丢包 ${Math.round(lost)}`);
    }
    if (Number.isFinite(jitter) && jitter >= 0) {
      parts.push(`抖动 ${Math.round(jitter)} ms`);
    }
    rows.push({ label: "网络", value: parts.length > 0 ? parts.join(" · ") : "--" });
  } else if (m.mode === "hls") {
    const dropped = Number(m.droppedFrames);
    rows.push({
      label: "掉帧",
      value: Number.isFinite(dropped) && dropped >= 0 ? `${Math.round(dropped)} 帧` : "--",
    });
  }

  if (m.audioActive && Number(m.audioKbps) > 0) {
    rows.push({ label: "音频", value: formatBitrateKbps(m.audioKbps) });
  }

  return rows;
}
