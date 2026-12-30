import test from "node:test";
import assert from "node:assert/strict";
import {
  statusLabel,
  statusTone,
  remoteAvailability,
  formatCapture,
  remoteErrorMessage,
  shouldRetryWebRTC,
  preferredTransport,
  playerActionFor,
  formatBitrateKbps,
  formatLatencyMs,
  formatStatsHUD,
} from "./state.mjs";
import { parseMasterPlaylist } from "./hlsplayer.mjs";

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

test("TestShouldRetryWebRTC", () => {
  const now = 1_000_000;

  // No recorded failure: nothing to retry, WebRTC is tried normally.
  assert.equal(shouldRetryWebRTC("", 0, now), false);

  // A fresh failure keeps suppressing WebRTC.
  assert.equal(shouldRetryWebRTC("UDP 不可达", now - 1000, now), false);

  // Once the failure is old enough, WebRTC is worth another attempt.
  assert.equal(shouldRetryWebRTC("UDP 不可达", now - 60_000, now), true);

  // A browser without RTCPeerConnection is a capability limit, never retried.
  assert.equal(
    shouldRetryWebRTC("当前浏览器不支持 WebRTC", Number.MAX_SAFE_INTEGER, now),
    false
  );
});

test("TestPreferredTransport", () => {
  const now = 1_000_000;

  // First attempt always tries WebRTC.
  assert.equal(preferredTransport("", 0, false, now), "webrtc");

  // Recent failure falls back to HLS without waiting.
  assert.equal(preferredTransport("UDP 不可达", now - 5000, false, now), "hls");

  // Stale failure retries WebRTC (e.g. user moved back onto the LAN).
  assert.equal(preferredTransport("UDP 不可达", now - 90_000, false, now), "webrtc");

  // Manual refresh always retries WebRTC, even right after a failure.
  assert.equal(preferredTransport("UDP 不可达", now - 1000, true, now), "webrtc");

  // Unsupported browser stays on HLS even on manual refresh.
  assert.equal(
    preferredTransport("当前浏览器不支持 WebRTC", Number.MAX_SAFE_INTEGER, true, now),
    "hls"
  );
});

test("TestPlayerActionFor", () => {
  // Idle player + live stream: start playing.
  assert.equal(playerActionFor("streaming", true, "idle"), "connect");

  // A previous attempt failed but the stream is live again: retry, do not stay stuck
  // on the error overlay (the "refreshed and it never reconnected" symptom).
  assert.equal(playerActionFor("streaming", true, "error"), "reconnect");

  // Already playing: leave it alone.
  assert.equal(playerActionFor("streaming", true, "webrtc"), "none");
  assert.equal(playerActionFor("streaming", true, "hls"), "none");

  // Stream not ready yet: do not connect (this is what caused WHEP 404 races).
  assert.equal(playerActionFor("streaming", false, "idle"), "none");

  // Pipeline not streaming: tear down anything running, do nothing when idle.
  assert.equal(playerActionFor("backoff", true, "webrtc"), "teardown");
  assert.equal(playerActionFor("stopped", false, "idle"), "none");
  assert.equal(playerActionFor("streaming", undefined, "idle"), "connect");
});

test("TestFormatStatsHelpers", () => {
  assert.equal(formatBitrateKbps(0), "--");
  assert.equal(formatBitrateKbps(640), "640 kbps");
  assert.equal(formatBitrateKbps(8450), "8.45 Mbps");

  assert.equal(formatLatencyMs(-1), "--");
  assert.equal(formatLatencyMs(42.4), "42 ms");
  assert.equal(formatLatencyMs(2450), "2.5 s");

  const rows = formatStatsHUD({
    mode: "webrtc",
    width: 1920,
    height: 1080,
    fps: 29.8,
    recvKbps: 8100,
    sourceKbps: 8200,
    latencyMs: 55,
    jitterMs: 4,
    packetsLost: 0,
    audioActive: true,
    audioKbps: 128,
  });
  assert.equal(rows[0].value, "WebRTC · 音画");
  assert.equal(rows[1].value, "1920×1080 · 29.8 FPS");
  assert.equal(rows[2].value, "8.10 Mbps");
  assert.equal(rows[3].value, "8.20 Mbps");
  assert.equal(rows[4].value, "55 ms");
  assert.equal(rows[5].value, "丢包 0 · 抖动 4 ms");
  assert.equal(rows[6].value, "128 kbps");
});

test("TestParseMasterPlaylistAudioTrack", () => {
  const playlist = [
    "#EXTM3U",
    "#EXT-X-VERSION:9",
    "#EXT-X-INDEPENDENT-SEGMENTS",
    '#EXT-X-MEDIA:TYPE="AUDIO",GROUP-ID="audio",NAME="audio",AUTOSELECT=YES,DEFAULT=YES,URI="audio1_stream.m3u8?session=abc"',
    '#EXT-X-STREAM-INF:BANDWIDTH=8000000,CODECS="avc1.640028,mp4a.40.2",AUDIO="audio"',
    "video1_stream.m3u8?session=abc",
  ].join("\n");

  const variant = parseMasterPlaylist(playlist);
  assert.ok(variant);
  assert.equal(variant.uri, "video1_stream.m3u8?session=abc");
  assert.equal(variant.audioUri, "audio1_stream.m3u8?session=abc");
  assert.equal(variant.codecs, "avc1.640028,mp4a.40.2");
});
