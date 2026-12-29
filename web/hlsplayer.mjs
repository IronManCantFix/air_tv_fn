// Minimal live HLS (fMP4) player built on Media Source Extensions.
//
// Why it exists: WebRTC media needs a direct UDP path from the browser to the NAS
// (ICE port 8189). When the page is opened through the fnOS gateway from another
// network, or UDP is filtered, ICE never connects and the picture stays black.
// HLS travels over the same authenticated same-origin HTTP gateway as the page,
// so it works wherever the UI itself loads. Chrome/Edge/Firefox on desktop have
// no native HLS, and bundling hls.js would add a large third-party dependency for
// the single, fixed stream format MediaMTX produces (fMP4, H.264, no audio).

const MAX_LIVE_LAG_S = 6;
const LIVE_EDGE_OFFSET_S = 1.2;
const KEEP_BACK_BUFFER_S = 20;
const MAX_CONSECUTIVE_ERRORS = 6;
const FETCH_TIMEOUT_MS = 8000;

/**
 * Parses an HLS multivariant playlist and returns the first variant.
 * Returns null when the text is not a multivariant playlist.
 */
export function parseMasterPlaylist(text) {
  if (typeof text !== "string" || !text.startsWith("#EXTM3U")) {
    return null;
  }
  const lines = text.split(/\r?\n/).map((l) => l.trim());
  for (let i = 0; i < lines.length; i += 1) {
    const line = lines[i];
    if (!line.startsWith("#EXT-X-STREAM-INF:")) {
      continue;
    }
    const codecsMatch = /CODECS="([^"]+)"/.exec(line);
    for (let j = i + 1; j < lines.length; j += 1) {
      const next = lines[j];
      if (next === "" || next.startsWith("#")) {
        continue;
      }
      return { uri: next, codecs: codecsMatch ? codecsMatch[1] : "" };
    }
  }
  return null;
}

/**
 * Parses an HLS media playlist into init segment URI and numbered media segments.
 * Returns null when the text has no media segments structure.
 */
export function parseMediaPlaylist(text) {
  if (typeof text !== "string" || !text.startsWith("#EXTM3U")) {
    return null;
  }
  const lines = text.split(/\r?\n/).map((l) => l.trim());
  let mediaSequence = 0;
  let targetDuration = 2;
  let initUri = "";
  let pendingDuration = null;
  const segments = [];
  let sawMediaTag = false;

  for (const line of lines) {
    if (line.startsWith("#EXT-X-MEDIA-SEQUENCE:")) {
      mediaSequence = Number.parseInt(line.slice(22), 10) || 0;
      sawMediaTag = true;
    } else if (line.startsWith("#EXT-X-TARGETDURATION:")) {
      targetDuration = Number.parseFloat(line.slice(22)) || targetDuration;
      sawMediaTag = true;
    } else if (line.startsWith("#EXT-X-MAP:")) {
      const m = /URI="([^"]+)"/.exec(line);
      if (m) initUri = m[1];
    } else if (line.startsWith("#EXTINF:")) {
      pendingDuration = Number.parseFloat(line.slice(8)) || 0;
      sawMediaTag = true;
    } else if (line !== "" && !line.startsWith("#") && pendingDuration !== null) {
      segments.push({
        uri: line,
        duration: pendingDuration,
        seq: mediaSequence + segments.length,
      });
      pendingDuration = null;
    }
  }

  if (!sawMediaTag) {
    return null;
  }
  return { mediaSequence, targetDuration, initUri, segments };
}

/**
 * Picks which segment sequence number to load next.
 * Starts near the live edge, and jumps forward if the playlist window has
 * already slid past what we were going to load (we fell behind).
 */
export function nextSegmentSeq(segments, currentNext) {
  if (!Array.isArray(segments) || segments.length === 0) {
    return currentNext;
  }
  const first = segments[0].seq;
  const last = segments[segments.length - 1].seq;
  if (currentNext === null || currentNext === undefined) {
    return Math.max(first, last - 1);
  }
  if (currentNext < first) {
    return Math.max(first, last - 1);
  }
  return currentNext;
}

export function mediaSourceCtor() {
  if (typeof window === "undefined") return null;
  return window.ManagedMediaSource || window.MediaSource || null;
}

