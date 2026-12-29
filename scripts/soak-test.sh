#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat <<'EOF'
Usage: scripts/soak-test.sh --duration <24h|30m|60s> (--unix-socket <sock-path> | --url <status-url>) [--interval <seconds>] [--pid <airtv-pid>] [--help]

AIR_TV long-running soak test harness.
Polls /api/v1/status periodically, logs state transitions and failures without log spam,
optionally samples process RSS/CPU, and evaluates design §8.3 acceptance thresholds:
  - Max continuous non-streaming outage <= 60s
  - Cumulative unavailability <= 1%

Options:
  --duration <Nh|Nm|Ns>      Total test duration (required; e.g. 24h, 30m, 60s)
  --unix-socket <sock-path>  Production fnOS Unix socket path (polls http://localhost/api/v1/status)
  --url <status-url>         Local dev status URL (mutually exclusive with --unix-socket; no credentials)
  --interval <seconds>       Polling interval in seconds (default: 30)
  --pid <airtv-pid>          Optional airtv PID to sample RSS (KB) and CPU (%) via ps
  --help, -h                 Show this help message and exit 0

Exit codes:
  0  PASS (thresholds met) or --help
  1  FAIL (max outage > 60s, cumulative unavailability > 1%, or missing curl)
  2  Invalid or missing arguments
EOF
}

die_usage() {
  echo "ERROR: $*" >&2
  usage >&2
  exit 2
}

