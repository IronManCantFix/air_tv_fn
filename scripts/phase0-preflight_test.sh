#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
script="$root/scripts/phase0-preflight.sh"

# 1. --help prints usage with key flags and exits 0
out="$("$script" --help)"
[[ "$out" == *"--host"* && "$out" == *"--adb-server-port"* && "$out" == *"--print-steps"* ]]

# 2. --print-steps prints reproducible Phase 0 gates 1-5 commands
steps="$("$script" --host 192.168.5.20 --print-steps)"
[[ "$steps" == *"raw_stream=true"* ]]
[[ "$steps" == *"-s 192.168.5.20:5555"* ]]
[[ "$steps" == *"-P 5038"* ]]
[[ "$steps" == *"/data/local/tmp/airtv-scrcpy.jar"* ]]
[[ "$steps" == *"localabstract:scrcpy_"* ]]
[[ "$steps" == *"i-frame-interval=2,repeat-previous-frame-after:long=100000"* ]]
[[ "$steps" == *"-c:v copy"* ]]
[[ "$steps" == *"whep"* ]]

# 3. --port and --adb-server-port remain distinct (TV port never passed to -P)
steps_custom="$("$script" --host 192.168.5.20 --port 5556 --adb-server-port 5040 --print-steps)"
[[ "$steps_custom" == *"-P 5040"* ]]
[[ "$steps_custom" == *"-s 192.168.5.20:5556"* ]]
[[ "$steps_custom" != *"-P 5556"* ]]

# 4. Missing --host exits with code 2
rc=0
"$script" >/dev/null 2>&1 || rc=$?
[[ "$rc" -eq 2 ]]

# 5. Unknown argument exits with code 2
rc=0
"$script" --host 192.168.5.20 --bogus >/dev/null 2>&1 || rc=$?
[[ "$rc" -eq 2 ]]

# 6. Invalid port exits with code 2
rc=0
"$script" --host 192.168.5.20 --port 70000 --print-steps >/dev/null 2>&1 || rc=$?
[[ "$rc" -eq 2 ]]

rc=0
"$script" --host 192.168.5.20 --adb-server-port 0 --print-steps >/dev/null 2>&1 || rc=$?
[[ "$rc" -eq 2 ]]

# 7. Invalid host exits with code 2
rc=0
"$script" --host "192.168.5.20;id" --print-steps >/dev/null 2>&1 || rc=$?
[[ "$rc" -eq 2 ]]

# 8. Missing tools exits with code 3 and reports MISSING:
empty_bin="$(mktemp -d)"
trap 'rm -rf "$empty_bin"' EXIT
rc=0
missing_out="$(PATH="$empty_bin" /bin/bash "$script" --host 192.168.5.20 2>&1)" || rc=$?
[[ "$rc" -eq 3 ]]
[[ "$missing_out" == *"MISSING:"* ]]

echo "PASS: phase0-preflight_test.sh"
