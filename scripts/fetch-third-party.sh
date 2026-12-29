#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd -- "${SCRIPT_DIR}/.." && pwd)"
VERSIONS_FILE="${ROOT_DIR}/third_party/versions.env"
CACHE_DIR="${ROOT_DIR}/third_party/cache"

usage() {
  cat <<'EOF'
Usage: fetch-third-party.sh [--cache-dir <dir>] [--help]

Downloads pinned third-party artifacts defined in third_party/versions.env into
third_party/cache/, verifies every SHA-256 checksum BEFORE extraction, and
extracts runtime binaries, scrcpy-server.jar, fnpack, and upstream license files.
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --cache-dir)
      [[ $# -ge 2 ]] || { printf 'Missing argument for --cache-dir\n' >&2; exit 2; }
      CACHE_DIR="$2"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      printf 'Unknown argument: %s\n' "$1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

if [[ ! -f "$VERSIONS_FILE" ]]; then
  printf 'ERROR: missing %s\n' "$VERSIONS_FILE" >&2
  exit 1
fi

# shellcheck source=../third_party/versions.env
source "$VERSIONS_FILE"

for cmd in curl tar unzip; do
  if ! command -v "$cmd" >/dev/null 2>&1; then
    printf 'ERROR: required tool not found: %s\n' "$cmd" >&2
    exit 1
  fi
done

compute_sha256() {
  local file="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$file" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$file" | awk '{print $1}'
  else
    printf 'ERROR: neither sha256sum nor shasum found\n' >&2
    return 1
  fi
}

verify_sha256() {
  local file="$1"
  local expected="$2"
  local actual
  actual="$(compute_sha256 "$file")"
  if [[ "$actual" != "$expected" ]]; then
    printf 'ERROR: SHA-256 mismatch for %s\n  expected: %s\n  actual:   %s\n' "$file" "$expected" "$actual" >&2
    return 1
  fi
}

download_and_verify() {
  local name="$1"
  local url="$2"
  local expected_sha="$3"
  local dest="$4"

  if [[ -f "$dest" ]]; then
    if verify_sha256 "$dest" "$expected_sha" 2>/dev/null; then
      printf '[cache hit] %s (%s)\n' "$name" "$expected_sha"
      return 0
    fi
    printf '[cache invalid] re-downloading %s\n' "$name"
    rm -f "$dest"
  fi

  local tmp="${dest}.part.$$"
  rm -f "$tmp"
  printf '[download] %s <- %s\n' "$name" "$url"
  if ! curl -fsSL --retry 3 --retry-delay 2 --connect-timeout 20 -o "$tmp" "$url"; then
    rm -f "$tmp"
    printf 'ERROR: failed to download %s from %s\n' "$name" "$url" >&2
    return 1
  fi

  if ! verify_sha256 "$tmp" "$expected_sha"; then
    rm -f "$tmp"
    return 1
  fi

  mv -f "$tmp" "$dest"
  printf '[verified] %s (%s)\n' "$name" "$expected_sha"
}

DOWNLOAD_DIR="${CACHE_DIR}/downloads"
EXTRACT_DIR="${CACHE_DIR}/extracted"
mkdir -p "$DOWNLOAD_DIR"

FNPACK_ARCHIVE="${DOWNLOAD_DIR}/fnpack-${FNPACK_VERSION}-linux-amd64"
SCRCPY_ARCHIVE="${DOWNLOAD_DIR}/scrcpy-server-v${SCRCPY_VERSION}.jar"
MEDIAMTX_ARCHIVE="${DOWNLOAD_DIR}/mediamtx_v${MEDIAMTX_VERSION}_linux_amd64.tar.gz"
ADB_ARCHIVE="${DOWNLOAD_DIR}/platform-tools_r${ADB_PLATFORM_TOOLS_VERSION}-linux.zip"
FFMPEG_ARCHIVE="${DOWNLOAD_DIR}/ffmpeg-${FFMPEG_VERSION}-linux64.tar.xz"

download_and_verify "fnpack ${FNPACK_VERSION}" "$FNPACK_URL" "$FNPACK_SHA256" "$FNPACK_ARCHIVE"
download_and_verify "scrcpy-server ${SCRCPY_VERSION}" "$SCRCPY_SERVER_URL" "$SCRCPY_SERVER_SHA256" "$SCRCPY_ARCHIVE"
download_and_verify "mediamtx ${MEDIAMTX_VERSION}" "$MEDIAMTX_URL" "$MEDIAMTX_SHA256" "$MEDIAMTX_ARCHIVE"
download_and_verify "platform-tools ${ADB_PLATFORM_TOOLS_VERSION}" "$ADB_PLATFORM_TOOLS_URL" "$ADB_PLATFORM_TOOLS_SHA256" "$ADB_ARCHIVE"
download_and_verify "ffmpeg ${FFMPEG_VERSION}" "$FFMPEG_URL" "$FFMPEG_SHA256" "$FFMPEG_ARCHIVE"

# Extract into a fresh staging directory first, then swap atomically.
WORK_DIR="$(mktemp -d "${CACHE_DIR}/.extract.XXXXXX")"
cleanup() {
  rm -rf "$WORK_DIR"
}
trap cleanup EXIT

STAGED="${WORK_DIR}/extracted"
mkdir -p "${STAGED}/tools" "${STAGED}/bin" "${STAGED}/share" "${STAGED}/licenses"

# 1. fnpack CLI (build-time tool)
cp "$FNPACK_ARCHIVE" "${STAGED}/tools/fnpack"
chmod 0755 "${STAGED}/tools/fnpack"

# 2. scrcpy-server.jar
cp "$SCRCPY_ARCHIVE" "${STAGED}/share/scrcpy-server.jar"
chmod 0644 "${STAGED}/share/scrcpy-server.jar"

# 3. MediaMTX binary + MIT LICENSE
MTX_TMP="${WORK_DIR}/mediamtx"
mkdir -p "$MTX_TMP"
tar -xzf "$MEDIAMTX_ARCHIVE" -C "$MTX_TMP"
cp "${MTX_TMP}/mediamtx" "${STAGED}/bin/mediamtx"
chmod 0755 "${STAGED}/bin/mediamtx"
cp "${MTX_TMP}/LICENSE" "${STAGED}/licenses/mediamtx-LICENSE"
chmod 0644 "${STAGED}/licenses/mediamtx-LICENSE"

# 4. Android platform-tools adb binary + NOTICE.txt
ADB_TMP="${WORK_DIR}/adb"
mkdir -p "$ADB_TMP"
unzip -q "$ADB_ARCHIVE" "platform-tools/adb" "platform-tools/NOTICE.txt" -d "$ADB_TMP"
cp "${ADB_TMP}/platform-tools/adb" "${STAGED}/bin/adb"
chmod 0755 "${STAGED}/bin/adb"
cp "${ADB_TMP}/platform-tools/NOTICE.txt" "${STAGED}/licenses/adb-NOTICE.txt"
chmod 0644 "${STAGED}/licenses/adb-NOTICE.txt"

# 5. FFmpeg static binary + LGPL LICENSE.txt
FFMPEG_TMP="${WORK_DIR}/ffmpeg"
mkdir -p "$FFMPEG_TMP"
tar -xJf "$FFMPEG_ARCHIVE" -C "$FFMPEG_TMP"
FFMPEG_BIN="$(find "$FFMPEG_TMP" -maxdepth 3 -type f -path '*/bin/ffmpeg' | head -n 1)"
FFMPEG_LIC="$(find "$FFMPEG_TMP" -maxdepth 2 -type f -name 'LICENSE.txt' | head -n 1)"
if [[ -z "$FFMPEG_BIN" || -z "$FFMPEG_LIC" ]]; then
  printf 'ERROR: expected bin/ffmpeg and LICENSE.txt not found in %s\n' "$FFMPEG_ARCHIVE" >&2
  exit 1
fi
cp "$FFMPEG_BIN" "${STAGED}/bin/ffmpeg"
chmod 0755 "${STAGED}/bin/ffmpeg"
cp "$FFMPEG_LIC" "${STAGED}/licenses/ffmpeg-LICENSE.txt"
chmod 0644 "${STAGED}/licenses/ffmpeg-LICENSE.txt"

# Verify all expected extracted files are non-empty.
for f in \
  "${STAGED}/tools/fnpack" \
  "${STAGED}/bin/adb" \
  "${STAGED}/bin/ffmpeg" \
  "${STAGED}/bin/mediamtx" \
  "${STAGED}/share/scrcpy-server.jar" \
  "${STAGED}/licenses/adb-NOTICE.txt" \
  "${STAGED}/licenses/ffmpeg-LICENSE.txt" \
  "${STAGED}/licenses/mediamtx-LICENSE"; do
  if [[ ! -s "$f" ]]; then
    printf 'ERROR: extracted artifact missing or empty: %s\n' "$f" >&2
    exit 1
  fi
done

rm -rf "$EXTRACT_DIR"
mv "$STAGED" "$EXTRACT_DIR"

printf 'Third-party artifacts verified and extracted to %s\n' "$EXTRACT_DIR"
