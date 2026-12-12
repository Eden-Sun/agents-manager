#!/usr/bin/env bash
set -u

port=""
data_dir=""
log=""
host="local"
project=""
bot="${AM_BOT_ID:-}"
max_errors=0

while [ $# -gt 0 ]; do
  case "$1" in
    --port) port="${2:-}"; shift 2 ;;
    --data-dir) data_dir="${2:-}"; shift 2 ;;
    --log) log="${2:-}"; shift 2 ;;
    --host) host="${2:-}"; shift 2 ;;
    --project) project="${2:-}"; shift 2 ;;
    --bot) bot="${2:-}"; shift 2 ;;
    --max-errors) max_errors="${2:-}"; shift 2 ;;
    *) echo "error: unknown argument: $1" >&2; exit 2 ;;
  esac
done

[ -n "$port" ] || { echo "error: --port is required" >&2; exit 2; }
case "$port" in ''|*[!0-9]*) echo "error: --port must be a number" >&2; exit 2 ;; esac
[ -n "$data_dir" ] || { echo "error: --data-dir is required" >&2; exit 2; }
[ -d "$data_dir" ] || { echo "error: --data-dir is not a directory" >&2; exit 2; }
[ -n "$log" ] || { echo "error: --log is required" >&2; exit 2; }
[ -r "$log" ] || { echo "error: --log is not readable" >&2; exit 2; }
case "$max_errors" in ''|*[!0-9]*) echo "error: --max-errors must be a number" >&2; exit 2 ;; esac

base="http://127.0.0.1:$port"
db="$data_dir/agents-manager.sqlite3"
auth=()
creds=0
if [ -n "${AM_BOT_ID:-}" ] && [ -n "${AM_BOT_TOKEN:-}" ]; then
  creds=1
  auth=(-H "X-AM-Bot-Id: $AM_BOT_ID" -H "X-AM-Bot-Token: $AM_BOT_TOKEN")
fi

fails=0
started=$(date +%s%N)
hdr=$(mktemp)
body=$(mktemp)
trap 'rm -f "$hdr" "$body"' EXIT

report() {
  printf '%-4s %-30s %s\n' "$1" "$2" "$3"
  if [ "$1" = FAIL ]; then fails=$((fails + 1)); fi
}

fetch() {
  local path="$1" line code secs ms
  line=$(curl -sS --max-time 10 -o "$body" -D "$hdr" \
    -w '%{http_code} %{time_total}' \
    ${auth[@]+"${auth[@]}"} "$base$path" 2>/dev/null) || line="000 0"
  code=${line% *}
  secs=${line#* }
  ms=$(awk -v s="$secs" 'BEGIN { printf "%d", s * 1000 }')
  printf '%s %s' "$code" "$ms"
}

check_get() {
  local name="$1" path="$2" want="$3" res code ms
  res=$(fetch "$path")
  code=${res% *}
  ms=${res#* }
  if [ "$code" = "$want" ]; then
    report OK "$name" "$code ${ms}ms"
  else
    report FAIL "$name" "got $code want $want ${ms}ms $(head -c 160 "$body" | tr '\n' ' ')"
  fi
}

check_models() {
  local kind="$1" res code ms
  res=$(fetch "/api/models?kind=$kind&host=$host")
  code=${res% *}
  ms=${res#* }
  if [ "$code" = 200 ]; then
    report OK "models $kind host=$host" "200 ${ms}ms"
  elif [ "$code" = 503 ] && grep -q model_cache_miss "$body"; then
    report SKIP "models $kind host=$host" "cache cold (503 model_cache_miss; daemon 排程背景更新) ${ms}ms"
  else
    report FAIL "models $kind host=$host" "got $code want 200 ${ms}ms $(head -c 160 "$body" | tr '\n' ' ')"
  fi
}

skip() {
  report SKIP "$1" "$2"
}

check_get "health /api/healthz" "/api/healthz" 200

res=$(fetch "/api/capabilities")
code=${res% *}
ms=${res#* }
served=$(grep -i '^x-am-served-by:' "$hdr" | tr -d '\r' | awk '{print tolower($2)}')
want_cap=401
if [ "$creds" = 1 ]; then want_cap=200; fi
if [ "$code" = "$want_cap" ] && [ "$served" = go ]; then
  report OK "capabilities served-by go" "$code served-by=$served ${ms}ms"
else
  report FAIL "capabilities served-by go" "code=$code want=$want_cap served-by=${served:-none} ${ms}ms"
fi

if [ "$creds" = 1 ]; then
  check_get "state /api/state" "/api/state" 200
  check_get "quota /api/quota" "/api/quota" 200
  check_models claude
  check_models codex
  check_get "requests --open" "/api/relay-requests?open=1" 200
  if [ -n "$project" ]; then
    check_get "peers project" "/api/projects/$project/peers" 200
    check_get "ledger project" "/api/projects/$project/ledger" 200
    check_get "schedules project" "/api/projects/$project/schedules" 200
  else
    skip "peers / ledger / schedules" "no --project"
  fi
  if [ -n "$bot" ]; then
    check_get "messages tail bot" "/api/bots/$bot/messages?limit=20" 200
  else
    skip "messages tail" "no bot (AM_BOT_ID or --bot)"
  fi
else
  skip "state/quota/models/requests" "no bot credentials in env"
  skip "peers / ledger / schedules" "no bot credentials in env"
  skip "messages tail" "no bot credentials in env"
fi

lines=$(tail -n 5000 "$log")
bad=$(printf '%s\n' "$lines" | grep -c -i -E 'panic|not wired' || true)
errs=$(printf '%s\n' "$lines" | grep -c -E 'ERROR' || true)
if [ "$bad" -gt 0 ]; then
  report FAIL "log panic/not-wired" "$bad line(s) in last 5000"
else
  report OK "log panic/not-wired" "0 line(s)"
fi
if [ "$errs" -gt "$max_errors" ]; then
  report FAIL "log ERROR" "$errs > max $max_errors in last 5000"
else
  report OK "log ERROR" "$errs (max $max_errors)"
fi

sqlite="${AM_SQLITE3:-sqlite3}"
if ! command -v "$sqlite" >/dev/null 2>&1; then
  report FAIL "sqlite3 binary" "$sqlite not found"
elif [ ! -r "$db" ]; then
  report FAIL "db readable" "$db missing"
else
  running=$("$sqlite" -readonly "$db" "SELECT COUNT(*) FROM runs WHERE state = 'running';" 2>&1)
  queued=$("$sqlite" -readonly "$db" "SELECT COUNT(*) FROM turns WHERE status = 'queued';" 2>&1)
  case "$running" in ''|*[!0-9]*) report FAIL "db running runs" "$running" ;; *) report OK "db running runs" "$running" ;; esac
  case "$queued" in ''|*[!0-9]*) report FAIL "db queued messages" "$queued" ;; *) report OK "db queued messages" "$queued" ;; esac
fi

elapsed=$(( ($(date +%s%N) - started) / 1000000 ))
echo "total ${elapsed}ms, FAIL=$fails"
if [ "$fails" -gt 0 ]; then exit 1; fi
exit 0
