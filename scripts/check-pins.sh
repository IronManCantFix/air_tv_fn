#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd -- "${SCRIPT_DIR}/.." && pwd)"

VERSIONS_FILE="${ROOT_DIR}/third_party/versions.env"
LICENSES_FILE="${ROOT_DIR}/third_party/LICENSES.md"
WORKFLOW_FILE="${ROOT_DIR}/.github/workflows/build.yml"

errors=0

fail() {
  printf 'ERROR: %s\n' "$1" >&2
  errors=$((errors + 1))
}

is_dummy_sha256() {
  local h="$1"
  # Reject repeated single character (e.g. 0000... or ffff...)
  if [[ "$h" =~ ^([0-9a-f])\1{63}$ ]]; then
    return 0
  fi
  # Reject short repeating patterns of length 2, 4, or 8
  local p2="${h:0:2}" p4="${h:0:4}" p8="${h:0:8}"
  if [[ "$h" == "$(printf '%0.s'"$p2" {1..32})" ]] \
    || [[ "$h" == "$(printf '%0.s'"$p4" {1..16})" ]] \
    || [[ "$h" == "$(printf '%0.s'"$p8" {1..8})" ]]; then
    return 0
  fi
  # Reject obvious sequential hex placeholders
  if [[ "$h" == "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" ]]; then
    return 0
  fi
  return 1
}

