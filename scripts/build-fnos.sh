#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd -- "${SCRIPT_DIR}/.." && pwd)"

PKG_SRC_DIR="${ROOT_DIR}/packaging/fnos/airtv"
BINARY_PATH="${ROOT_DIR}/build/airtv"
CACHE_EXTRACTED_DIR="${ROOT_DIR}/third_party/cache/extracted"
LICENSES_MD="${ROOT_DIR}/third_party/LICENSES.md"
OUT_DIR="${ROOT_DIR}/dist"
FNPACK_BIN=""

MODE=""
VERSION_OVERRIDE=""
CERT_FILE="${FNPACK_CERT_FILE:-}"
KEY_FILE="${FNPACK_KEY_FILE:-}"

usage() {
  cat <<'EOF'
Usage: build-fnos.sh (--unsigned | --sign --cert <path> --key <path>) [options]

Assembles a clean staging copy of packaging/fnos/airtv/ (never modifying the
git working tree), injects the Go binary, pinned third-party binaries,
scrcpy-server.jar, and license files, validates the staged package, and invokes
fnpack build to write the resulting .fpk and .sha256 into dist/.

Modes (choose exactly one):
  --unsigned                Build an unsigned check package (marked non-release)
  --sign                    Build a signed release package (requires --cert & --key)

Options:
  --cert <path>             Path to fnOS developer certificate PEM (for --sign)
  --key <path>              Path to fnOS developer private key PEM (for --sign)
  --version <ver>           Override manifest version in staging copy (e.g. v0.1.0 or 0.1.0)
  --binary <path>           Path to built linux/amd64 airtv binary (default: build/airtv)
  --cache-dir <path>        Path to extracted third-party dir (default: third_party/cache/extracted)
  --fnpack <path>           Path to fnpack executable (default: <cache-dir>/tools/fnpack or PATH)
  --out-dir <path>          Output directory for .fpk and .sha256 (default: dist)
  -h, --help                Show this help message
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --unsigned)
      [[ -z "$MODE" || "$MODE" == "unsigned" ]] || { printf 'ERROR: --unsigned and --sign are mutually exclusive\n' >&2; exit 2; }
      MODE="unsigned"
      shift
      ;;
    --sign)
      [[ -z "$MODE" || "$MODE" == "sign" ]] || { printf 'ERROR: --unsigned and --sign are mutually exclusive\n' >&2; exit 2; }
      MODE="sign"
      shift
      ;;
    --cert)
      [[ $# -ge 2 ]] || { printf 'ERROR: missing value for --cert\n' >&2; exit 2; }
      CERT_FILE="$2"
      shift 2
      ;;
    --key)
      [[ $# -ge 2 ]] || { printf 'ERROR: missing value for --key\n' >&2; exit 2; }
      KEY_FILE="$2"
      shift 2
      ;;
    --version)
      [[ $# -ge 2 ]] || { printf 'ERROR: missing value for --version\n' >&2; exit 2; }
      VERSION_OVERRIDE="$2"
      shift 2
      ;;
    --binary)
      [[ $# -ge 2 ]] || { printf 'ERROR: missing value for --binary\n' >&2; exit 2; }
      BINARY_PATH="$2"
      shift 2
      ;;
    --cache-dir)
      [[ $# -ge 2 ]] || { printf 'ERROR: missing value for --cache-dir\n' >&2; exit 2; }
      CACHE_EXTRACTED_DIR="$2"
      shift 2
      ;;
    --fnpack)
      [[ $# -ge 2 ]] || { printf 'ERROR: missing value for --fnpack\n' >&2; exit 2; }
      FNPACK_BIN="$2"
      shift 2
      ;;
    --out-dir)
      [[ $# -ge 2 ]] || { printf 'ERROR: missing value for --out-dir\n' >&2; exit 2; }
      OUT_DIR="$2"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      printf 'ERROR: unknown argument: %s\n' "$1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

if [[ -z "$MODE" ]]; then
  printf 'ERROR: must specify either --unsigned or --sign\n' >&2
  usage >&2
  exit 2
fi

if [[ "$MODE" == "sign" ]]; then
  if [[ -z "$CERT_FILE" || -z "$KEY_FILE" ]]; then
    printf 'ERROR: --sign requires --cert <path> and --key <path>\n' >&2
    exit 2
  fi
  if [[ ! -s "$CERT_FILE" || ! -s "$KEY_FILE" ]]; then
    printf 'ERROR: signing certificate or key file is missing or empty\n' >&2
    exit 1
  fi
fi

if [[ -z "$FNPACK_BIN" ]]; then
  if [[ -x "${CACHE_EXTRACTED_DIR}/tools/fnpack" ]]; then
    FNPACK_BIN="${CACHE_EXTRACTED_DIR}/tools/fnpack"
  elif command -v fnpack >/dev/null 2>&1; then
    FNPACK_BIN="$(command -v fnpack)"
  else
    printf 'ERROR: fnpack executable not found (run scripts/fetch-third-party.sh or pass --fnpack)\n' >&2
    exit 1
  fi
fi

if [[ ! -x "$FNPACK_BIN" ]]; then
  printf 'ERROR: fnpack is not executable: %s\n' "$FNPACK_BIN" >&2
  exit 1
fi

for required_input in \
  "$BINARY_PATH" \
  "${CACHE_EXTRACTED_DIR}/bin/adb" \
  "${CACHE_EXTRACTED_DIR}/bin/ffmpeg" \
  "${CACHE_EXTRACTED_DIR}/bin/mediamtx" \
  "${CACHE_EXTRACTED_DIR}/share/scrcpy-server.jar" \
  "${CACHE_EXTRACTED_DIR}/licenses/adb-NOTICE.txt" \
  "${CACHE_EXTRACTED_DIR}/licenses/ffmpeg-LICENSE.txt" \
  "${CACHE_EXTRACTED_DIR}/licenses/mediamtx-LICENSE" \
  "$LICENSES_MD"; do
  if [[ ! -s "$required_input" ]]; then
    printf 'ERROR: required input missing or empty: %s\n' "$required_input" >&2
    exit 1
  fi
done

if [[ ! -d "$PKG_SRC_DIR" ]]; then
  printf 'ERROR: fnOS packaging directory missing: %s\n' "$PKG_SRC_DIR" >&2
  exit 1
fi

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

validate_json() {
  local file="$1"
  if command -v python3 >/dev/null 2>&1; then
    python3 -m json.tool "$file" >/dev/null
  elif command -v jq >/dev/null 2>&1; then
    jq empty "$file" >/dev/null
  else
    printf 'ERROR: neither python3 nor jq available to validate JSON (%s)\n' "$file" >&2
    return 1
  fi
}

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/airtv-fnos-build.XXXXXX")"
cleanup() {
  rm -rf "$WORK_DIR"
}
trap cleanup EXIT

STAGE_DIR="${WORK_DIR}/airtv"
FPK_WORK_DIR="${WORK_DIR}/fpk-out"
mkdir -p "$FPK_WORK_DIR"
cp -R "$PKG_SRC_DIR" "$STAGE_DIR"

# Determine package version (and update staged manifest only if --version was supplied).
MANIFEST_PATH="${STAGE_DIR}/manifest"
if [[ -n "$VERSION_OVERRIDE" ]]; then
  PKG_VERSION="${VERSION_OVERRIDE#v}"
  if [[ ! "$PKG_VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+([.-][0-9A-Za-z.-]+)?$ ]]; then
    printf 'ERROR: invalid --version value: %s\n' "$VERSION_OVERRIDE" >&2
    exit 2
  fi
  awk -v ver="$PKG_VERSION" '
    BEGIN { updated = 0 }
    /^version=/ { print "version=" ver; updated = 1; next }
    { print }
    END { if (!updated) exit 1 }
  ' "$MANIFEST_PATH" > "${MANIFEST_PATH}.tmp"
  mv -f "${MANIFEST_PATH}.tmp" "$MANIFEST_PATH"
else
  PKG_VERSION="$(awk -F= '/^version=/{print $2; exit}' "$MANIFEST_PATH")"
fi

if [[ -z "$PKG_VERSION" ]]; then
  printf 'ERROR: could not determine version from %s\n' "$MANIFEST_PATH" >&2
  exit 1
fi

# Inject Go binary, third-party binaries, scrcpy-server.jar, and license files into staging copy.
mkdir -p "${STAGE_DIR}/app/bin" "${STAGE_DIR}/app/share" "${STAGE_DIR}/app/licenses"

cp "$BINARY_PATH" "${STAGE_DIR}/app/bin/airtv"
cp "${CACHE_EXTRACTED_DIR}/bin/adb" "${STAGE_DIR}/app/bin/adb"
cp "${CACHE_EXTRACTED_DIR}/bin/ffmpeg" "${STAGE_DIR}/app/bin/ffmpeg"
cp "${CACHE_EXTRACTED_DIR}/bin/mediamtx" "${STAGE_DIR}/app/bin/mediamtx"
chmod 0755 \
  "${STAGE_DIR}/app/bin/airtv" \
  "${STAGE_DIR}/app/bin/adb" \
  "${STAGE_DIR}/app/bin/ffmpeg" \
  "${STAGE_DIR}/app/bin/mediamtx"

cp "${CACHE_EXTRACTED_DIR}/share/scrcpy-server.jar" "${STAGE_DIR}/app/share/scrcpy-server.jar"
chmod 0644 "${STAGE_DIR}/app/share/scrcpy-server.jar"

cp "$LICENSES_MD" "${STAGE_DIR}/app/LICENSES.md"
cp "${CACHE_EXTRACTED_DIR}/licenses/adb-NOTICE.txt" "${STAGE_DIR}/app/licenses/adb-NOTICE.txt"
cp "${CACHE_EXTRACTED_DIR}/licenses/ffmpeg-LICENSE.txt" "${STAGE_DIR}/app/licenses/ffmpeg-LICENSE.txt"
cp "${CACHE_EXTRACTED_DIR}/licenses/mediamtx-LICENSE" "${STAGE_DIR}/app/licenses/mediamtx-LICENSE"
chmod 0644 \
  "${STAGE_DIR}/app/LICENSES.md" \
  "${STAGE_DIR}/app/licenses/adb-NOTICE.txt" \
  "${STAGE_DIR}/app/licenses/ffmpeg-LICENSE.txt" \
  "${STAGE_DIR}/app/licenses/mediamtx-LICENSE"

# Ensure all lifecycle scripts remain executable.
chmod 0755 "${STAGE_DIR}"/cmd/*

# Pre-pack verification of staged package.
verify_staged_package() {
  local required_files=(
    "manifest"
    "ICON.PNG"
    "ICON_256.PNG"
    "config/privilege"
    "config/resource"
    "app/ui/config"
    "cmd/main"
    "app/bin/airtv"
    "app/bin/adb"
    "app/bin/ffmpeg"
    "app/bin/mediamtx"
    "app/share/scrcpy-server.jar"
    "app/LICENSES.md"
    "app/licenses/adb-NOTICE.txt"
    "app/licenses/ffmpeg-LICENSE.txt"
    "app/licenses/mediamtx-LICENSE"
  )
  local rel
  for rel in "${required_files[@]}"; do
    if [[ ! -s "${STAGE_DIR}/${rel}" ]]; then
      printf 'ERROR: staged package missing or empty file: %s\n' "$rel" >&2
      return 1
    fi
  done

  # Validate required manifest keys and forbid disallowed fields.
  local expected_kv=(
    "appname=airtv"
    "display_name=AIR_TV"
    "platform=x86"
    "source=thirdparty"
    "desktop_uidir=ui"
    "desktop_applaunchname=airtv.main"
    "checkport=false"
  )
  local kv
  for kv in "${expected_kv[@]}"; do
    if ! grep -Fxq -- "$kv" "$MANIFEST_PATH"; then
      printf 'ERROR: manifest missing expected line: %s\n' "$kv" >&2
      return 1
    fi
  done
  if grep -Eq '^(service_port|os_min_version)=' "$MANIFEST_PATH"; then
    printf 'ERROR: manifest must not declare service_port or os_min_version\n' >&2
    return 1
  fi
  if grep -Fxq 'platform=all' "$MANIFEST_PATH"; then
    printf 'ERROR: manifest must not declare platform=all\n' >&2
    return 1
  fi

  # Validate JSON config files.
  validate_json "${STAGE_DIR}/app/ui/config"
  validate_json "${STAGE_DIR}/config/privilege"
  validate_json "${STAGE_DIR}/config/resource"

  # Validate cmd/* scripts syntax and executable bit.
  local script
  for script in "${STAGE_DIR}"/cmd/*; do
    if [[ ! -x "$script" ]]; then
      printf 'ERROR: lifecycle script not executable: %s\n' "$script" >&2
      return 1
    fi
    bash -n "$script"
  done

  # Validate runtime binaries are executable.
  local bin
  for bin in airtv adb ffmpeg mediamtx; do
    if [[ ! -x "${STAGE_DIR}/app/bin/${bin}" ]]; then
      printf 'ERROR: runtime binary not executable: app/bin/%s\n' "$bin" >&2
      return 1
    fi
  done

  # Guard against accidentally bundling signing keys or runtime secrets.
  if find "$STAGE_DIR" -type f \( -name '*.key' -o -name '*.pem' -o -name 'ha-token' -o -name 'adbkey*' \) | grep -q .; then
    printf 'ERROR: secret or key material detected inside staging directory\n' >&2
    return 1
  fi
}

verify_staged_package

# Inspect fnpack build flags cleanly before invoking.
FNPACK_HELP="$("$FNPACK_BIN" build --help 2>&1 || true)"

FNPACK_ARGS=("build")
USE_DIRECTORY_FLAG=0
if printf '%s' "$FNPACK_HELP" | grep -q -- '--directory'; then
  USE_DIRECTORY_FLAG=1
  FNPACK_ARGS+=("--directory" "$STAGE_DIR")
fi

if [[ "$MODE" == "unsigned" ]]; then
  if printf '%s' "$FNPACK_HELP" | grep -q -- '--nosign'; then
    FNPACK_ARGS+=("--nosign")
  else
    printf 'ERROR: fnpack build does not advertise --nosign; output of `fnpack build --help`:\n%s\n' "$FNPACK_HELP" >&2
    exit 1
  fi
  OUTPUT_NAME="airtv-${PKG_VERSION}-x86_64-unsigned-nonrelease.fpk"
else
  if printf '%s' "$FNPACK_HELP" | grep -q -- '--key' && printf '%s' "$FNPACK_HELP" | grep -q -- '--cert'; then
    FNPACK_ARGS+=("--key" "$KEY_FILE" "--cert" "$CERT_FILE")
  else
    printf 'ERROR: fnpack build does not advertise --key/--cert; output of `fnpack build --help`:\n%s\n' "$FNPACK_HELP" >&2
    exit 1
  fi
  OUTPUT_NAME="airtv-${PKG_VERSION}-x86_64.fpk"
fi

if [[ "$USE_DIRECTORY_FLAG" -eq 1 ]]; then
  (cd "$FPK_WORK_DIR" && "$FNPACK_BIN" "${FNPACK_ARGS[@]}")
else
  (cd "$STAGE_DIR" && "$FNPACK_BIN" "${FNPACK_ARGS[@]}")
fi

BUILT_FPK="$(find "$FPK_WORK_DIR" "$STAGE_DIR" -maxdepth 2 -type f -name '*.fpk' | head -n 1)"
if [[ -z "$BUILT_FPK" || ! -s "$BUILT_FPK" ]]; then
  printf 'ERROR: fnpack build completed without producing a .fpk file\n' >&2
  exit 1
fi

mkdir -p "$OUT_DIR"
FINAL_FPK="${OUT_DIR}/${OUTPUT_NAME}"
mv -f "$BUILT_FPK" "$FINAL_FPK"

FPK_SHA256="$(compute_sha256 "$FINAL_FPK")"
printf '%s  %s\n' "$FPK_SHA256" "$OUTPUT_NAME" > "${FINAL_FPK}.sha256"

printf 'Built fnOS package (%s): %s\n' "$MODE" "$FINAL_FPK"
printf 'SHA-256: %s\n' "$FPK_SHA256"
