import {
  statusLabel,
  statusTone,
  remoteAvailability,
  formatCapture,
  remoteErrorMessage,
  shouldRetryWebRTC,
  preferredTransport,
  playerActionFor,
  formatStatsHUD,
} from "./state.mjs";
import { MSEHLSPlayer, isMSEHLSSupported } from "./hlsplayer.mjs";

// Marks requests made by this page. A cross-site page cannot set a custom header
// without a CORS preflight, so the backend accepts writes carrying it even when the
// fnOS gateway has rewritten Host and dropped Sec-Fetch-Site.
const CLIENT_HEADER = { "X-AirTV-Client": "web" };

const POLL_INTERVAL_MS = 2000;
const ICE_GATHER_TIMEOUT_MS = 1500;
const WEBRTC_START_TIMEOUT_MS = 8000;
// How long a WebRTC failure suppresses further attempts before trying again.
const HLS_START_TIMEOUT_MS = 25000;
const FEEDBACK_TIMEOUT_MS = 3200;
const WIDE_BREAKPOINT_PX = 1024;

const OVERLAY_HINTS = {
  stopped: "采集管线已停止，可在「设置 → 电视与采集」中点击启动采集。",
  connecting: "正在通过局域网 ADB 连接电视。",
  awaiting_authorization: "请在电视屏幕上确认「允许 USB 调试」授权此 NAS。",
  starting: "正在启动 scrcpy 与本地转发管线。",
  screen_off: "电视当前处于息屏或休眠状态，唤醒电视后将自动恢复画面。",
  backoff: "采集连接已中断，后台正在按退避策略自动重连。",
  offline: "无法连接电视，请确认电视已开机并启用网络调试（ADB over TCP）。",
  error: "采集管线异常，请检查电视配置或错误信息。",
  unconfigured: "尚未配置电视 IP，请点击下方「打开设置」填写电视地址。",
};

const ADB_STATE_LABELS = {
  authorized: "连接成功，电视已授权调试",
  device: "连接成功，电视已授权调试",
  unauthorized: "已连上电视，请在电视屏幕上确认「允许 USB 调试」",
  offline: "电视离线，请检查电视电源与网络调试开关",
  disconnected: "未连接到电视",
  error: "电视连接异常",
};

const dom = {
  statusDevice: document.getElementById("status-device"),
  statusBadge: document.getElementById("status-badge"),
  statusText: document.getElementById("status-text"),
  statusCapture: document.getElementById("status-capture"),
  statusVersion: document.getElementById("status-version"),

  videoStage: document.getElementById("video-stage"),
  videoEl: document.getElementById("tv-video"),
  statsHud: document.getElementById("stats-hud"),
  streamModeBadge: document.getElementById("stream-mode-badge"),
  videoOverlay: document.getElementById("video-overlay"),
  videoOverlayCard: document.getElementById("video-overlay-card"),
  videoOverlayTitle: document.getElementById("video-overlay-title"),
  videoOverlayDetail: document.getElementById("video-overlay-detail"),
  btnOverlayRetry: document.getElementById("btn-overlay-retry"),
  btnOverlaySettings: document.getElementById("btn-overlay-settings"),
  videoFeedback: document.getElementById("video-feedback"),
  videoAlert: document.getElementById("video-alert"),

  audioControls: document.getElementById("audio-controls"),
  btnAudioMute: document.getElementById("btn-audio-mute"),
  btnAudioMuteText: document.getElementById("btn-audio-mute-text"),
  iconAudioMuted: document.getElementById("icon-audio-muted"),
  iconAudioOn: document.getElementById("icon-audio-on"),
  inputAudioVolume: document.getElementById("input-audio-volume"),
  btnToggleStats: document.getElementById("btn-toggle-stats"),
  btnRefreshPlayer: document.getElementById("btn-refresh-player"),
  btnDeviceConnect: document.getElementById("btn-device-connect"),
  btnDeviceDisconnect: document.getElementById("btn-device-disconnect"),
  btnDeviceConnectText: document.getElementById("btn-device-connect-text"),
  btnDeviceDisconnectText: document.getElementById("btn-device-disconnect-text"),
  btnTakeScreenshot: document.getElementById("btn-take-screenshot"),
  btnOpenScreenshots: document.getElementById("btn-open-screenshots"),
  btnTheater: document.getElementById("btn-theater"),
  btnFullscreen: document.getElementById("btn-fullscreen"),
  btnRemoteDrawer: document.getElementById("btn-remote-drawer"),
  btnOpenSettings: document.getElementById("btn-open-settings"),
  settingsUpdateDot: document.getElementById("settings-update-dot"),
  btnStageRemote: document.getElementById("btn-stage-remote"),
  btnStageExit: document.getElementById("btn-stage-exit"),

  remoteSection: document.getElementById("remote-section"),
  btnCloseRemote: document.getElementById("btn-close-remote"),
  remoteVideoWarning: document.getElementById("remote-video-warning"),
  remoteUnconfigured: document.getElementById("remote-unconfigured"),
  btnGotoHASettings: document.getElementById("btn-goto-ha-settings"),
  remoteControls: document.getElementById("remote-controls"),
  remoteFeedback: document.getElementById("remote-feedback"),
  remoteError: document.getElementById("remote-error"),
  remoteErrorText: document.getElementById("remote-error-text"),
  btnRemoteErrorSettings: document.getElementById("btn-remote-error-settings"),
  remoteButtons: Array.from(document.querySelectorAll(".remote-btn[data-action]")),

  settingsModal: document.getElementById("settings-modal"),
  btnCloseSettings: document.getElementById("btn-close-settings"),
  tabCapture: document.getElementById("tab-capture"),
  tabHA: document.getElementById("tab-ha"),
  tabUpdate: document.getElementById("tab-update"),
  tabUpdateBadge: document.getElementById("tab-update-badge"),
  panelCapture: document.getElementById("panel-capture"),
  panelHA: document.getElementById("panel-ha"),
  panelUpdate: document.getElementById("panel-update"),

  updateCurrentVersion: document.getElementById("update-current-version"),
  updateLatestVersion: document.getElementById("update-latest-version"),
  updateStateTag: document.getElementById("update-state-tag"),
  updateMetaBox: document.getElementById("update-meta-box"),
  updateAssetName: document.getElementById("update-asset-name"),
  updateAssetMeta: document.getElementById("update-asset-meta"),
  updateAssetSha: document.getElementById("update-asset-sha"),
  updateNotes: document.getElementById("update-notes"),
  updateProgressBox: document.getElementById("update-progress-box"),
  updateProgressLabel: document.getElementById("update-progress-label"),
  updateProgressPct: document.getElementById("update-progress-pct"),
  updateProgressBar: document.getElementById("update-progress-bar"),
  btnCheckUpdate: document.getElementById("btn-check-update"),
  btnApplyUpdate: document.getElementById("btn-apply-update"),
  updateSelfHint: document.getElementById("update-self-hint"),
  btnFetchUpdate: document.getElementById("btn-fetch-update"),
  btnDownloadUpdate: document.getElementById("btn-download-update"),
  linkGithubRelease: document.getElementById("link-github-release"),
  updateFeedback: document.getElementById("update-feedback"),
  updateError: document.getElementById("update-error"),

  captureForm: document.getElementById("capture-settings-form"),
  inputTvIp: document.getElementById("input-tv-ip"),
  inputAdbPort: document.getElementById("input-adb-port"),
  selectResolution: document.getElementById("select-resolution"),
  selectFps: document.getElementById("select-fps"),
  inputBitrate: document.getElementById("input-bitrate"),
  selectIFrameInterval: document.getElementById("select-iframe-interval"),
  selectBitrateMode: document.getElementById("select-bitrate-mode"),
  inputAudioEnabled: document.getElementById("input-audio-enabled"),
  btnSaveConfig: document.getElementById("btn-save-config"),
  btnTestDevice: document.getElementById("btn-test-device"),
  btnServiceStart: document.getElementById("btn-service-start"),
  btnServiceStop: document.getElementById("btn-service-stop"),
  btnServiceRestart: document.getElementById("btn-service-restart"),
  captureFeedback: document.getElementById("capture-feedback"),
  captureError: document.getElementById("capture-error"),

  haForm: document.getElementById("ha-settings-form"),
  inputHaUrl: document.getElementById("input-ha-url"),
  inputHaToken: document.getElementById("input-ha-token"),
  btnSaveHa: document.getElementById("btn-save-ha"),
  btnTestHa: document.getElementById("btn-test-ha"),
  haFeedback: document.getElementById("ha-feedback"),
  haError: document.getElementById("ha-error"),

  drawerBackdrop: document.getElementById("drawer-backdrop"),

  screenshotsModal: document.getElementById("screenshots-modal"),
  screenshotsCount: document.getElementById("screenshots-count"),
  btnRefreshScreenshots: document.getElementById("btn-refresh-screenshots"),
  btnCloseScreenshots: document.getElementById("btn-close-screenshots"),
  screenshotsError: document.getElementById("screenshots-error"),
  screenshotsEmpty: document.getElementById("screenshots-empty"),
  screenshotsGrid: document.getElementById("screenshots-grid"),

  logsModal: document.getElementById("logs-modal"),
  btnOpenLogs: document.getElementById("btn-open-logs"),
  btnTopbarMore: document.getElementById("btn-topbar-more"),
  topbarSecondary: document.getElementById("topbar-secondary"),
  btnCloseLogs: document.getElementById("btn-close-logs"),
  btnCopyLogs: document.getElementById("btn-copy-logs"),
  btnRefreshLogs: document.getElementById("btn-refresh-logs"),
  logsAutorefresh: document.getElementById("logs-autorefresh"),
  logsOnlyProblems: document.getElementById("logs-only-problems"),
  logsCount: document.getElementById("logs-count"),
  logsContent: document.getElementById("logs-content"),
  logsError: document.getElementById("logs-error"),
  logsFeedback: document.getElementById("logs-feedback"),
  logsSubtitle: document.getElementById("logs-subtitle"),
  logErrorDot: document.getElementById("log-error-dot"),
};

const appState = {
  status: null,
  config: null,
  remote: null,
  remoteSending: false,
  pollInFlight: false,
  statusTimer: null,
  updatePollTimer: null,
  feedbackTimers: new WeakMap(),

  playerState: "idle", // idle | connecting | webrtc | hls | error
  playerError: "",
  pc: null,
  whepSessionUrl: "",
  playerReconnectTimer: null,
  playerReconnectAttempt: 0,
  playerGeneration: 0,
  playerStartTimer: null,
  playerDisconnectTimer: null,
  pendingMode: "", // webrtc | hls while waiting for the first decoded frame
  playerDetail: "",
  webrtcIssue: "", // non-empty once WebRTC media failed on this page; next attempts use HLS
  webrtcIssueAt: 0, // timestamp of that failure, so the page retries WebRTC after a while
  hlsPlayer: null,
  playerHasAudio: false,
  userUnmuted: false,
  audioVolume: 0.8,

  statsVisible: false,
  statsTimer: null,
  statsPrev: null,
  hlsBytesLoaded: 0,

  logsTimer: null,
  logsBackgroundTimer: null,
  logsEntries: [],
  logsLocalFallback: [], // browser events that could not reach the server
  logsCopyText: "",
  updateApplying: false,
  deviceActionInFlight: false,
  localIceCandidates: [],
};