check_versions_file() {
  if [[ ! -f "$VERSIONS_FILE" ]]; then
    fail "missing ${VERSIONS_FILE}"
    return
  fi

  local line_no=0
  local key val raw_line trimmed
  local -a url_keys=()
  local -a sha_keys=()
  local -a all_keys=()

  while IFS= read -r raw_line || [[ -n "$raw_line" ]]; do
    line_no=$((line_no + 1))
    # Strip trailing CR if present
    raw_line="${raw_line%$'\r'}"
    trimmed="${raw_line#"${raw_line%%[![:space:]]*}"}"
    [[ -z "$trimmed" || "$trimmed" == \#* ]] && continue

    if [[ "$trimmed" != *=* ]]; then
      fail "third_party/versions.env:${line_no}: expected KEY=VALUE assignment"
      continue
    fi

    key="${trimmed%%=*}"
    val="${trimmed#*=}"

    # Strip matching surrounding quotes
    if [[ "$val" =~ ^\"(.*)\"$ ]]; then
      val="${BASH_REMATCH[1]}"
    elif [[ "$val" =~ ^\'(.*)\'$ ]]; then
      val="${BASH_REMATCH[1]}"
    fi

    if [[ ! "$key" =~ ^[A-Z0-9_]+$ ]]; then
      fail "third_party/versions.env:${line_no}: invalid key '${key}'"
      continue
    fi

    all_keys+=("$key")

    if [[ -z "$val" ]]; then
      fail "third_party/versions.env:${line_no}: ${key} must not be empty"
      continue
    fi

    # Reject any use of floating "latest" versions or URLs (case-insensitive).
    if printf '%s' "$val" | grep -iq 'latest'; then
      fail "third_party/versions.env:${line_no}: ${key} must not contain 'latest' (got '${val}')"
    fi

    if [[ "$key" == *_URL ]]; then
      url_keys+=("$key")
      if [[ ! "$val" =~ ^https://[^[:space:]]+$ ]]; then
        fail "third_party/versions.env:${line_no}: ${key} must be a valid https:// URL (got '${val}')"
      fi
    fi

    if [[ "$key" == *_SHA256 ]]; then
      sha_keys+=("$key")
      if [[ ! "$val" =~ ^[0-9a-f]{64}$ ]]; then
        fail "third_party/versions.env:${line_no}: ${key} must be 64 lowercase hex chars (got '${val}')"
      elif is_dummy_sha256 "$val"; then
        fail "third_party/versions.env:${line_no}: ${key} looks like a dummy placeholder hash"
      fi
    fi
  done <"$VERSIONS_FILE"

  local required_keys=(
    GO_VERSION
    NODE_VERSION
    FNPACK_VERSION
    FNPACK_URL
    FNPACK_SHA256
    SCRCPY_VERSION
    SCRCPY_SERVER_URL
    SCRCPY_SERVER_SHA256
    MEDIAMTX_VERSION
    MEDIAMTX_URL
    MEDIAMTX_SHA256
    ADB_PLATFORM_TOOLS_VERSION
    ADB_PLATFORM_TOOLS_URL
    ADB_PLATFORM_TOOLS_SHA256
    FFMPEG_VERSION
    FFMPEG_URL
    FFMPEG_SHA256
  )

  local req found k
  for req in "${required_keys[@]}"; do
    found=0
    for k in "${all_keys[@]+"${all_keys[@]}"}"; do
      if [[ "$k" == "$req" ]]; then
        found=1
        break
      fi
    done
    if [[ "$found" -eq 0 ]]; then
      fail "third_party/versions.env: missing required key ${req}"
    fi
  done

  # Ensure every *_URL has a matching *_SHA256 and vice versa.
  local uk prefix expected_sha sk
  for uk in "${url_keys[@]+"${url_keys[@]}"}"; do
    prefix="${uk%_URL}"
    expected_sha="${prefix}_SHA256"
    found=0
    for sk in "${sha_keys[@]+"${sha_keys[@]}"}"; do
      if [[ "$sk" == "$expected_sha" ]]; then
        found=1
        break
      fi
    done
    if [[ "$found" -eq 0 ]]; then
      fail "third_party/versions.env: ${uk} has no matching ${expected_sha}"
    fi
  done

  for sk in "${sha_keys[@]+"${sha_keys[@]}"}"; do
    prefix="${sk%_SHA256}"
    expected_url="${prefix}_URL"
    found=0
    for uk in "${url_keys[@]+"${url_keys[@]}"}"; do
      if [[ "$uk" == "$expected_url" ]]; then
        found=1
        break
      fi
    done
    if [[ "$found" -eq 0 ]]; then
      fail "third_party/versions.env: ${sk} has no matching ${expected_url}"
    fi
  done

  if [[ "${#url_keys[@]}" -eq 0 ]]; then
    fail "third_party/versions.env: no *_URL entries found"
  fi
}

check_licenses_file() {
  if [[ ! -s "$LICENSES_FILE" ]]; then
    fail "missing or empty ${LICENSES_FILE}"
  fi
}

check_workflow_file() {
  if [[ ! -f "$WORKFLOW_FILE" ]]; then
    fail "missing ${WORKFLOW_FILE}"
    return
  fi

  local required_patterns=(
    "CGO_ENABLED=0"
    "go test -race"
    "node --test"
    "fnpack"
    "pull_request"
    "tags"
  )

  local pat
  for pat in "${required_patterns[@]}"; do
    if ! grep -Fq -- "$pat" "$WORKFLOW_FILE"; then
      fail ".github/workflows/build.yml: missing required token '${pat}'"
    fi
  done

  # Ensure every `uses:` action reference is pinned to a full 40-char commit SHA.
  local line
  while IFS= read -r line; do
    if [[ "$line" =~ ^[[:space:]]*-[[:space:]]*uses:[[:space:]]*([^[:space:]#]+) ]] \
      || [[ "$line" =~ ^[[:space:]]*uses:[[:space:]]*([^[:space:]#]+) ]]; then
      local ref="${BASH_REMATCH[1]}"
      # Local actions (./...) are allowed; external actions must pin a 40-char hex SHA.
      if [[ "$ref" != ./* && ! "$ref" =~ @[0-9a-f]{40}$ ]]; then
        fail ".github/workflows/build.yml: action '${ref}' is not pinned to a 40-char commit SHA"
      fi
    fi
  done <"$WORKFLOW_FILE"

  # Ensure workflow-level permissions do not grant contents: write globally.
  if ! grep -Eq '^permissions:[[:space:]]*$' "$WORKFLOW_FILE"; then
    fail ".github/workflows/build.yml: missing top-level permissions block"
  fi
  if awk '/^permissions:/{in_p=1; next} /^[^[:space:]]/{in_p=0} in_p && /contents:[[:space:]]*write/{found=1} END{exit !found}' "$WORKFLOW_FILE"; then
    fail ".github/workflows/build.yml: top-level permissions must not grant contents: write"
  fi
}

check_versions_file
check_licenses_file
check_workflow_file

if [[ "$errors" -gt 0 ]]; then
  printf 'Pin check FAILED (%d error(s)).\n' "$errors" >&2
  exit 1
fi

printf 'Pin check PASSED.\n'