is_positive_int() {
  local val="$1"
  [[ "$val" =~ ^[0-9]+$ ]] || return 1
  (( 10#$val > 0 ))
}

parse_duration_seconds() {
  local raw="$1"
  if [[ "$raw" =~ ^([0-9]+)([hms])$ ]]; then
    local num="${BASH_REMATCH[1]}"
    local unit="${BASH_REMATCH[2]}"
    if (( 10#$num <= 0 )); then
      return 1
    fi
    case "$unit" in
      h) echo $(( 10#$num * 3600 )) ;;
      m) echo $(( 10#$num * 60 )) ;;
      s) echo $(( 10#$num )) ;;
    esac
    return 0
  fi
  return 1
}

utc_now() {
  date -u +"%Y-%m-%dT%H:%M:%SZ"
}

sanitize_line() {
  local raw="$1"
  raw="${raw//$'\r'/ }"
  raw="${raw//$'\n'/ }"
  printf '%s' "${raw:0:240}"
}

extract_json_string() {
  local json="$1"
  local key="$2"
  local pattern="\"${key}\"[[:space:]]*:[[:space:]]*\"([^\"]*)\""
  if [[ "$json" =~ $pattern ]]; then
    printf '%s' "${BASH_REMATCH[1]}"
    return 0
  fi
  return 1
}

sample_proc_metrics() {
  local pid="$1"
  local line rss pcpu
  if line="$(ps -o rss=,pcpu= -p "$pid" 2>/dev/null | head -n 1)"; then
    read -r rss pcpu <<< "$line" || true
    if [[ "${rss:-}" =~ ^[0-9]+$ && "${pcpu:-}" =~ ^[0-9]+(\.[0-9]+)?$ ]]; then
      printf '%s %s\n' "$rss" "$pcpu"
      return 0
    fi
  fi
  return 1
}

duration_raw=""
unix_socket=""
status_url=""
interval=30
target_pid=""

while (( $# > 0 )); do
  case "$1" in
    --help|-h)
      usage
      exit 0
      ;;
    --duration)
      (( $# >= 2 )) || die_usage "--duration requires a value"
      duration_raw="$2"
      shift 2
      ;;
    --duration=*)
      duration_raw="${1#*=}"
      shift
      ;;
    --unix-socket)
      (( $# >= 2 )) || die_usage "--unix-socket requires a path"
      unix_socket="$2"
      shift 2
      ;;
    --unix-socket=*)
      unix_socket="${1#*=}"
      shift
      ;;
    --url)
      (( $# >= 2 )) || die_usage "--url requires a URL"
      status_url="$2"
      shift 2
      ;;
    --url=*)
      status_url="${1#*=}"
      shift
      ;;
    --interval)
      (( $# >= 2 )) || die_usage "--interval requires a value in seconds"
      interval="$2"
      shift 2
      ;;
    --interval=*)
      interval="${1#*=}"
      shift
      ;;
    --pid)
      (( $# >= 2 )) || die_usage "--pid requires a numeric PID"
      target_pid="$2"
      shift 2
      ;;
    --pid=*)
      target_pid="${1#*=}"
      shift
      ;;
    *)
      die_usage "unknown argument: $1"
      ;;
  esac
done

[[ -n "$duration_raw" ]] || die_usage "--duration is required"
duration_sec="$(parse_duration_seconds "$duration_raw")" || die_usage "invalid --duration '$duration_raw' (expected Nh, Nm, or Ns)"

if [[ -n "$unix_socket" && -n "$status_url" ]]; then
  die_usage "--unix-socket and --url are mutually exclusive"
fi
if [[ -z "$unix_socket" && -z "$status_url" ]]; then
  die_usage "one of --unix-socket or --url is required"
fi
if [[ -n "$status_url" ]]; then
  if [[ "$status_url" != http://* && "$status_url" != https://* ]]; then
    die_usage "--url must start with http:// or https://"
  fi
  if [[ "$status_url" == *"@"* ]]; then
    die_usage "--url must not contain embedded credentials"
  fi
fi

is_positive_int "$interval" || die_usage "invalid --interval '$interval' (must be positive integer seconds)"
if [[ -n "$target_pid" ]]; then
  is_positive_int "$target_pid" || die_usage "invalid --pid '$target_pid' (must be positive integer)"
fi

if ! command -v curl >/dev/null 2>&1; then
  echo "ERROR: curl is required but not found in PATH" >&2
  exit 1
fi

total_samples=0
streaming_samples=0
non_streaming_samples=0
outage_count=0
in_outage=0
outage_start_ts=0
max_outage_sec=0

proc_samples=0
rss_sum=0
rss_max=0
cpu_sum="0"
cpu_max="0"

prev_phase=""
prev_error=""
interrupted=0

handle_interrupt() {
  interrupted=1
}
trap handle_interrupt INT TERM

start_ts="$(date +%s)"
end_ts=$(( start_ts + duration_sec ))

if [[ -n "$unix_socket" ]]; then
  target_desc="unix://${unix_socket} (http://localhost/api/v1/status)"
else
  target_desc="${status_url}"
fi

echo "[$(utc_now)] START soak-test target=${target_desc} duration=${duration_raw} (${duration_sec}s) interval=${interval}s${target_pid:+ pid=${target_pid}}"

while (( interrupted == 0 )); do
  now_ts="$(date +%s)"
  phase=""
  err_msg=""
  body=""

  if [[ -n "$unix_socket" ]]; then
    if body="$(curl -fsS --max-time 5 --unix-socket "$unix_socket" "http://localhost/api/v1/status" 2>&1)"; then
      if phase="$(extract_json_string "$body" "phase")"; then
        err_msg="$(extract_json_string "$body" "lastError" || true)"
      else
        phase="invalid_response"
        err_msg="missing capture.phase in status JSON"
      fi
    else
      phase="http_error"
      err_msg="$(sanitize_line "$body")"
    fi
  else
    if body="$(curl -fsS --max-time 5 "$status_url" 2>&1)"; then
      if phase="$(extract_json_string "$body" "phase")"; then
        err_msg="$(extract_json_string "$body" "lastError" || true)"
      else
        phase="invalid_response"
        err_msg="missing capture.phase in status JSON"
      fi
    else
      phase="http_error"
      err_msg="$(sanitize_line "$body")"
    fi
  fi

  total_samples=$(( total_samples + 1 ))

  metric_note=""
  if [[ -n "$target_pid" ]]; then
    if metrics="$(sample_proc_metrics "$target_pid")"; then
      read -r rss_kb pcpu <<< "$metrics"
      proc_samples=$(( proc_samples + 1 ))
      rss_sum=$(( rss_sum + rss_kb ))
      if (( rss_kb > rss_max )); then
        rss_max=$rss_kb
      fi
      cpu_sum="$(awk -v a="$cpu_sum" -v b="$pcpu" 'BEGIN { printf "%.2f", a + b }')"
      cpu_max="$(awk -v m="$cpu_max" -v v="$pcpu" 'BEGIN { if (v > m) printf "%.2f", v; else printf "%.2f", m }')"
      metric_note=" rss_kb=${rss_kb} cpu_pct=${pcpu}"
    else
      metric_note=" pid_metrics=unavailable"
    fi
  fi

  if [[ "$phase" == "streaming" ]]; then
    streaming_samples=$(( streaming_samples + 1 ))
    if (( in_outage == 1 )); then
      cur_outage=$(( now_ts - outage_start_ts ))
      if (( cur_outage > max_outage_sec )); then
        max_outage_sec=$cur_outage
      fi
      in_outage=0
    fi
  else
    non_streaming_samples=$(( non_streaming_samples + 1 ))
    if (( in_outage == 0 )); then
      in_outage=1
      outage_count=$(( outage_count + 1 ))
      outage_start_ts=$now_ts
    else
      cur_outage=$(( now_ts - outage_start_ts ))
      if (( cur_outage > max_outage_sec )); then
        max_outage_sec=$cur_outage
      fi
    fi
  fi

  # Log only on initial sample, state transitions, or new failure details.
  if (( total_samples == 1 )) || [[ "$phase" != "$prev_phase" ]] || { [[ "$phase" != "streaming" ]] && [[ "$err_msg" != "$prev_error" ]]; }; then
    err_note=""
    if [[ -n "$err_msg" ]]; then
      err_note=" error=\"$(sanitize_line "$err_msg")\""
    fi
    echo "[$(utc_now)] sample=${total_samples} phase=${phase}${metric_note}${err_note}"
  fi

  prev_phase="$phase"
  prev_error="$err_msg"

  now_after="$(date +%s)"
  remaining=$(( end_ts - now_after ))
  if (( remaining <= 0 )); then
    break
  fi
  sleep_sec="$interval"
  if (( remaining < sleep_sec )); then
    sleep_sec="$remaining"
  fi
  sleep "$sleep_sec" || true
done

finish_ts="$(date +%s)"
elapsed_sec=$(( finish_ts - start_ts ))
if (( in_outage == 1 )); then
  cur_outage=$(( finish_ts - outage_start_ts ))
  if (( cur_outage < 1 )); then
    cur_outage=1
  fi
  if (( cur_outage > max_outage_sec )); then
    max_outage_sec=$cur_outage
  fi
fi

streaming_pct="$(awk -v s="$streaming_samples" -v t="$total_samples" 'BEGIN { if (t == 0) printf "0.00"; else printf "%.2f", (s * 100.0) / t }')"
unavail_pct="$(awk -v n="$non_streaming_samples" -v t="$total_samples" 'BEGIN { if (t == 0) printf "100.00"; else printf "%.2f", (n * 100.0) / t }')"

result="PASS"
fail_reasons=()
if (( total_samples == 0 )); then
  result="FAIL"
  fail_reasons+=("no samples collected")
fi
if (( max_outage_sec > 60 )); then
  result="FAIL"
  fail_reasons+=("max single outage ${max_outage_sec}s > 60s")
fi
if (( total_samples > 0 && non_streaming_samples * 100 > total_samples )); then
  result="FAIL"
  fail_reasons+=("cumulative unavailability ${unavail_pct}% > 1%")
fi
if (( interrupted == 1 )); then
  result="FAIL"
  fail_reasons+=("interrupted before completion")
fi

echo "=== AIR_TV Soak Test Summary ==="
echo "Finished at:                   $(utc_now)"
echo "Elapsed seconds:               ${elapsed_sec}s (target: ${duration_sec}s)"
echo "Total samples:                 ${total_samples}"
echo "Streaming samples:             ${streaming_samples} (${streaming_pct}%)"
echo "Cumulative non-streaming:      ${non_streaming_samples} (${unavail_pct}%)"
echo "Outage count:                  ${outage_count}"
echo "Max continuous non-streaming:  ${max_outage_sec}s"
if [[ -n "$target_pid" ]]; then
  if (( proc_samples > 0 )); then
    rss_avg=$(( rss_sum / proc_samples ))
    cpu_avg="$(awk -v s="$cpu_sum" -v c="$proc_samples" 'BEGIN { printf "%.2f", s / c }')"
    echo "Process PID ${target_pid} RSS (KB):   avg=${rss_avg} max=${rss_max} (samples=${proc_samples})"
    echo "Process PID ${target_pid} CPU (%):    avg=${cpu_avg} max=${cpu_max}"
  else
    echo "Process PID ${target_pid} metrics:    unavailable"
  fi
fi
echo "Thresholds (design §8.3):      max_single_outage<=60s, cumulative_unavailability<=1%"
if [[ "$result" == "PASS" ]]; then
  echo "Result:                        PASS"
  exit 0
else
  echo "Result:                        FAIL (${fail_reasons[*]})"
  exit 1
fi