export function isMSEHLSSupported(codecs = "avc1.640028") {
  const MS = mediaSourceCtor();
  if (!MS || typeof MS.isTypeSupported !== "function") {
    return false;
  }
  return MS.isTypeSupported(`video/mp4; codecs="${codecs}"`);
}

function sleep(ms, signal) {
  return new Promise((resolve) => {
    const timer = setTimeout(resolve, ms);
    if (signal) {
      signal.addEventListener("abort", () => {
        clearTimeout(timer);
        resolve();
      }, { once: true });
    }
  });
}

export class MSEHLSPlayer {
  constructor(videoEl, masterUrl, { onError, onPlaying } = {}) {
    this.video = videoEl;
    this.masterUrl = new URL(masterUrl, window.location.href).href;
    this.onError = onError || (() => {});
    this.onPlaying = onPlaying || (() => {});
    this.abort = new AbortController();
    this.objectUrl = "";
    this.mediaSource = null;
    this.sourceBuffer = null;
    this.stopped = false;
    this.playingNotified = false;
  }

  async fetchWithTimeout(url, asText) {
    const timeoutCtl = new AbortController();
    const onAbort = () => timeoutCtl.abort();
    this.abort.signal.addEventListener("abort", onAbort, { once: true });
    const timer = setTimeout(() => timeoutCtl.abort(), FETCH_TIMEOUT_MS);
    try {
      const resp = await fetch(url, {
        credentials: "same-origin",
        cache: "no-store",
        signal: timeoutCtl.signal,
      });
      if (!resp.ok) {
        if (resp.status === 404) {
          throw new Error("HLS 列表不存在（HTTP 404），视频流可能尚未输出");
        }
        if (resp.status === 403) {
          throw new Error("HLS 请求被拒绝（HTTP 403）");
        }
        throw new Error(`HTTP ${resp.status}`);
      }
      return asText ? await resp.text() : await resp.arrayBuffer();
    } finally {
      clearTimeout(timer);
      this.abort.signal.removeEventListener("abort", onAbort);
    }
  }

  waitUpdateEnd() {
    const sb = this.sourceBuffer;
    if (!sb || !sb.updating) return Promise.resolve();
    return new Promise((resolve, reject) => {
      const done = () => {
        sb.removeEventListener("updateend", done);
        sb.removeEventListener("error", fail);
        resolve();
      };
      const fail = () => {
        sb.removeEventListener("updateend", done);
        sb.removeEventListener("error", fail);
        reject(new Error("SourceBuffer 追加失败"));
      };
      sb.addEventListener("updateend", done);
      sb.addEventListener("error", fail);
    });
  }

  async append(data) {
    await this.waitUpdateEnd();
    if (this.stopped) return;
    try {
      this.sourceBuffer.appendBuffer(data);
    } catch (err) {
      if (err && err.name === "QuotaExceededError") {
        await this.trimBackBuffer(true);
        await this.waitUpdateEnd();
        this.sourceBuffer.appendBuffer(data);
      } else {
        throw err;
      }
    }
    await this.waitUpdateEnd();
  }

  async trimBackBuffer(aggressive = false) {
    const sb = this.sourceBuffer;
    const v = this.video;
    if (!sb || sb.updating || sb.buffered.length === 0) return;
    const keep = aggressive ? 4 : KEEP_BACK_BUFFER_S;
    const removeEnd = v.currentTime - keep;
    const start = sb.buffered.start(0);
    if (removeEnd - start > 1) {
      sb.remove(start, removeEnd);
      await this.waitUpdateEnd();
    }
  }

  syncLiveEdge() {
    const v = this.video;
    const buf = v.buffered;
    if (!buf || buf.length === 0) return;
    const end = buf.end(buf.length - 1);
    const start = buf.start(0);
    if (v.currentTime < start || end - v.currentTime > MAX_LIVE_LAG_S) {
      v.currentTime = Math.max(start, end - LIVE_EDGE_OFFSET_S);
    }
    if (v.paused) {
      v.play().catch(() => {});
    }
  }