function showFeedback(el, text, persist = false) {
  const prev = appState.feedbackTimers.get(el);
  if (prev) {
    clearTimeout(prev);
  }
  el.textContent = text;
  el.hidden = false;
  if (!persist) {
    const timer = setTimeout(() => {
      el.hidden = true;
    }, FEEDBACK_TIMEOUT_MS);
    appState.feedbackTimers.set(el, timer);
  }
}

function hideElement(el) {
  el.hidden = true;
}

function showAlert(el, text) {
  el.textContent = text;
  el.hidden = false;
}

async function apiRequest(url, options = {}) {
  const init = {
    credentials: "same-origin",
    headers: {
      Accept: "application/json",
      ...CLIENT_HEADER,
      ...(options.body ? { "Content-Type": "application/json" } : {}),
      ...(options.headers || {}),
    },
    ...options,
  };
  let resp;
  try {
    resp = await fetch(url, init);
  } catch {
    const err = new Error("网络请求失败，请检查 NAS 服务是否在线");
    err.code = "network_error";
    throw err;
  }

  let data = null;
  const contentType = resp.headers.get("content-type") || "";
  if (contentType.includes("application/json")) {
    try {
      data = await resp.json();
    } catch {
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
}

function normalizeRelativeUrl(raw, fallback) {
  if (!raw || typeof raw !== "string") {
    return fallback;
  }
  const trimmed = raw.trim();
  if (trimmed.startsWith("./") || trimmed.startsWith("../")) {
    return trimmed;
  }
  return fallback;
}

function resolveSameOriginUrl(locationHeader, baseUrl) {
  if (!locationHeader) {
    return "";
  }
  try {
    const resolved = new URL(locationHeader, new URL(baseUrl, window.location.href));
    if (resolved.origin !== window.location.origin) {
      return "";
    }
    return resolved.pathname + resolved.search;
  } catch {
    return "";
  }
}

/* ---------------- Video Player (WebRTC first, HLS over gateway fallback) ---------------- */

function clearPlayerTimers() {
  if (appState.playerStartTimer) {
    clearTimeout(appState.playerStartTimer);
    appState.playerStartTimer = null;
  }
  if (appState.playerDisconnectTimer) {
    clearTimeout(appState.playerDisconnectTimer);
    appState.playerDisconnectTimer = null;
  }
}

function teardownPlayer(resetReconnect = true) {
  appState.playerGeneration += 1;
  clearPlayerTimers();

  if (resetReconnect && appState.playerReconnectTimer) {
    clearTimeout(appState.playerReconnectTimer);
    appState.playerReconnectTimer = null;
    appState.playerReconnectAttempt = 0;
  }

  if (appState.pc) {
    try {
      appState.pc.ontrack = null;
      appState.pc.onconnectionstatechange = null;
      appState.pc.oniceconnectionstatechange = null;
      appState.pc.close();
    } catch {
      // Ignore close errors.
    }
    appState.pc = null;
  }

  if (appState.whepSessionUrl) {
    const sessionUrl = appState.whepSessionUrl;
    appState.whepSessionUrl = "";
    fetch(sessionUrl, {
      method: "DELETE",
      credentials: "same-origin",
      headers: CLIENT_HEADER,
      keepalive: true,
    }).catch(() => {});
  }

  if (appState.hlsPlayer) {
    appState.hlsPlayer.stop();
    appState.hlsPlayer = null;
  }

  dom.videoEl.pause();
  dom.videoEl.srcObject = null;
  if (dom.videoEl.getAttribute("src")) {
    dom.videoEl.removeAttribute("src");
    dom.videoEl.load();
  }
  appState.playerState = "idle";
  appState.pendingMode = "";
  appState.playerDetail = "";
  appState.playerHasAudio = false;
  appState.statsPrev = null;
  appState.hlsBytesLoaded = 0;
}

function waitForIceGathering(pc, timeoutMs) {
  if (pc.iceGatheringState === "complete") {
    return Promise.resolve();
  }
  return new Promise((resolve) => {
    let done = false;
    const finish = () => {
      if (done) return;
      done = true;
      pc.removeEventListener("icegatheringstatechange", onChange);
      clearTimeout(timer);
      resolve();
    };
    const onChange = () => {
      if (pc.iceGatheringState === "complete") {
        finish();
      }
    };
    const timer = setTimeout(finish, timeoutMs);
    pc.addEventListener("icegatheringstatechange", onChange);
  });
}

function schedulePlayerReconnect() {
  if (appState.playerReconnectTimer) {
    return;
  }
  const phase = appState.status?.capture?.phase;
  if (phase !== "streaming") {
    return;
  }
  const delayMs = Math.min(2000 * Math.pow(2, appState.playerReconnectAttempt), 10000);
  appState.playerReconnectAttempt += 1;
  appState.playerReconnectTimer = setTimeout(() => {
    appState.playerReconnectTimer = null;
    if (appState.status?.capture?.phase === "streaming") {
      connectPlayer();
    }
  }, delayMs);
}

function setPlayerDetail(gen, text) {
  if (gen !== appState.playerGeneration) return;
  appState.playerDetail = text;
  renderVideoOverlay();
}

// A track or an open connection is not a picture: only a decoded frame counts as playing.
function handleVideoProgress() {
  const mode = appState.pendingMode;
  if (!mode) return;
  const v = dom.videoEl;
  if (v.videoWidth > 0 && v.readyState >= 2) {
    clearPlayerTimers();
    appState.pendingMode = "";
    appState.playerState = mode;
    appState.playerError = "";
    appState.playerDetail = "";
    appState.playerReconnectAttempt = 0;
    renderVideoOverlay();
    webLog("info", `画面已出图（${mode === "hls" ? "HLS" : "WebRTC"}）：${v.videoWidth}x${v.videoHeight}`);
  }
}

function handleVideoError() {
  // Only native HLS reports through the element; MSE errors surface via the player.
  if (appState.hlsPlayer || !dom.videoEl.getAttribute("src")) return;
  const mediaErr = dom.videoEl.error;
  const detail = mediaErr ? `code ${mediaErr.code}${mediaErr.message ? ` ${mediaErr.message}` : ""}` : "未知";
  webLog("warn", `video 元素报错：${detail}`);
  if (appState.pendingMode === "hls" || appState.playerState === "hls") {
    failHLS(appState.playerGeneration, new Error(`浏览器原生 HLS 播放出错（${detail}）`));
  }
}

function failHLS(gen, err) {
  if (gen !== appState.playerGeneration) return;
  const webrtcIssue = appState.webrtcIssue;
  teardownPlayer(false);
  appState.playerState = "error";
  const hlsMsg = err && err.message ? err.message : "未知错误";
  webLog("error", `HLS 回退失败：${hlsMsg}${webrtcIssue ? `（WebRTC 原因：${webrtcIssue}）` : ""}`);
  appState.playerError = webrtcIssue
    ? `${webrtcIssue}；HLS 回退也失败（${hlsMsg}）。`
    : `HLS 播放失败（${hlsMsg}）。`;
  renderVideoOverlay();
  schedulePlayerReconnect();
}

function startHLS(gen, hlsUrl) {
  webLog("warn", `改用 HLS：${hlsUrl}${appState.webrtcIssue ? `；WebRTC 失败原因：${appState.webrtcIssue}` : ""}`);
  appState.playerHasAudio = Boolean(appState.status?.stream?.audio);
  applyAudioPreferences();
  appState.pendingMode = "hls";
  appState.playerState = "connecting";
  appState.playerDetail = appState.webrtcIssue
    ? `${appState.webrtcIssue}，已自动改用 HLS 经 fnOS 网关播放（延迟约 3–6 秒）…`
    : "正在通过 HLS 加载画面…";
  renderVideoOverlay();

  appState.playerStartTimer = setTimeout(() => {
    failHLS(gen, new Error(`${Math.round(HLS_START_TIMEOUT_MS / 1000)} 秒内未收到画面`));
  }, HLS_START_TIMEOUT_MS);

  if (isMSEHLSSupported()) {
    const player = new MSEHLSPlayer(dom.videoEl, hlsUrl, {
      onError: (err) => failHLS(gen, err),
      onBytes: (n) => {
        if (gen === appState.playerGeneration) {
          appState.hlsBytesLoaded += Number(n || 0);
        }
      },
    });
    appState.hlsPlayer = player;
    player.start();
    return;
  }

  if (typeof dom.videoEl.canPlayType === "function" && dom.videoEl.canPlayType("application/vnd.apple.mpegurl")) {
    dom.videoEl.src = hlsUrl;
    dom.videoEl.play().catch(() => {});
    return;
  }

  failHLS(gen, new Error("当前浏览器既不支持 MSE 也不支持原生 HLS"));
}

function fallbackToHLS(gen, reason, hlsUrl) {
  if (gen !== appState.playerGeneration) return;
  webLog("warn", `WebRTC 未出图，回退 HLS：${reason}`);
  teardownPlayer(false);
  noteWebRTCIssue(reason);
  startHLS(appState.playerGeneration, hlsUrl);
}

function playerUrls() {
  return {
    whepUrl: normalizeRelativeUrl(
      appState.status?.webrtcUrl ?? appState.status?.webrtc_url,
      "./stream/whep"
    ),
    hlsUrl: normalizeRelativeUrl(
      appState.status?.hlsUrl ?? appState.status?.hls_url,
      "./stream/hls/index.m3u8"
    ),
  };
}

// manual=true (refresh buttons) retries WebRTC even if it failed earlier in this page.
function noteWebRTCIssue(reason) {
  appState.webrtcIssue = reason;
  appState.webrtcIssueAt = Date.now();
}

function connectPlayer(manual = false) {
  // Any pending auto-reconnect must be cancelled here: otherwise that timer fires after
  // this attempt is already playing and tears the healthy connection down again, which
  // is exactly the "refreshed but it did not stay connected" symptom.
  if (appState.playerReconnectTimer) {
    clearTimeout(appState.playerReconnectTimer);
    appState.playerReconnectTimer = null;
  }
  // A failure describes the current network path, not the page: after a while (or on
  // a manual refresh) try WebRTC again so moving back onto the LAN restores low latency.
  if (shouldRetryWebRTC(appState.webrtcIssue, appState.webrtcIssueAt)) {
    appState.webrtcIssue = "";
    appState.webrtcIssueAt = 0;
    appState.playerReconnectAttempt = 0;
  }
  if (manual) {
    appState.playerReconnectAttempt = 0;
  }
  teardownPlayer(false);
  const gen = appState.playerGeneration;
  appState.playerState = "connecting";
  appState.playerError = "";
  const { whepUrl, hlsUrl } = playerUrls();

  if (typeof window.RTCPeerConnection !== "function") {
    noteWebRTCIssue("当前浏览器不支持 WebRTC");
    appState.webrtcIssueAt = Number.MAX_SAFE_INTEGER; // never retried: a capability, not a network path
    startHLS(gen, hlsUrl);
    return;
  }
  if (preferredTransport(appState.webrtcIssue, appState.webrtcIssueAt) === "hls") {
    // WebRTC media recently proved unreachable on this network; go straight to HLS.
    startHLS(gen, hlsUrl);
    return;
  }
  startWebRTC(gen, whepUrl, hlsUrl);
}

async function startWebRTC(gen, whepUrl, hlsUrl) {
  webLog("info", `开始 WebRTC 协商：${whepUrl}`);
  appState.pendingMode = "webrtc";
  appState.playerDetail = "正在协商 WebRTC 实时画面…";
  renderVideoOverlay();

  const pc = new RTCPeerConnection({ iceServers: [] });
  appState.pc = pc;
  appState.localIceCandidates = [];
  pc.onicecandidate = (event) => {
    if (!event.candidate || !event.candidate.candidate) return;
    const detail = describeIceCandidateLine(event.candidate.candidate);
    if (!appState.localIceCandidates.includes(detail)) {
      appState.localIceCandidates.push(detail);
    }
  };

  appState.playerStartTimer = setTimeout(() => {
    if (gen !== appState.playerGeneration || appState.playerState === "webrtc") return;
    const state = pc.connectionState || pc.iceConnectionState;
    const reason = state === "connected"
      ? `WebRTC 已连通但 ${Math.round(WEBRTC_START_TIMEOUT_MS / 1000)} 秒内未收到画面`
      : "WebRTC 媒体通道无法连通（浏览器到 NAS 的 UDP 8189 不可达，常见于外网访问或防火墙拦截）";
    fallbackToHLS(gen, reason, hlsUrl);
  }, WEBRTC_START_TIMEOUT_MS);

  const audioActive = Boolean(appState.status?.stream?.audio);
  appState.playerHasAudio = audioActive;
  applyAudioPreferences();

  try {
    pc.addTransceiver("video", { direction: "recvonly" });
    if (audioActive) {
      pc.addTransceiver("audio", { direction: "recvonly" });
    }

    const remoteStream = new MediaStream();
    pc.ontrack = (event) => {
      if (gen !== appState.playerGeneration) return;
      for (const existing of remoteStream.getTracks()) {
        if (existing.kind === event.track.kind) {
          remoteStream.removeTrack(existing);
        }
      }
      remoteStream.addTrack(event.track);
      if (dom.videoEl.srcObject !== remoteStream) {
        dom.videoEl.srcObject = remoteStream;
      }
      dom.videoEl.play().catch(() => {});
    };

    pc.onconnectionstatechange = () => {
      if (gen !== appState.playerGeneration) return;
      const state = pc.connectionState;
      const playing = appState.playerState === "webrtc";
      webLog(state === "failed" ? "error" : "info", `WebRTC 连接状态：${state}（ice: ${pc.iceConnectionState}）`);
      if (state === "connected") {
        if (appState.playerDisconnectTimer) {
          clearTimeout(appState.playerDisconnectTimer);
          appState.playerDisconnectTimer = null;
        }
        if (!playing) setPlayerDetail(gen, "WebRTC 媒体通道已连通，等待电视关键帧…");
      } else if (state === "connecting") {
        if (!playing) setPlayerDetail(gen, "信令成功，正在建立到 NAS 的 UDP 媒体通道…");
      } else if (state === "failed" || state === "closed") {
        if (playing) {
          appState.playerState = "error";
          appState.playerError = "WebRTC 连接中断，正在自动重连…";
          renderVideoOverlay();
          schedulePlayerReconnect();
        } else {
          fallbackToHLS(gen, "WebRTC 媒体通道无法连通（浏览器到 NAS 的 UDP 8189 不可达，常见于外网访问或防火墙拦截）", hlsUrl);
        }
      } else if (state === "disconnected" && playing && !appState.playerDisconnectTimer) {
        // "disconnected" is often transient on Wi-Fi; give ICE a moment to recover.
        appState.playerDisconnectTimer = setTimeout(() => {
          appState.playerDisconnectTimer = null;
          if (gen === appState.playerGeneration && pc.connectionState !== "connected") {
            connectPlayer();
          }
        }, 5000);
      }
    };

    const offer = await pc.createOffer();
    if (gen !== appState.playerGeneration) return;
    await pc.setLocalDescription(offer);
    await waitForIceGathering(pc, ICE_GATHER_TIMEOUT_MS);
    if (gen !== appState.playerGeneration) return;
    webLog("info", `本地 ICE 收集完成（${pc.iceGatheringState}）：${summarizeLocalIceCandidates()}`);

    const resp = await fetch(whepUrl, {
      method: "POST",
      credentials: "same-origin",
      headers: {
        ...CLIENT_HEADER,
        "Content-Type": "application/sdp",
        Accept: "application/sdp",
      },
      body: pc.localDescription.sdp,
    });
    if (gen !== appState.playerGeneration) return;
    if (!resp.ok) {
      const body = await resp.text().catch(() => "");
      webLog("error", `WHEP 信令失败：HTTP ${resp.status}${body ? ` ${body.slice(0, 300)}` : ""}`);
      if (resp.status === 403) {
        throw new Error("WHEP 信令被拒绝（403）：反向代理的 Host/Origin 校验未通过，请查看运行日志");
      }
      throw new Error(`WHEP 信令失败（HTTP ${resp.status}）`);
    }

    const locationHeader = resp.headers.get("Location");
    if (locationHeader) {
      appState.whepSessionUrl = resolveSameOriginUrl(locationHeader, whepUrl);
    }

    const answerSdp = await resp.text();
    if (gen !== appState.playerGeneration) return;
    await pc.setRemoteDescription({ type: "answer", sdp: answerSdp });
    webLog("info", `WHEP 应答已应用；服务端候选地址：${extractSdpCandidates(answerSdp)}`);
    setPlayerDetail(gen, "信令成功，正在建立到 NAS 的 UDP 媒体通道…");
  } catch (err) {
    if (gen !== appState.playerGeneration) return;
    fallbackToHLS(gen, err && err.message ? err.message : "WebRTC 协商失败", hlsUrl);
  }
}

/* ---------------- Status & Rendering ---------------- */

function renderVideoOverlay() {
  const status = appState.status;
  const ip = status?.device?.ip || "";
  const phase = status?.capture?.phase || (ip ? "" : "unconfigured");
  const streamReady = Boolean(status?.stream?.ready);
  const lastError = status?.lastError ?? status?.last_error ?? "";

  if (appState.playerState === "webrtc") {
    dom.streamModeBadge.textContent = "WebRTC 实时";
  } else if (appState.playerState === "hls") {
    dom.streamModeBadge.textContent = "HLS（经网关）";
  } else if (appState.playerState === "connecting") {
    dom.streamModeBadge.textContent = "建立播放连接";
  } else if (appState.playerState === "error") {
    dom.streamModeBadge.textContent = "播放器异常";
  } else {
    dom.streamModeBadge.textContent = "未连接";
  }

  const videoAvailable = phase === "streaming" && (appState.playerState === "webrtc" || appState.playerState === "hls");
  dom.remoteVideoWarning.hidden = videoAvailable || !remoteAvailability(appState.remote);

  if (videoAvailable) {
    dom.videoOverlay.hidden = true;
    return;
  }

  dom.videoOverlay.hidden = false;

  if (!status) {
    dom.videoOverlayCard.dataset.tone = "neutral";
    dom.videoOverlayTitle.textContent = "未获取到服务状态";
    dom.videoOverlayDetail.textContent = "正在连接 AIR_TV 后端服务。";
    dom.btnOverlayRetry.hidden = true;
    dom.btnOverlaySettings.hidden = true;
    return;
  }

  if (phase === "streaming") {
    if (appState.playerState === "error") {
      dom.videoOverlayCard.dataset.tone = "error";
      dom.videoOverlayTitle.textContent = "播放器连接异常";
      dom.videoOverlayDetail.textContent = appState.playerError || "视频流播放失败，可尝试手动刷新画面。";
      dom.btnOverlayRetry.hidden = false;
      dom.btnOverlaySettings.hidden = true;
      return;
    }
    dom.videoOverlayCard.dataset.tone = "warn";
    dom.videoOverlayTitle.textContent = streamReady ? "正在建立视频播放" : "采集已启动，等待关键帧";
    dom.videoOverlayDetail.textContent = appState.playerDetail || "后台采集正在运行，正在协商本地 WebRTC 画面。";
    dom.btnOverlayRetry.hidden = false;
    dom.btnOverlaySettings.hidden = true;
    return;
  }

  const effectivePhase = !ip ? "unconfigured" : phase;
  const tone = statusTone(effectivePhase);
  dom.videoOverlayCard.dataset.tone = tone;
  dom.videoOverlayTitle.textContent = statusLabel(effectivePhase);

  let detail = OVERLAY_HINTS[effectivePhase] || "当前无可用画面。";
  if (effectivePhase === "backoff" && status.capture?.attempt > 0) {
    detail = `${detail}（第 ${status.capture.attempt} 次重试）`;
  }
  if (lastError && effectivePhase !== "unconfigured") {
    detail = `${detail} 详情：${lastError}`;
  }
  dom.videoOverlayDetail.textContent = detail;
  dom.btnOverlayRetry.hidden = true;
  dom.btnOverlaySettings.hidden = effectivePhase !== "unconfigured" && effectivePhase !== "stopped" && effectivePhase !== "error" && effectivePhase !== "backoff";
}

function renderStatus(status) {
  appState.status = status;

  const ip = status?.device?.ip || "";
  const port = status?.device?.port || 5555;
  dom.statusDevice.textContent = ip ? `${ip}:${port}` : "未配置电视";

  const phase = !ip ? "unconfigured" : (status?.capture?.phase || "stopped");
  dom.statusBadge.dataset.tone = statusTone(phase);
  dom.statusText.textContent = statusLabel(phase);
  dom.statusCapture.textContent = formatCapture(status?.capture);
  dom.statusVersion.textContent = status?.version ? `v${status.version}` : "v--";

  renderDeviceControls(status);
  renderAudioControls(status);

  const action = playerActionFor(phase, status?.stream?.ready, appState.playerState);
  const streamAudio = Boolean(status?.stream?.audio);
  if (action === "connect") {
    connectPlayer();
  } else if (action === "reconnect") {
    // The stream is live again but a previous attempt failed: retry instead of
    // leaving the page stuck on the error overlay until the user refreshes.
    schedulePlayerReconnect();
  } else if (action === "teardown") {
    teardownPlayer(true);
  } else if (
    (appState.playerState === "webrtc" || appState.playerState === "hls") &&
    streamAudio !== appState.playerHasAudio
  ) {
    connectPlayer(false);
  }

  renderVideoOverlay();
}

/* ---------------- Audio Controls & Live Telemetry HUD ---------------- */

const STATS_HUD_STORAGE_KEY = "airtv.statsHud";
const AUDIO_VOLUME_STORAGE_KEY = "airtv.volume";

function readStoredBool(key, fallback = false) {
  try {
    const val = window.localStorage.getItem(key);
    if (val === "1" || val === "true") return true;
    if (val === "0" || val === "false") return false;
  } catch {
    // Ignore storage errors in restricted iframes.
  }
  return fallback;
}

function writeStoredValue(key, val) {
  try {
    window.localStorage.setItem(key, String(val));
  } catch {
    // Ignore storage errors.
  }
}

function applyAudioPreferences() {
  const hasAudio = Boolean(appState.status?.stream?.audio);
  dom.videoEl.volume = appState.audioVolume;
  // Autoplay requires starting muted; only unmute after explicit user gesture on this page.
  dom.videoEl.muted = !hasAudio || !appState.userUnmuted;
  updateAudioButtons();
}

function updateAudioButtons() {
  if (!dom.btnAudioMute) return;
  const muted = dom.videoEl.muted || dom.videoEl.volume === 0;
  dom.btnAudioMute.setAttribute("aria-pressed", muted ? "false" : "true");
  dom.btnAudioMute.setAttribute("aria-label", muted ? "取消静音" : "静音");
  if (dom.btnAudioMuteText) {
    dom.btnAudioMuteText.textContent = muted ? "静音" : "声音";
  }
  if (dom.iconAudioMuted) dom.iconAudioMuted.hidden = !muted;
  if (dom.iconAudioOn) dom.iconAudioOn.hidden = muted;
  if (dom.inputAudioVolume) {
    dom.inputAudioVolume.value = String(Math.round(appState.audioVolume * 100));
  }
}

function renderAudioControls(status) {
  if (!dom.audioControls) return;
  const hasAudio = Boolean(status?.stream?.audio) && status?.capture?.phase === "streaming";
  dom.audioControls.hidden = !hasAudio;
  if (!hasAudio) {
    dom.videoEl.muted = true;
  }
  updateAudioButtons();
}

function toggleAudioMute() {
  if (!appState.status?.stream?.audio) return;
  if (dom.videoEl.muted || dom.videoEl.volume === 0) {
    if (appState.audioVolume <= 0) {
      appState.audioVolume = 0.8;
      writeStoredValue(AUDIO_VOLUME_STORAGE_KEY, appState.audioVolume);
    }
    appState.userUnmuted = true;
    dom.videoEl.volume = appState.audioVolume;
    dom.videoEl.muted = false;
    dom.videoEl.play().catch(() => {});
  } else {
    appState.userUnmuted = false;
    dom.videoEl.muted = true;
  }
  updateAudioButtons();
}

function handleAudioVolumeChange() {
  if (!dom.inputAudioVolume) return;
  const vol = Math.max(0, Math.min(1, Number(dom.inputAudioVolume.value) / 100));
  appState.audioVolume = vol;
  writeStoredValue(AUDIO_VOLUME_STORAGE_KEY, vol);
  dom.videoEl.volume = vol;
  if (vol > 0 && appState.status?.stream?.audio) {
    appState.userUnmuted = true;
    dom.videoEl.muted = false;
    dom.videoEl.play().catch(() => {});
  } else {
    appState.userUnmuted = false;
    dom.videoEl.muted = true;
  }
  updateAudioButtons();
}

function renderStatsRows(rows) {
  if (!dom.statsHud) return;
  dom.statsHud.textContent = "";
  for (const row of rows) {
    const line = document.createElement("div");
    line.className = "stats-hud-row";
    const label = document.createElement("span");
    label.className = "stats-hud-label";
    label.textContent = row.label;
    const val = document.createElement("span");
    val.className = "stats-hud-val";
    val.textContent = row.value;
    line.append(label, val);
    dom.statsHud.append(line);
  }
}

async function samplePlayerStats() {
  if (!appState.statsVisible || !dom.statsHud) return;

  const mode = appState.playerState === "webrtc" || appState.playerState === "hls"
    ? appState.playerState
    : "idle";
  const now = performance.now();
  const status = appState.status;
  const sourceKbps = Number(status?.capture?.sourceBitrateKbps || 0);
  const audioActive = Boolean(status?.stream?.audio);

  const metrics = {
    mode,
    width: dom.videoEl.videoWidth || Number(status?.capture?.actualWidth || 0),
    height: dom.videoEl.videoHeight || Number(status?.capture?.actualHeight || 0),
    fps: 0,
    recvKbps: 0,
    sourceKbps,
    latencyMs: -1,
    jitterMs: -1,
    packetsLost: -1,
    droppedFrames: -1,
    audioActive,
    audioKbps: 0,
  };

  if (mode === "webrtc" && appState.pc && typeof appState.pc.getStats === "function") {
    try {
      const report = await appState.pc.getStats();
      let videoInbound = null;
      let audioInbound = null;
      let selectedPair = null;

      report.forEach((stat) => {
        if (stat.type === "inbound-rtp" && !stat.isRemote) {
          if (stat.kind === "video" || stat.mediaType === "video") {
            videoInbound = stat;
          } else if (stat.kind === "audio" || stat.mediaType === "audio") {
            audioInbound = stat;
          }
        } else if (stat.type === "candidate-pair" && (stat.nominated || stat.state === "succeeded")) {
          if (!selectedPair || stat.nominated) {
            selectedPair = stat;
          }
        }
      });

      const prev = appState.statsPrev && appState.statsPrev.mode === "webrtc" ? appState.statsPrev : null;
      const dtSec = prev ? Math.max(0.1, (now - prev.ts) / 1000) : 0;

      if (videoInbound) {
        if (videoInbound.frameWidth > 0 && videoInbound.frameHeight > 0) {
          metrics.width = videoInbound.frameWidth;
          metrics.height = videoInbound.frameHeight;
        }
        if (Number.isFinite(videoInbound.framesPerSecond) && videoInbound.framesPerSecond > 0) {
          metrics.fps = videoInbound.framesPerSecond;
        } else if (prev && dtSec > 0 && Number.isFinite(videoInbound.framesDecoded)) {
          const df = videoInbound.framesDecoded - prev.framesDecoded;
          if (df >= 0) metrics.fps = df / dtSec;
        }
        if (prev && dtSec > 0 && Number.isFinite(videoInbound.bytesReceived)) {
          const db = videoInbound.bytesReceived - prev.videoBytes;
          if (db >= 0) metrics.recvKbps = (db * 8) / dtSec / 1000;
        }
        if (Number.isFinite(videoInbound.packetsLost)) {
          metrics.packetsLost = videoInbound.packetsLost;
        }
        if (Number.isFinite(videoInbound.jitter)) {
          metrics.jitterMs = videoInbound.jitter * 1000;
        }

        let jbMs = 0;
        if (
          prev &&
          Number.isFinite(videoInbound.jitterBufferDelay) &&
          Number.isFinite(videoInbound.jitterBufferEmittedCount)
        ) {
          const dDelay = videoInbound.jitterBufferDelay - prev.jbDelay;
          const dCount = videoInbound.jitterBufferEmittedCount - prev.jbCount;
          if (dDelay >= 0 && dCount > 0) {
            jbMs = (dDelay / dCount) * 1000;
          }
        } else if (
          Number.isFinite(videoInbound.jitterBufferDelay) &&
          videoInbound.jitterBufferEmittedCount > 0
        ) {
          jbMs = (videoInbound.jitterBufferDelay / videoInbound.jitterBufferEmittedCount) * 1000;
        }

        const rttMs = selectedPair && Number.isFinite(selectedPair.currentRoundTripTime)
          ? (selectedPair.currentRoundTripTime * 1000) / 2
          : 0;
        if (rttMs > 0 || jbMs > 0) {
          metrics.latencyMs = rttMs + jbMs;
        }
      }

      if (audioInbound && prev && dtSec > 0 && Number.isFinite(audioInbound.bytesReceived)) {
        const dab = audioInbound.bytesReceived - prev.audioBytes;
        if (dab >= 0) metrics.audioKbps = (dab * 8) / dtSec / 1000;
      }

      appState.statsPrev = {
        mode: "webrtc",
        ts: now,
        videoBytes: videoInbound?.bytesReceived || 0,
        audioBytes: audioInbound?.bytesReceived || 0,
        framesDecoded: videoInbound?.framesDecoded || 0,
        jbDelay: videoInbound?.jitterBufferDelay || 0,
        jbCount: videoInbound?.jitterBufferEmittedCount || 0,
      };
    } catch {
      // Ignore transient getStats errors during peer teardown.
    }
  } else if (mode === "hls") {
    const prev = appState.statsPrev && appState.statsPrev.mode === "hls" ? appState.statsPrev : null;
    const dtSec = prev ? Math.max(0.1, (now - prev.ts) / 1000) : 0;

    let totalFrames = 0;
    let droppedFrames = -1;
    if (typeof dom.videoEl.getVideoPlaybackQuality === "function") {
      const q = dom.videoEl.getVideoPlaybackQuality();
      totalFrames = q.totalVideoFrames || 0;
      droppedFrames = q.droppedVideoFrames || 0;
    }
    if (prev && dtSec > 0 && totalFrames >= prev.totalFrames) {
      metrics.fps = (totalFrames - prev.totalFrames) / dtSec;
    }
    metrics.droppedFrames = droppedFrames;

    if (prev && dtSec > 0 && appState.hlsBytesLoaded >= prev.hlsBytes) {
      metrics.recvKbps = ((appState.hlsBytesLoaded - prev.hlsBytes) * 8) / dtSec / 1000;
    }

    const buf = dom.videoEl.buffered;
    if (buf && buf.length > 0) {
      const lagSec = buf.end(buf.length - 1) - dom.videoEl.currentTime;
      if (Number.isFinite(lagSec) && lagSec >= 0) {
        metrics.latencyMs = lagSec * 1000;
      }
    }

    appState.statsPrev = {
      mode: "hls",
      ts: now,
      totalFrames,
      hlsBytes: appState.hlsBytesLoaded,
    };
  } else {
    appState.statsPrev = null;
  }

  renderStatsRows(formatStatsHUD(metrics));
}

function setStatsVisible(visible) {
  appState.statsVisible = Boolean(visible);
  writeStoredValue(STATS_HUD_STORAGE_KEY, appState.statsVisible ? "1" : "0");
  if (dom.statsHud) {
    dom.statsHud.hidden = !appState.statsVisible;
  }
  if (dom.btnToggleStats) {
    dom.btnToggleStats.setAttribute("aria-pressed", appState.statsVisible ? "true" : "false");
  }
  if (appState.statsTimer) {
    clearInterval(appState.statsTimer);
    appState.statsTimer = null;
  }
  if (appState.statsVisible) {
    samplePlayerStats();
    appState.statsTimer = setInterval(samplePlayerStats, 1000);
  }
}

async function pollStatus() {
  if (appState.pollInFlight) {
    return;
  }
  appState.pollInFlight = true;
  try {
    const status = await apiRequest("./api/v1/status");
    hideElement(dom.videoAlert);
    renderStatus(status);
  } catch (err) {
    dom.statusBadge.dataset.tone = "error";
    dom.statusText.textContent = statusLabel("error");
    showAlert(dom.videoAlert, err.message || "无法获取服务状态");
  } finally {
    appState.pollInFlight = false;
  }
}

/* ---------------- Remote Control ---------------- */

function renderRemote(remote) {
  appState.remote = remote;
  const available = remoteAvailability(remote);

  dom.remoteUnconfigured.hidden = available;
  dom.remoteControls.hidden = !available;

  if (remote && remote.configured) {
    dom.inputHaToken.placeholder = "已配置（留空保持不变）";
  } else {
    dom.inputHaToken.placeholder = "填写 Home Assistant 长期访问令牌";
  }

  if (available) {
    const actionMap = new Map();
    for (const item of remote.actions) {
      if (item && item.action) {
        actionMap.set(item.action, item);
      }
    }

    for (const btn of dom.remoteButtons) {
      const actionId = btn.dataset.action;
      const spec = actionMap.get(actionId);
      const enabled = Boolean(spec && spec.enabled !== false);
      btn.dataset.available = enabled ? "true" : "false";
      btn.disabled = appState.remoteSending || !enabled;
      if (spec && spec.label) {
        const labelEl = btn.querySelector(".remote-label");
        if (labelEl) {
          labelEl.textContent = spec.label;
        }
        btn.setAttribute("aria-label", spec.label);
      }
    }
  }

  renderVideoOverlay();
}

async function loadRemote() {
  try {
    const data = await apiRequest("./api/v1/remote");
    renderRemote(data);
  } catch (err) {
    renderRemote({ configured: false, actions: [] });
    dom.remoteErrorText.textContent = remoteErrorMessage(err.code, err.message);
    dom.remoteError.hidden = false;
  }
}

function setRemoteBusy(busy, activeBtn = null) {
  appState.remoteSending = busy;
  dom.remoteControls.setAttribute("aria-busy", busy ? "true" : "false");
  for (const btn of dom.remoteButtons) {
    const available = btn.dataset.available !== "false";
    btn.disabled = busy || !available;
    btn.classList.toggle("is-sending", Boolean(busy && btn === activeBtn));
  }
}

async function sendRemoteAction(actionId, label, btn) {
  if (appState.remoteSending || !remoteAvailability(appState.remote)) {
    return;
  }

  hideElement(dom.remoteError);
  setRemoteBusy(true, btn);

  try {
    await apiRequest("./api/v1/remote/actions", {
      method: "POST",
      body: JSON.stringify({ action: actionId }),
    });
    showFeedback(dom.remoteFeedback, `已提交：${label}`);
  } catch (err) {
    hideElement(dom.remoteFeedback);
    dom.remoteErrorText.textContent = remoteErrorMessage(err.code, err.message);
    dom.remoteError.hidden = false;
  } finally {
    setRemoteBusy(false, null);
  }
}

/* ---------------- Device Connect / Disconnect ---------------- */

const CONNECT_PHASES = new Set(["backoff", "offline", "error", "screen_off", "stopped"]);

// The two buttons answer the two things a user actually wants:
//   连接电视 = try now (cut the reconnect delay short),
//   断开     = stop retrying and stay disconnected until asked again.
function renderDeviceControls(status) {
  const ip = status?.device?.ip || "";
  const phase = !ip ? "unconfigured" : (status?.capture?.phase || "stopped");
  const desired = status?.desired || "";
  const disconnected = desired === "stopped" || phase === "stopped";
  const busy = appState.deviceActionInFlight;

  if (!ip) {
    dom.btnDeviceConnect.hidden = true;
    dom.btnDeviceDisconnect.hidden = true;
    return;
  }
  dom.btnDeviceConnect.hidden = false;
  dom.btnDeviceDisconnect.hidden = false;

  // When disconnected the primary action is connecting; otherwise it is a retry.
  dom.btnDeviceConnectText.textContent = disconnected ? "连接电视" : (CONNECT_PHASES.has(phase) ? "重新连接" : "连接电视");
  dom.btnDeviceConnect.disabled = busy;
  dom.btnDeviceConnect.dataset.primary = disconnected || CONNECT_PHASES.has(phase) ? "true" : "false";

  // Nothing to disconnect while already stopped.
  dom.btnDeviceDisconnect.disabled = busy || disconnected;
  dom.btnDeviceDisconnectText.textContent = disconnected ? "已断开" : "断开";
  dom.btnDeviceDisconnect.setAttribute(
    "aria-label",
    disconnected ? "已断开，正在等待重新连接" : "断开电视并停止自动重试"
  );
}

async function handleDeviceConnect() {
  hideElement(dom.videoAlert);
  hideElement(dom.videoFeedback);
  appState.deviceActionInFlight = true;
  renderDeviceControls(appState.status);

  try {
    await apiRequest("./api/v1/device/connect", {
      method: "POST",
      body: JSON.stringify({}),
    });
    showFeedback(dom.videoFeedback, "正在重新连接电视…");
    webLog("info", "手动触发重新连接电视");
    await pollStatus();
  } catch (err) {
    showAlert(dom.videoAlert, err.message || "重新连接电视失败");
  } finally {
    appState.deviceActionInFlight = false;
    renderDeviceControls(appState.status);
  }
}

async function handleDeviceDisconnect() {
  hideElement(dom.videoAlert);
  hideElement(dom.videoFeedback);
  appState.deviceActionInFlight = true;
  renderDeviceControls(appState.status);

  try {
    await apiRequest("./api/v1/device/disconnect", {
      method: "POST",
      body: JSON.stringify({}),
    });
    showFeedback(dom.videoFeedback, "已断开电视，不再自动重试。需要时点「连接电视」。");
    webLog("info", "手动断开电视并停止自动重试");
    await pollStatus();
  } catch (err) {
    showAlert(dom.videoAlert, err.message || "断开电视失败");
  } finally {
    appState.deviceActionInFlight = false;
    renderDeviceControls(appState.status);
  }
}

/* ---------------- Settings Modal & Tabs ---------------- */

function switchSettingsTab(tab) {
  const isCapture = tab === "capture";
  const isHA = tab === "ha";
  const isUpdate = tab === "update";

  dom.tabCapture.classList.toggle("is-active", isCapture);
  dom.tabCapture.setAttribute("aria-selected", isCapture ? "true" : "false");
  dom.panelCapture.hidden = !isCapture;

  dom.tabHA.classList.toggle("is-active", isHA);
  dom.tabHA.setAttribute("aria-selected", isHA ? "true" : "false");
  dom.panelHA.hidden = !isHA;

  dom.tabUpdate.classList.toggle("is-active", isUpdate);
  dom.tabUpdate.setAttribute("aria-selected", isUpdate ? "true" : "false");
  dom.panelUpdate.hidden = !isUpdate;
}

function openSettingsModal(tab = "capture") {
  if (document.fullscreenElement && typeof document.exitFullscreen === "function") {
    document.exitFullscreen().catch(() => {});
  }
  setTheaterMode(false);
  setRemoteDrawerOpen(false);
  switchSettingsTab(tab);
  dom.settingsModal.hidden = false;
  if (tab === "ha") {
    dom.inputHaUrl.focus();
  } else if (tab === "update") {
    loadUpdateStatus();
  } else {
    dom.inputTvIp.focus();
  }
}

function closeSettingsModal() {
  dom.settingsModal.hidden = true;
}

/* ---------------- Config & Settings Actions ---------------- */

function populateConfigForm(cfg) {
  appState.config = cfg;
  if (!cfg || typeof cfg !== "object") {
    return;
  }
  if (cfg.device) {
    dom.inputTvIp.value = cfg.device.ip || "";
    dom.inputAdbPort.value = String(cfg.device.adb_port || cfg.device.port || 5555);
  }
  if (cfg.capture) {
    if (cfg.capture.resolution) {
      dom.selectResolution.value = cfg.capture.resolution;
    }
    if (cfg.capture.fps) {
      dom.selectFps.value = String(cfg.capture.fps);
    }
    const bitrate = cfg.capture.bitrate_mbps ?? cfg.capture.bitrateMbps;
    if (bitrate) {
      dom.inputBitrate.value = String(bitrate);
    }
    const iframeInterval = cfg.capture.i_frame_interval ?? cfg.capture.iFrameInterval ?? 2;
    if (dom.selectIFrameInterval) {
      dom.selectIFrameInterval.value = String(iframeInterval || 2);
    }
    const bitrateMode = cfg.capture.bitrate_mode ?? cfg.capture.bitrateMode ?? "default";
    if (dom.selectBitrateMode) {
      dom.selectBitrateMode.value = bitrateMode || "default";
    }
    if (dom.inputAudioEnabled) {
      dom.inputAudioEnabled.checked = Boolean(cfg.capture.audio_enabled ?? cfg.capture.audioEnabled);
    }
  }
  if (cfg.remote) {
    dom.inputHaUrl.value = cfg.remote.ha_base_url ?? cfg.remote.haBaseUrl ?? "";
  }
}

async function loadConfig() {
  try {
    const cfg = await apiRequest("./api/v1/config");
    populateConfigForm(cfg);
  } catch (err) {
    showAlert(dom.captureError, err.message || "读取配置失败");
  }
}

async function handleSaveCaptureConfig(event) {
  event.preventDefault();
  hideElement(dom.captureError);
  hideElement(dom.captureFeedback);

  const ip = dom.inputTvIp.value.trim();
  const adbPort = Number.parseInt(dom.inputAdbPort.value, 10);
  const resolution = dom.selectResolution.value;
  const fps = Number.parseInt(dom.selectFps.value, 10);
  const bitrateMbps = Number.parseInt(dom.inputBitrate.value, 10);
  const iFrameInterval = dom.selectIFrameInterval ? Number.parseInt(dom.selectIFrameInterval.value, 10) : 2;
  const bitrateMode = dom.selectBitrateMode ? dom.selectBitrateMode.value : "default";
  const audioEnabled = dom.inputAudioEnabled ? Boolean(dom.inputAudioEnabled.checked) : false;

  if (!Number.isInteger(adbPort) || adbPort < 1 || adbPort > 65535) {
    showAlert(dom.captureError, "ADB 端口必须在 1 到 65535 之间。");
    return;
  }
  if (!Number.isInteger(bitrateMbps) || bitrateMbps < 2 || bitrateMbps > 20) {
    showAlert(dom.captureError, "码率必须在 2 到 20 Mbps 之间。");
    return;
  }

  const base = appState.config ? JSON.parse(JSON.stringify(appState.config)) : { schema_version: 1 };
  const payload = {
    ...base,
    schema_version: base.schema_version || 1,
    device: {
      ...(base.device || {}),
      ip,
      adb_port: adbPort,
    },
    capture: {
      ...(base.capture || {}),
      resolution,
      fps,
      bitrate_mbps: bitrateMbps,
      codec: "h264",
      i_frame_interval: iFrameInterval,
      bitrate_mode: bitrateMode,
      audio_enabled: audioEnabled,
    },
  };

  dom.btnSaveConfig.disabled = true;
  try {
    const saved = await apiRequest("./api/v1/config", {
      method: "PUT",
      body: JSON.stringify(payload),
    });
    if (saved && typeof saved === "object" && saved.device) {
      populateConfigForm(saved);
    } else {
      appState.config = payload;
    }
    showFeedback(dom.captureFeedback, "采集配置已保存并应用。");
    pollStatus();
  } catch (err) {
    showAlert(dom.captureError, err.message || "保存配置失败");
  } finally {
    dom.btnSaveConfig.disabled = false;
  }
}

async function handleTestDevice() {
  hideElement(dom.captureError);
  hideElement(dom.captureFeedback);

  const ip = dom.inputTvIp.value.trim();
  const port = Number.parseInt(dom.inputAdbPort.value, 10) || 5555;
  if (!ip) {
    showAlert(dom.captureError, "请先填写电视 IP 地址。");
    return;
  }

  dom.btnTestDevice.disabled = true;
  try {
    let result;
    try {
      result = await apiRequest("./api/v1/device/test", {
        method: "POST",
        body: JSON.stringify({ ip, port }),
      });
    } catch (err) {
      if (err.status === 400) {
        result = await apiRequest("./api/v1/device/test", {
          method: "POST",
          body: JSON.stringify({ ip, adb_port: port }),
        });
      } else {
        throw err;
      }
    }
    const state = result?.state || "";
    const msg = ADB_STATE_LABELS[state] || `电视连接测试完成（状态：${state || "未知"}）`;
    if (state === "authorized" || state === "device") {
      showFeedback(dom.captureFeedback, msg, true);
    } else {
      showAlert(dom.captureError, msg);
    }
  } catch (err) {
    showAlert(dom.captureError, err.message || "测试电视连接失败");
  } finally {
    dom.btnTestDevice.disabled = false;
  }
}

async function handleServiceControl(action, label) {
  hideElement(dom.captureError);
  hideElement(dom.captureFeedback);
  const buttons = [dom.btnServiceStart, dom.btnServiceStop, dom.btnServiceRestart];
  buttons.forEach((b) => { b.disabled = true; });

  try {
    await apiRequest(`./api/v1/service/${action}`, {
      method: "POST",
      body: JSON.stringify({}),
    });
    showFeedback(dom.captureFeedback, `已执行：${label}`);
    await pollStatus();
  } catch (err) {
    showAlert(dom.captureError, err.message || `${label}失败`);
  } finally {
    buttons.forEach((b) => { b.disabled = false; });
  }
}

async function handleSaveHAConfig(event) {
  event.preventDefault();
  hideElement(dom.haError);
  hideElement(dom.haFeedback);

  const haBaseUrl = dom.inputHaUrl.value.trim();
  const token = dom.inputHaToken.value.trim();

  if (!haBaseUrl) {
    showAlert(dom.haError, "请填写 Home Assistant 地址。");
    return;
  }

  const payload = { haBaseUrl };
  if (token !== "") {
    payload.token = token;
  }

  dom.btnSaveHa.disabled = true;
  try {
    await apiRequest("./api/v1/remote/config", {
      method: "PUT",
      body: JSON.stringify(payload),
    });
    dom.inputHaToken.value = "";
    hideElement(dom.remoteError);
    showFeedback(dom.haFeedback, "Home Assistant 配置已保存（未重启视频采集）。");
    await Promise.all([loadRemote(), loadConfig()]);
  } catch (err) {
    showAlert(dom.haError, remoteErrorMessage(err.code, err.message));
  } finally {
    dom.btnSaveHa.disabled = false;
  }
}

async function handleTestHA() {
  hideElement(dom.haError);
  hideElement(dom.haFeedback);
  dom.btnTestHa.disabled = true;
  try {
    await apiRequest("./api/v1/remote/test", {
      method: "POST",
      body: JSON.stringify({}),
    });
    showFeedback(dom.haFeedback, "Home Assistant 连接与令牌验证成功。", true);
  } catch (err) {
    showAlert(dom.haError, remoteErrorMessage(err.code, err.message));
  } finally {
    dom.btnTestHa.disabled = false;
  }
}

/* ---------------- Online Update (GitHub Releases) ---------------- */

function stopUpdatePolling() {
  if (appState.updatePollTimer) {
    clearInterval(appState.updatePollTimer);
    appState.updatePollTimer = null;
  }
}

function renderUpdateSnapshot(snap) {
  if (!snap || typeof snap !== "object") {
    return;
  }
  const curVer = snap.currentVersion || appState.status?.version || "--";
  appState.preUpdateVersion = curVer;
  dom.updateCurrentVersion.textContent = curVer.startsWith("v") ? curVer : `v${curVer}`;

  const latest = snap.latest || null;
  const dl = snap.download || { state: "idle" };
  const hasUpdate = Boolean(latest && latest.hasUpdate);

  dom.settingsUpdateDot.hidden = !hasUpdate;
  dom.tabUpdateBadge.hidden = !hasUpdate;

  if (latest) {
    dom.updateLatestVersion.textContent = `v${latest.latestVersion}`;
    dom.updateStateTag.hidden = false;
    if (hasUpdate) {
      dom.updateStateTag.dataset.tone = "ok";
      dom.updateStateTag.textContent = latest.prerelease ? "有新预览版" : "有新版本";
    } else {
      dom.updateStateTag.dataset.tone = "neutral";
      dom.updateStateTag.textContent = "已是最新";
    }

    dom.updateMetaBox.hidden = false;
    dom.updateAssetName.textContent = latest.assetName || "--";
    const metaParts = [];
    if (latest.assetSize > 0) metaParts.push(formatBytes(latest.assetSize));
    if (latest.publishedAt) metaParts.push(formatTime(latest.publishedAt));
    dom.updateAssetMeta.textContent = metaParts.join(" · ") || "--";
    dom.updateAssetSha.textContent = latest.sha256 || "拉取时自动校验";

    if (latest.notes) {
      dom.updateNotes.textContent = latest.notes;
      dom.updateNotes.hidden = false;
    } else {
      dom.updateNotes.hidden = true;
    }

    if (latest.releaseUrl && typeof latest.releaseUrl === "string") {
      dom.linkGithubRelease.href = latest.releaseUrl;
      dom.linkGithubRelease.hidden = false;
    } else {
      dom.linkGithubRelease.hidden = true;
    }
  } else {
    dom.updateLatestVersion.textContent = "未检查";
    dom.updateStateTag.hidden = true;
    dom.updateMetaBox.hidden = true;
    dom.linkGithubRelease.hidden = true;
  }

  const inProgress = dl.state === "downloading" || dl.state === "verifying";
  const self = snap.selfUpdate || {};
  const canSelfUpdate = Boolean(self.capable);

  // One-click update is preferred; the .fpk path stays available as a fallback and
  // is the only option when the companion binaries need updating too.
  dom.btnApplyUpdate.hidden = !hasUpdate || !canSelfUpdate;
  dom.btnApplyUpdate.disabled = inProgress || appState.updateApplying;
  dom.btnFetchUpdate.hidden = !latest || !hasUpdate || canSelfUpdate || dl.state === "ready";
  dom.btnFetchUpdate.disabled = inProgress;
  dom.btnDownloadUpdate.hidden = dl.state !== "ready";

  if (hasUpdate && !canSelfUpdate) {
    dom.updateSelfHint.textContent = self.reason
      ? `当前无法一键更新：${self.reason}。请下载 .fpk 在飞牛应用中心覆盖安装。`
      : "当前安装方式无法一键更新，请下载 .fpk 在飞牛应用中心覆盖安装。";
    dom.updateSelfHint.hidden = false;
  } else {
    dom.updateSelfHint.hidden = true;
  }
  if (dl.state === "ready" && dl.readyFile) {
    dom.btnDownloadUpdate.download = dl.readyFile;
  }

  if (inProgress) {
    dom.updateProgressBox.hidden = false;
    const pct = Math.max(0, Math.min(100, Number(dl.percent || 0)));
    dom.updateProgressBar.value = pct;
    dom.updateProgressPct.textContent = `${pct}%`;
    if (dl.state === "verifying") {
      dom.updateProgressLabel.textContent = "下载完成，正在校验 SHA-256...";
    } else if (dl.totalBytes > 0) {
      dom.updateProgressLabel.textContent = `正在拉取 ${formatBytes(dl.downloadedBytes)} / ${formatBytes(dl.totalBytes)}`;
    } else {
      dom.updateProgressLabel.textContent = `正在拉取 ${formatBytes(dl.downloadedBytes)}...`;
    }
    if (!appState.updatePollTimer) {
      appState.updatePollTimer = setInterval(() => {
        loadUpdateStatus();
      }, 1000);
    }
  } else {
    stopUpdatePolling();
    dom.updateProgressBox.hidden = true;
    if (dl.state === "ready") {
      hideElement(dom.updateError);
      showFeedback(dom.updateFeedback, `v${dl.readyVersion || latest?.latestVersion || ""} 已通过 SHA-256 校验，可点击「下载 .fpk 到本地」。`, true);
    } else if (dl.state === "error" && dl.error) {
      hideElement(dom.updateFeedback);
      showAlert(dom.updateError, dl.error);
    }
  }
}

async function loadUpdateStatus() {
  try {
    const snap = await apiRequest("./api/v1/update");
    renderUpdateSnapshot(snap);
  } catch {
    // Silent on passive status poll.
  }
}

async function handleCheckUpdate(silent = false) {
  if (!silent) {
    hideElement(dom.updateError);
    hideElement(dom.updateFeedback);
    dom.btnCheckUpdate.disabled = true;
  }
  try {
    const snap = await apiRequest("./api/v1/update/check", {
      method: "POST",
      body: JSON.stringify({}),
    });
    renderUpdateSnapshot(snap);
    if (!silent) {
      if (snap?.latest?.hasUpdate) {
        showFeedback(dom.updateFeedback, `发现 GitHub 新版本 v${snap.latest.latestVersion}。`, true);
      } else {
        showFeedback(dom.updateFeedback, "当前已是 GitHub 最新版本。");
      }
    }
  } catch (err) {
    if (!silent) {
      showAlert(dom.updateError, err.message || "检查更新失败");
    }
  } finally {
    if (!silent) {
      dom.btnCheckUpdate.disabled = false;
    }
  }
}

async function handleFetchUpdate() {
  hideElement(dom.updateError);
  hideElement(dom.updateFeedback);
  dom.btnFetchUpdate.disabled = true;
  try {
    const snap = await apiRequest("./api/v1/update/fetch", {
      method: "POST",
      body: JSON.stringify({}),
    });
    renderUpdateSnapshot(snap);
  } catch (err) {
    showAlert(dom.updateError, err.message || "启动在线拉取失败");
    dom.btnFetchUpdate.disabled = false;
  }
}

async function handleApplyUpdate() {
  hideElement(dom.updateError);
  hideElement(dom.updateFeedback);
  dom.btnApplyUpdate.disabled = true;
  appState.updateApplying = true;
  dom.btnApplyUpdate.textContent = "正在更新…";

  try {
    const result = await apiRequest("./api/v1/update/apply", {
      method: "POST",
      body: JSON.stringify({}),
    });
    const target = result?.version || "新版本";
    showFeedback(dom.updateFeedback, `已安装 ${target}，服务正在重启，请稍候…`, true);
    webLog("info", `已应用在线更新：${target}，等待服务重启`);
    watchUpdateRestart(target);
  } catch (err) {
    appState.updateApplying = false;
    dom.btnApplyUpdate.textContent = "立即更新并重启";
    dom.btnApplyUpdate.disabled = false;
    showAlert(dom.updateError, err.message || "应用更新失败");
    webLog("error", `在线更新失败：${err.message || err.code || "unknown"}`);
  }
}

// The process re-execs itself, so the socket drops briefly and then reports the new version.
function watchUpdateRestart(targetVersion) {
  stopUpdatePolling();
  const deadline = Date.now() + 90000;
  const tick = async () => {
    try {
      const status = await apiRequest("./api/v1/status");
      const running = status?.version || "";
      if (running && running !== "dev" && running !== appState.preUpdateVersion) {
        showFeedback(dom.updateFeedback, `已更新到 v${running}，正在刷新页面…`, true);
        webLog("info", `服务已重启，当前版本 v${running}`);
        setTimeout(() => window.location.reload(), 1200);
        return;
      }
    } catch {
      // Expected while the process is starting up.
    }
    if (Date.now() > deadline) {
      showAlert(dom.updateError, "更新后服务未在 90 秒内恢复，请到飞牛应用中心手动重启应用或覆盖安装 .fpk。");
      return;
    }
    setTimeout(tick, 1500);
  };
  setTimeout(tick, 2000);
}

/* ---------------- Screenshots ---------------- */

function formatBytes(bytes) {
  const num = Number(bytes || 0);
  if (num < 1024) return `${num} B`;
  if (num < 1024 * 1024) return `${(num / 1024).toFixed(1)} KB`;
  return `${(num / (1024 * 1024)).toFixed(2)} MB`;
}

function formatTime(value) {
  if (!value) return "";
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return String(value);
  return date.toLocaleString("zh-CN", { hour12: false });
}

async function handleTakeScreenshot() {
  hideElement(dom.videoAlert);
  dom.btnTakeScreenshot.disabled = true;
  try {
    const snap = await apiRequest("./api/v1/screenshots", {
      method: "POST",
      body: JSON.stringify({}),
    });
    const name = snap?.name ? `（${snap.name}）` : "";
    showFeedback(dom.videoFeedback, `截图已保存${name}`);
    if (!dom.screenshotsModal.hidden) {
      await loadScreenshots();
    }
  } catch (err) {
    showAlert(dom.videoAlert, err.message || "截图失败");
  } finally {
    dom.btnTakeScreenshot.disabled = false;
  }
}

async function loadScreenshots() {
  hideElement(dom.screenshotsError);
  dom.screenshotsGrid.textContent = "";
  try {
    const data = await apiRequest("./api/v1/screenshots");
    const list = Array.isArray(data)
      ? data
      : Array.isArray(data?.screenshots)
        ? data.screenshots
        : Array.isArray(data?.items)
          ? data.items
          : [];

    dom.screenshotsCount.textContent = `${list.length} 张`;
    dom.screenshotsEmpty.hidden = list.length > 0;

    for (const item of list) {
      if (!item || !item.name) continue;
      const url = `./api/v1/screenshots/${encodeURIComponent(item.name)}`;

      const card = document.createElement("article");
      card.className = "screenshot-item";

      const img = document.createElement("img");
      img.className = "screenshot-thumb";
      img.src = url;
      img.loading = "lazy";
      img.alt = `电视截图 ${item.name}`;

      const meta = document.createElement("div");
      meta.className = "screenshot-meta";

      const nameEl = document.createElement("div");
      nameEl.className = "screenshot-name";
      nameEl.textContent = item.name;

      const subEl = document.createElement("div");
      subEl.className = "screenshot-sub";
      const created = formatTime(item.createdAt ?? item.created_at);
      subEl.textContent = [formatBytes(item.size), created].filter(Boolean).join(" · ");

      const links = document.createElement("div");
      links.className = "screenshot-links";

      const openLink = document.createElement("a");
      openLink.className = "screenshot-link";
      openLink.href = url;
      openLink.target = "_blank";
      openLink.rel = "noopener noreferrer";
      openLink.textContent = "查看原图";

      const dlLink = document.createElement("a");
      dlLink.className = "screenshot-link";
      dlLink.href = url;
      dlLink.download = item.name;
      dlLink.textContent = "下载";

      links.append(openLink, dlLink);
      meta.append(nameEl, subEl, links);
      card.append(img, meta);
      dom.screenshotsGrid.append(card);
    }
  } catch (err) {
    showAlert(dom.screenshotsError, err.message || "加载历史截图失败");
  }
}

/* ---------------- Top Bar Overflow Menu (phones) ---------------- */

function setTopbarMenuOpen(open) {
  if (!dom.topbarSecondary) {
    return;
  }
  dom.topbarSecondary.classList.toggle("is-open", open);
  if (dom.btnTopbarMore) {
    dom.btnTopbarMore.setAttribute("aria-expanded", open ? "true" : "false");
  }
}

function topbarMenuIsOpen() {
  return Boolean(dom.topbarSecondary && dom.topbarSecondary.classList.contains("is-open"));
}

/* ---------------- Remote Dock / Drawer, Theater & Fullscreen ---------------- */

function isInlineRemoteLayout() {
  if (document.body.classList.contains("theater-mode")) {
    return false;
  }
  return window.innerWidth > WIDE_BREAKPOINT_PX || window.innerWidth <= 768;
}

function setRemoteDrawerOpen(open) {
  document.body.classList.toggle("remote-drawer-open", open);
  dom.drawerBackdrop.hidden = !open;
  dom.btnRemoteDrawer.setAttribute("aria-expanded", open ? "true" : "false");
}

function toggleRemotePanel() {
  if (isInlineRemoteLayout()) {
    const collapsed = document.body.classList.toggle("remote-collapsed");
    dom.btnRemoteDrawer.setAttribute("aria-expanded", collapsed ? "false" : "true");
    if (!collapsed && window.innerWidth <= 768) {
      dom.remoteSection.scrollIntoView({ behavior: "smooth", block: "nearest" });
    }
    return;
  }
  const isOpen = document.body.classList.contains("remote-drawer-open");
  setRemoteDrawerOpen(!isOpen);
}

function closeRemotePanel() {
  if (isInlineRemoteLayout()) {
    document.body.classList.add("remote-collapsed");
    dom.btnRemoteDrawer.setAttribute("aria-expanded", "false");
    return;
  }
  setRemoteDrawerOpen(false);
}

function setTheaterMode(enabled) {
  document.body.classList.toggle("theater-mode", enabled);
  dom.btnTheater.setAttribute("aria-pressed", enabled ? "true" : "false");
  if (!enabled) {
    setRemoteDrawerOpen(false);
  }
}

async function handleFullscreen() {
  if (document.fullscreenElement) {
    try {
      await document.exitFullscreen();
    } catch {
      // Ignore exit error.
    }
    return;
  }

  if (typeof dom.videoStage.requestFullscreen === "function") {
    try {
      await dom.videoStage.requestFullscreen();
      return;
    } catch {
      // Fallback to in-app theater mode when iframe restricts Fullscreen API.
    }
  }

  setTheaterMode(true);
  showFeedback(dom.videoFeedback, "当前容器限制全屏 API，已切换为应用内剧场模式。");
}

/* ---------------- Runtime Log Panel ---------------- */

const LOG_PANEL_LIMIT = 400;
const LOG_PANEL_REFRESH_MS = 2000;
const LOG_PANEL_BACKGROUND_MS = 30000;

// ICE candidate helpers: the advertised addresses are the single best clue when a
// WebRTC picture never arrives (a private/LAN address from outside simply cannot work).
function describeIceCandidateLine(line) {
  const parts = String(line)
    .replace(/^a=candidate:/, "")
    .replace(/^candidate:/, "")
    .trim()
    .split(/\s+/);
  if (parts.length < 8) {
    return "未知";
  }
  const transport = parts[2] || "udp";
  const address = `${parts[4] || "?"}:${parts[5] || "?"}`;
  const type = parts[7] || "host";
  return `${type}/${transport} ${address}`;
}

function summarizeLocalIceCandidates() {
  const list = appState.localIceCandidates || [];
  if (list.length === 0) {
    return "未收集到本地候选地址";
  }
  const shown = list.slice(0, 4).join(", ");
  return list.length > 4 ? `${shown} …共 ${list.length} 个` : shown;
}

function extractSdpCandidates(sdp) {
  const lines = String(sdp || "")
    .split(/\r?\n/)
    .filter((line) => line.startsWith("a=candidate:"));
  if (lines.length === 0) {
    return "无（可能使用 trickle ICE）";
  }
  const described = [];
  const seen = new Set();
  for (const line of lines) {
    const detail = describeIceCandidateLine(line);
    const address = detail.split(" ").pop();
    if (seen.has(address)) {
      continue;
    }
    seen.add(address);
    described.push(detail);
    if (described.length >= 4) {
      break;
    }
  }
  return described.join(", ");
}

function formatLogTime(value) {
  const d = new Date(value);
  if (Number.isNaN(d.getTime())) {
    return "--:--:--";
  }
  const pad = (n, width = 2) => String(n).padStart(width, "0");
  return `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}.${pad(d.getMilliseconds(), 3)}`;
}

function formatLogLine(entry) {
  const level = String(entry.level || "info").toUpperCase().padEnd(5);
  const source = String(entry.source || "app");
  return `[${formatLogTime(entry.time)}] ${level} ${source}  ${entry.message || ""}`;
}

// Reported browser-side events make the player's decisions visible next to the
// pipeline logs, so one "复制全部" captures the whole story behind a black picture.
async function webLog(level, message) {
  const entry = {
    time: new Date().toISOString(),
    level: level || "info",
    source: "web",
    message: String(message || ""),
  };
  if (entry.level === "error") {
    dom.logErrorDot.hidden = false;
  }
  try {
    const resp = await fetch("./api/v1/logs/client", {
      method: "POST",
      credentials: "same-origin",
      headers: { ...CLIENT_HEADER, "Content-Type": "application/json" },
      body: JSON.stringify({ level: entry.level, message: entry.message }),
      keepalive: true,
    });
    if (!resp.ok) {
      throw new Error(`HTTP ${resp.status}`);
    }
  } catch {
    // Keep the event locally so the panel still shows it when the backend is unreachable.
    appState.logsLocalFallback.push(entry);
    if (appState.logsLocalFallback.length > 100) {
      appState.logsLocalFallback.shift();
    }
  }
}

function visibleLogEntries(entries) {
  const onlyProblems = dom.logsOnlyProblems.checked;
  return entries.filter((e) => {
    if (!onlyProblems) return true;
    return e.level === "error" || e.level === "warn";
  });
}

function renderLogs(entries) {
  const shown = visibleLogEntries(entries);
  const nearBottom = dom.logsContent.scrollTop + dom.logsContent.clientHeight >= dom.logsContent.scrollHeight - 40;

  dom.logsContent.textContent = "";
  if (shown.length === 0) {
    const empty = document.createElement("span");
    empty.textContent = entries.length === 0 ? "暂无日志记录。" : "当前筛选条件下没有日志。";
    dom.logsContent.appendChild(empty);
  } else {
    shown.forEach((entry, index) => {
      const span = document.createElement("span");
      const level = String(entry.level || "info");
      if (level === "error") {
        span.className = "log-line-error";
      } else if (level === "warn") {
        span.className = "log-line-warn";
      } else if (entry.source === "web") {
        span.className = "log-line-web";
      }
      span.textContent = formatLogLine(entry) + (index === shown.length - 1 ? "" : "\n");
      dom.logsContent.appendChild(span);
    });
  }

  dom.logsCount.textContent = `${shown.length} / ${entries.length} 条`;
  appState.logsCopyText = shown.map(formatLogLine).join("\n");

  if (nearBottom) {
    dom.logsContent.scrollTop = dom.logsContent.scrollHeight;
  }
}

async function loadLogs() {
  let entries = [];
  try {
    const payload = await apiRequest(`./api/v1/logs?tail=${LOG_PANEL_LIMIT}`);
    entries = Array.isArray(payload?.entries) ? payload.entries : [];
    hideElement(dom.logsError);
  } catch (err) {
    showAlert(dom.logsError, err.message || "读取日志失败");
    entries = [];
  }

  // Merge browser events that never reached the server, keeping chronological order.
  const merged = entries.concat(appState.logsLocalFallback);
  merged.sort((a, b) => new Date(a.time) - new Date(b.time));
  appState.logsEntries = merged;
  renderLogs(merged);
}

function stopLogsTimers() {
  if (appState.logsTimer) {
    clearInterval(appState.logsTimer);
    appState.logsTimer = null;
  }
}

function startLogsAutoRefresh() {
  stopLogsTimers();
  if (dom.logsAutorefresh.checked) {
    appState.logsTimer = setInterval(loadLogs, LOG_PANEL_REFRESH_MS);
  }
}

function openLogsModal() {
  dom.logsModal.hidden = false;
  dom.logErrorDot.hidden = true;
  hideElement(dom.logsFeedback);
  loadLogs();
  startLogsAutoRefresh();
}

function closeLogsModal() {
  dom.logsModal.hidden = true;
  stopLogsTimers();
}

async function copyLogs() {
  const text = appState.logsCopyText || "";
  if (!text) {
    showFeedback(dom.logsFeedback, "当前没有可复制的日志。");
    return;
  }
  try {
    if (navigator.clipboard && navigator.clipboard.writeText) {
      await navigator.clipboard.writeText(text);
    } else {
      // Fallback for non-secure contexts where the Clipboard API is unavailable.
      const area = document.createElement("textarea");
      area.value = text;
      area.setAttribute("readonly", "");
      area.style.position = "fixed";
      area.style.opacity = "0";
      document.body.appendChild(area);
      area.select();
      document.execCommand("copy");
      document.body.removeChild(area);
    }
    showFeedback(dom.logsFeedback, "日志已复制到剪贴板。", true);
  } catch {
    // Select the content so the user can copy manually if the API is blocked.
    const range = document.createRange();
    range.selectNodeContents(dom.logsContent);
    const selection = window.getSelection();
    selection.removeAllRanges();
    selection.addRange(range);
    showAlert(dom.logsError, "自动复制被浏览器拦截，日志已选中，请按 Ctrl/Cmd+C 手动复制。");
  }
}

// Light background check keeps the top-bar error dot honest while the panel is closed.
async function pollLogsForErrors() {
  if (!dom.logsModal.hidden) {
    return;
  }
  try {
    const payload = await apiRequest("./api/v1/logs?tail=40");
    const entries = Array.isArray(payload?.entries) ? payload.entries : [];
    if (entries.some((e) => e.level === "error")) {
      dom.logErrorDot.hidden = false;
    }
  } catch {
    // Background probe stays silent.
  }
}

/* ---------------- Event Binding & Init ---------------- */

function bindEvents() {
  if (dom.btnTopbarMore) {
    dom.btnTopbarMore.addEventListener("click", (event) => {
      event.stopPropagation();
      setTopbarMenuOpen(!topbarMenuIsOpen());
    });
  }
  // Any action chosen from the menu closes it.
  if (dom.topbarSecondary) {
    dom.topbarSecondary.addEventListener("click", (event) => {
      if (event.target.closest(".btn")) {
        setTopbarMenuOpen(false);
      }
    });
  }
  // Tapping anywhere else, or pressing Escape, dismisses the menu.
  document.addEventListener("click", (event) => {
    if (!topbarMenuIsOpen()) {
      return;
    }
    if (dom.btnTopbarMore && dom.btnTopbarMore.contains(event.target)) {
      return;
    }
    if (dom.topbarSecondary && dom.topbarSecondary.contains(event.target)) {
      return;
    }
    setTopbarMenuOpen(false);
  });

  dom.btnDeviceConnect.addEventListener("click", handleDeviceConnect);
  dom.btnDeviceDisconnect.addEventListener("click", handleDeviceDisconnect);
  if (dom.btnAudioMute) {
    dom.btnAudioMute.addEventListener("click", toggleAudioMute);
  }
  if (dom.inputAudioVolume) {
    dom.inputAudioVolume.addEventListener("input", handleAudioVolumeChange);
  }
  if (dom.btnToggleStats) {
    dom.btnToggleStats.addEventListener("click", () => setStatsVisible(!appState.statsVisible));
  }
  dom.btnRefreshPlayer.addEventListener("click", () => connectPlayer(true));
  dom.btnOverlayRetry.addEventListener("click", () => connectPlayer(true));
  for (const evt of ["loadeddata", "playing", "resize", "timeupdate"]) {
    dom.videoEl.addEventListener(evt, handleVideoProgress);
  }
  dom.videoEl.addEventListener("error", handleVideoError);
  dom.btnOverlaySettings.addEventListener("click", () => openSettingsModal("capture"));

  dom.btnOpenSettings.addEventListener("click", () => openSettingsModal("capture"));
  dom.btnCloseSettings.addEventListener("click", closeSettingsModal);
  dom.settingsModal.addEventListener("click", (event) => {
    if (event.target === dom.settingsModal) {
      closeSettingsModal();
    }
  });
  dom.tabCapture.addEventListener("click", () => switchSettingsTab("capture"));
  dom.tabHA.addEventListener("click", () => switchSettingsTab("ha"));
  dom.tabUpdate.addEventListener("click", () => {
    switchSettingsTab("update");
    loadUpdateStatus();
  });

  dom.btnCheckUpdate.addEventListener("click", () => handleCheckUpdate(false));
  dom.btnApplyUpdate.addEventListener("click", handleApplyUpdate);
  dom.btnFetchUpdate.addEventListener("click", handleFetchUpdate);

  dom.btnTakeScreenshot.addEventListener("click", handleTakeScreenshot);
  dom.btnOpenScreenshots.addEventListener("click", () => {
    dom.screenshotsModal.hidden = false;
    loadScreenshots();
  });

  dom.btnOpenLogs.addEventListener("click", openLogsModal);
  dom.btnCloseLogs.addEventListener("click", closeLogsModal);
  dom.btnRefreshLogs.addEventListener("click", () => {
    hideElement(dom.logsFeedback);
    loadLogs();
  });
  dom.btnCopyLogs.addEventListener("click", copyLogs);
  dom.logsAutorefresh.addEventListener("change", startLogsAutoRefresh);
  dom.logsOnlyProblems.addEventListener("change", () => renderLogs(appState.logsEntries));
  dom.logsModal.addEventListener("click", (event) => {
    if (event.target === dom.logsModal) {
      closeLogsModal();
    }
  });
  dom.btnRefreshScreenshots.addEventListener("click", loadScreenshots);
  dom.btnCloseScreenshots.addEventListener("click", () => {
    dom.screenshotsModal.hidden = true;
  });
  dom.screenshotsModal.addEventListener("click", (event) => {
    if (event.target === dom.screenshotsModal) {
      dom.screenshotsModal.hidden = true;
    }
  });

  dom.btnTheater.addEventListener("click", () => {
    setTheaterMode(!document.body.classList.contains("theater-mode"));
  });
  dom.btnFullscreen.addEventListener("click", handleFullscreen);

  dom.btnRemoteDrawer.addEventListener("click", toggleRemotePanel);
  dom.btnStageRemote.addEventListener("click", () => {
    if (document.fullscreenElement && typeof document.exitFullscreen === "function") {
      document.exitFullscreen().catch(() => {});
      setTheaterMode(true);
    }
    const isOpen = document.body.classList.contains("remote-drawer-open");
    setRemoteDrawerOpen(!isOpen);
  });
  dom.btnStageExit.addEventListener("click", () => {
    if (document.fullscreenElement && typeof document.exitFullscreen === "function") {
      document.exitFullscreen().catch(() => {});
    }
    setTheaterMode(false);
  });
  dom.btnCloseRemote.addEventListener("click", closeRemotePanel);
  dom.drawerBackdrop.addEventListener("click", () => setRemoteDrawerOpen(false));

  dom.btnGotoHASettings.addEventListener("click", () => openSettingsModal("ha"));
  dom.btnRemoteErrorSettings.addEventListener("click", () => openSettingsModal("ha"));

  for (const btn of dom.remoteButtons) {
    btn.addEventListener("click", () => {
      const actionId = btn.dataset.action;
      const label = btn.getAttribute("aria-label") || actionId;
      sendRemoteAction(actionId, label, btn);
    });
  }

  dom.captureForm.addEventListener("submit", handleSaveCaptureConfig);
  dom.btnTestDevice.addEventListener("click", handleTestDevice);
  dom.btnServiceStart.addEventListener("click", () => handleServiceControl("start", "启动采集"));
  dom.btnServiceStop.addEventListener("click", () => handleServiceControl("stop", "停止采集"));
  dom.btnServiceRestart.addEventListener("click", () => handleServiceControl("restart", "重启采集"));

  dom.haForm.addEventListener("submit", handleSaveHAConfig);
  dom.btnTestHa.addEventListener("click", handleTestHA);

  document.addEventListener("keydown", (event) => {
    if (event.key !== "Escape") return;
    if (topbarMenuIsOpen()) {
      setTopbarMenuOpen(false);
    } else if (!dom.settingsModal.hidden) {
      closeSettingsModal();
    } else if (!dom.logsModal.hidden) {
      closeLogsModal();
    } else if (!dom.screenshotsModal.hidden) {
      dom.screenshotsModal.hidden = true;
    } else if (document.body.classList.contains("remote-drawer-open")) {
      setRemoteDrawerOpen(false);
    } else if (document.body.classList.contains("theater-mode")) {
      setTheaterMode(false);
    }
  });

  window.addEventListener("pagehide", () => {
    if (appState.logsBackgroundTimer) {
      clearInterval(appState.logsBackgroundTimer);
      appState.logsBackgroundTimer = null;
    }
    if (appState.statsTimer) {
      clearInterval(appState.statsTimer);
      appState.statsTimer = null;
    }
    teardownPlayer(true);
  });
}

async function init() {
  try {
    const savedVol = Number(window.localStorage.getItem(AUDIO_VOLUME_STORAGE_KEY));
    if (Number.isFinite(savedVol) && savedVol >= 0 && savedVol <= 1) {
      appState.audioVolume = savedVol;
    }
  } catch {
    // Ignore storage errors.
  }
  bindEvents();
  setStatsVisible(readStoredBool(STATS_HUD_STORAGE_KEY, false));
  await Promise.all([loadConfig(), loadRemote(), pollStatus()]);
  appState.statusTimer = setInterval(pollStatus, POLL_INTERVAL_MS);
  appState.logsBackgroundTimer = setInterval(pollLogsForErrors, LOG_PANEL_BACKGROUND_MS);
  // Silently check GitHub Releases once on startup to surface an update dot when newer version exists.
  handleCheckUpdate(true);
  webLog("info", `页面已加载：${navigator.userAgent}`);
  webLog("info", `访问地址：${window.location.href}`);
}

init();
