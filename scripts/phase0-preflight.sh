#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat <<'EOF'
Usage: phase0-preflight.sh --host <ip> [--port <tv_port>] [--adb-server-port <server_port>] [--print-steps] [--help]

AIR_TV Phase 0 preflight helper.
Checks required local tools and verifies ADB over TCP connectivity to the target Android TV
without modifying the TV or installing any APK.

Options:
  --host <ip>                    Target TV LAN IP address (required)
  --port <tv_port>               Target TV ADB TCP port (default: 5555)
  --adb-server-port <port>       Local ADB server port passed to adb -P (default: 5038)
  --print-steps                  Print full reproducible Phase 0 (gates 1-5) commands and exit 0
  --help, -h                     Show this help message and exit 0

Exit codes:
  0  Connected (adb get-state == device), or --help / --print-steps succeeded
  1  adb connect or adb get-state failed
  2  Invalid or missing arguments
  3  Missing required local tools (adb, ffmpeg, mediamtx)
EOF
}

is_valid_port() {
  local val="$1"
  [[ "$val" =~ ^[0-9]+$ ]] || return 1
  (( 10#$val >= 1 && 10#$val <= 65535 ))
}

is_valid_host() {
  local val="$1"
  # Accept IPv4 or IPv6 literal only; reject spaces, shell metacharacters, schemes, paths.
  if [[ "$val" =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}$ ]]; then
    local IFS=.
    local -a octets
    read -r -a octets <<< "$val"
    for o in "${octets[@]}"; do
      (( 10#$o >= 0 && 10#$o <= 255 )) || return 1
    done
    return 0
  fi
  if [[ "$val" =~ ^[0-9A-Fa-f:]+$ && "$val" == *:* ]]; then
    return 0
  fi
  return 1
}

print_steps() {
  local host="$1"
  local tv_port="$2"
  local server_port="$3"
  local serial="${host}:${tv_port}"
  local local_forward_port="27183"
  local scid="1234abcd"
  local scrcpy_version="5.2"

  cat <<EOF
=== AIR_TV Phase 0 Reproducible Verification Steps ===
Target TV:         ${serial}
Local ADB server:  127.0.0.1:${server_port} (adb -P ${server_port}; never pass TV port to -P)

--- Gate 1: ADB over TCP connectivity ---
adb -P ${server_port} connect ${serial}
adb -P ${server_port} -s ${serial} get-state
# Expected: "device"

--- Gate 2: First-time USB/Network debugging authorization ---
# If get-state returns "unauthorized", confirm "Allow USB debugging" on the TV screen
# (never bypass, forge, or silently accept authorization), then re-run:
adb -P ${server_port} -s ${serial} get-state

--- Gate 3: scrcpy-server.jar standalone raw_stream=true over adb forward TCP + static screen check ---
# 3.1 Push scrcpy-server.jar to /data/local/tmp (no APK install)
adb -P ${server_port} -s ${serial} push ./scrcpy-server.jar /data/local/tmp/airtv-scrcpy.jar

# 3.2 Forward local loopback port to scrcpy abstract socket (using explicit scid)
adb -P ${server_port} -s ${serial} forward tcp:${local_forward_port} localabstract:scrcpy_${scid}

# 3.3 Start scrcpy-server standalone (keep stdout/stderr for logs only; video comes from TCP 127.0.0.1:${local_forward_port})
adb -P ${server_port} -s ${serial} shell \\
  CLASSPATH=/data/local/tmp/airtv-scrcpy.jar app_process / com.genymobile.scrcpy.Server ${scrcpy_version} \\
  scid=${scid} \\
  tunnel_forward=true \\
  audio=false \\
  control=false \\
  cleanup=false \\
  raw_stream=true \\
  video_codec=h264 \\
  max_size=1920 \\
  max_fps=30 \\
  video_bit_rate=4000000 \\
  video_codec_options=i-frame-interval=2,repeat-previous-frame-after:long=100000

# 3.4 In another terminal, pull raw H.264 from 127.0.0.1:${local_forward_port} (NOT adb shell stdout)
# and inspect H.264 profile/level/resolution + static screen frame emission:
nc 127.0.0.1 ${local_forward_port} | head -c 2097152 > /tmp/airtv-phase0-sample.h264
ffprobe -v error -show_streams -select_streams v:0 /tmp/airtv-phase0-sample.h264

# 3.5 Static screen check: leave TV on a completely static screen for 15-30 seconds and verify
# frames & keyframes continue arriving (check byte growth and ffprobe packet timestamps):
timeout 20 nc 127.0.0.1 ${local_forward_port} | wc -c

--- Gate 4: 1080P/30 FPS 30-minute stability & FFmpeg copy-only remux ---
# 4.1 Primary local RTMP remux (no transcoding; -c:v copy only):
nc 127.0.0.1 ${local_forward_port} | ffmpeg \\
  -fflags nobuffer -probesize 32768 -analyzeduration 500000 \\
  -f h264 -use_wallclock_as_timestamps 1 -i pipe:0 \\
  -an -c:v copy -f flv rtmp://127.0.0.1:1935/airtv

# 4.2 Optional local RTSP TCP fallback (if FLV/RTMP exhibits raw H.264 delay/compat issues):
# nc 127.0.0.1 ${local_forward_port} | ffmpeg \\
#   -fflags nobuffer -probesize 32768 -analyzeduration 500000 \\
#   -f h264 -use_wallclock_as_timestamps 1 -i pipe:0 \\
#   -an -c:v copy -f rtsp -rtsp_transport tcp rtsp://127.0.0.1:8554/airtv

# Run continuously for >= 30 minutes and record CPU/RSS, drops, and timestamp smoothness.

--- Gate 5: MediaMTX WHEP playback, HLS fallback & fnOS gateway/glibc checks ---
# 5.1 Start MediaMTX (signaling/API/RTMP/RTSP/HLS bound to 127.0.0.1; only WebRTC ICE UDP on LAN)
#     and verify WHEP playback in Chrome/Edge/Safari, H.264 profile/level acceptance, and first-frame latency:
curl -i -X OPTIONS http://127.0.0.1:8889/airtv/whep
# Verify optional HLS fallback endpoint if needed:
curl -I http://127.0.0.1:8888/airtv/index.m3u8

# 5.2 On target fnOS NAS, verify:
#   - adb glibc compatibility: ldd \$(command -v adb) && adb version
#   - Unified gateway prefix forwarding (/app/airtv) and airtv.sock permissions/group
#   - Cleanup forward when done:
adb -P ${server_port} -s ${serial} forward --remove tcp:${local_forward_port}
EOF
}

host=""
tv_port="5555"
server_port="5038"
mode_print_steps="false"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --host)
      if [[ $# -lt 2 || -z "$2" ]]; then
        echo "ERROR: --host requires a value" >&2
        exit 2
      fi
      host="$2"
      shift 2
      ;;
    --port)
      if [[ $# -lt 2 || -z "$2" ]]; then
        echo "ERROR: --port requires a value" >&2
        exit 2
      fi
      tv_port="$2"
      shift 2
      ;;
    --adb-server-port)
      if [[ $# -lt 2 || -z "$2" ]]; then
        echo "ERROR: --adb-server-port requires a value" >&2
        exit 2
      fi
      server_port="$2"
      shift 2
      ;;
    --print-steps)
      mode_print_steps="true"
      shift
      ;;
    --help|-h)
      usage
      exit 0
      ;;
    *)
      echo "ERROR: unknown argument: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

if [[ -z "$host" ]]; then
  echo "ERROR: --host is required" >&2
  usage >&2
  exit 2
fi

if ! is_valid_host "$host"; then
  echo "ERROR: invalid --host value: $host" >&2
  exit 2
fi

if ! is_valid_port "$tv_port"; then
  echo "ERROR: invalid --port value: $tv_port (expected 1-65535)" >&2
  exit 2
fi

if ! is_valid_port "$server_port"; then
  echo "ERROR: invalid --adb-server-port value: $server_port (expected 1-65535)" >&2
  exit 2
fi

if [[ "$mode_print_steps" == "true" ]]; then
  print_steps "$host" "$tv_port" "$server_port"
  exit 0
fi

missing=()
for tool in adb ffmpeg mediamtx; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    missing+=("$tool")
  fi
done

if [[ ${#missing[@]} -gt 0 ]]; then
  echo "MISSING: ${missing[*]}" >&2
  exit 3
fi

serial="${host}:${tv_port}"
echo "Checking ADB connection to ${serial} via local ADB server port ${server_port}..."

if ! connect_out="$(adb -P "$server_port" connect "$serial" 2>&1)"; then
  echo "ADB connect failed: ${connect_out}" >&2
  exit 1
fi
echo "adb connect: ${connect_out}"

if ! state_out="$(adb -P "$server_port" -s "$serial" get-state 2>&1)"; then
  echo "ADB get-state failed: ${state_out}" >&2
  if [[ "$state_out" == *"unauthorized"* ]]; then
    echo "HINT: Please confirm 'Allow USB debugging' on the TV screen and re-run." >&2
  fi
  exit 1
fi

state_trimmed="$(printf '%s' "$state_out" | tr -d '\r\n ')"
echo "adb get-state: ${state_trimmed}"

if [[ "$state_trimmed" == "device" ]]; then
  echo "OK: TV ${serial} is connected and authorized."
  exit 0
fi

if [[ "$state_trimmed" == "unauthorized" ]]; then
  echo "ERROR: TV ${serial} is unauthorized. Please confirm debugging authorization on the TV screen." >&2
else
  echo "ERROR: TV ${serial} is not ready (state: ${state_trimmed})." >&2
fi
exit 1