  async openMediaSource(mime) {
    const MS = mediaSourceCtor();
    if (!MS) throw new Error("浏览器不支持 Media Source Extensions");
    if (!MS.isTypeSupported(mime)) {
      throw new Error(`浏览器不支持该视频编码（${mime}）`);
    }
    const ms = new MS();
    this.mediaSource = ms;
    // ManagedMediaSource (iOS Safari 17.1+) only attaches when remote playback is off.
    this.video.disableRemotePlayback = true;
    this.objectUrl = URL.createObjectURL(ms);
    this.video.removeAttribute("src");
    this.video.srcObject = null;
    this.video.src = this.objectUrl;
    await new Promise((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error("MediaSource 打开超时")), FETCH_TIMEOUT_MS);
      ms.addEventListener("sourceopen", () => {
        clearTimeout(timer);
        resolve();
      }, { once: true });
    });
    this.sourceBuffer = ms.addSourceBuffer(mime);
    this.sourceBuffer.mode = "segments";
  }

  async start() {
    const onPlaying = () => {
      if (!this.playingNotified && !this.stopped) {
        this.playingNotified = true;
        this.onPlaying();
      }
    };
    this.video.addEventListener("playing", onPlaying);
    this.removePlayingListener = () => this.video.removeEventListener("playing", onPlaying);

    let mediaUrl = "";
    let codecs = "";
    let errors = 0;
    let nextSeq = null;
    let initLoaded = "";

    while (!this.stopped) {
      try {
        if (!mediaUrl) {
          // The variant URI carries a MediaMTX muxer session id; re-resolve it after errors.
          const masterText = await this.fetchWithTimeout(this.masterUrl, true);
          const variant = parseMasterPlaylist(masterText);
          mediaUrl = variant ? new URL(variant.uri, this.masterUrl).href : this.masterUrl;
          codecs = variant ? variant.codecs : "";
        }
        if (!this.sourceBuffer) {
          const videoCodec = (codecs.split(",").map((c) => c.trim()).find((c) => c.startsWith("avc1"))) || "avc1.640028";
          await this.openMediaSource(`video/mp4; codecs="${videoCodec}"`);
        }

        const mediaText = await this.fetchWithTimeout(mediaUrl, true);
        const playlist = parseMediaPlaylist(mediaText);
        if (!playlist || playlist.segments.length === 0) {
          throw new Error("HLS 播放列表暂无可用分片");
        }

        if (playlist.initUri) {
          const initUrl = new URL(playlist.initUri, mediaUrl).href;
          // A new init URI means MediaMTX restarted the muxer (e.g. resolution change).
          if (initUrl !== initLoaded) {
            const initData = await this.fetchWithTimeout(initUrl, false);
            if (this.stopped) break;
            await this.append(initData);
            initLoaded = initUrl;
            nextSeq = null;
          }
        }

        nextSeq = nextSegmentSeq(playlist.segments, nextSeq);
        for (const seg of playlist.segments) {
          if (this.stopped) break;
          if (seg.seq < nextSeq) continue;
          const data = await this.fetchWithTimeout(new URL(seg.uri, mediaUrl).href, false);
          if (this.stopped) break;
          await this.append(data);
          nextSeq = seg.seq + 1;
          this.syncLiveEdge();
        }

        await this.trimBackBuffer();
        this.syncLiveEdge();
        errors = 0;
        await sleep(Math.max(500, (playlist.targetDuration * 1000) / 2), this.abort.signal);
      } catch (err) {
        if (this.stopped) break;
        errors += 1;
        if (errors >= 2) {
          mediaUrl = "";
        }
        if (errors >= MAX_CONSECUTIVE_ERRORS) {
          this.onError(err);
          return;
        }
        await sleep(1000, this.abort.signal);
      }
    }
  }

  stop() {
    this.stopped = true;
    this.abort.abort();
    if (this.removePlayingListener) this.removePlayingListener();
    try {
      if (this.mediaSource && this.mediaSource.readyState === "open") {
        this.mediaSource.endOfStream();
      }
    } catch {
      // Ignore teardown errors.
    }
    if (this.objectUrl) {
      URL.revokeObjectURL(this.objectUrl);
      this.objectUrl = "";
    }
    this.sourceBuffer = null;
    this.mediaSource = null;
  }
}
