#!/usr/bin/env bash
set -eu

bin="${PS_CHECK_BIN:?PS_CHECK_BIN must point at an isolated Go --live build}"
here=$(cd "$(dirname "$0")" && pwd)
check="$here/post-swap-check.sh"
root=$(mktemp -d)
pid=""
cleanup() {
  if [ -n "$pid" ]; then kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; fi
  rm -rf "$root"
}
trap cleanup EXIT

data="$root/data"
home="$root/home"
proj="$root/proj"
mkdir -p "$data" "$home" "$proj"
port=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')
printf '[server]\nlisten = "127.0.0.1:%s"\nherdr_session = "post-swap-check"\n\n[[projects]]\nid = "p-chk"\npath = "%s"\nlabel = "p-chk"\n' "$port" "$proj" > "$data/config.toml"

log="$root/daemon.log"
HOME="$home" AM_DATA_DIR="$data" "$bin" --live --data-dir "$data" >"$log" 2>&1 &
pid=$!

for _ in $(seq 1 120); do
  if [ -s "$data/ui-token" ] && curl -sS -o /dev/null --max-time 2 "http://127.0.0.1:$port/api/healthz"; then break; fi
  sleep 0.5
done
[ -s "$data/ui-token" ] || { echo "test: daemon never wrote ui-token" >&2; cat "$log" >&2; exit 1; }

ui=$(cat "$data/ui-token")
created=$(curl -sS --max-time 10 -X POST -H @- <<<"X-AM-Token: $ui" -H 'Content-Type: application/json' \
  -d '{"name":"chk-bot","kind":"claude"}' "http://127.0.0.1:$port/api/projects/p-chk/bots")
bot=$(printf '%s' "$created" | jq -r '.bot_id // empty')
[ -n "$bot" ] || { echo "test: create bot failed: $created" >&2; exit 1; }
token=$("${AM_SQLITE3:-sqlite3}" -readonly "$data/agents-manager.sqlite3" "SELECT hook_token FROM bots WHERE id = '$bot';")
[ -n "$token" ] || { echo "test: no hook token for bot" >&2; exit 1; }

export AM_BOT_ID="$bot"
export AM_BOT_TOKEN="$token"
base=(--port "$port" --data-dir "$data" --log "$log" --project p-chk --max-errors 1)

out="$root/good.out"
rc=0
"$check" "${base[@]}" >"$out" 2>&1 || rc=$?
cat "$out"
grep -q '^OK   health /api/healthz' "$out" || { echo "test: health not OK" >&2; exit 1; }
grep -q '^OK   capabilities served-by go' "$out" || { echo "test: served-by not go" >&2; exit 1; }
grep -q '^OK   messages tail bot' "$out" || { echo "test: messages not OK" >&2; exit 1; }
[ "$rc" -eq 0 ] || { grep -E 'ERROR' "$log" | head -5 >&2; echo "test: good run expected rc 0, got $rc" >&2; exit 1; }

rc=0
AM_BOT_TOKEN="wrong-token" "$check" "${base[@]}" >"$root/badtoken.out" 2>&1 || rc=$?
cat "$root/badtoken.out"
[ "$rc" -eq 1 ] || { echo "test: bad token expected rc 1, got $rc" >&2; exit 1; }
grep -q '^FAIL messages tail bot' "$root/badtoken.out" || { echo "test: bad token did not FAIL messages" >&2; exit 1; }

cp "$log" "$root/panic.log"
echo "panic: injected for self-test" >> "$root/panic.log"
rc=0
"$check" "${base[@]}" --log "$root/panic.log" >"$root/panic.out" 2>&1 || rc=$?
cat "$root/panic.out"
[ "$rc" -eq 1 ] || { echo "test: panic log expected rc 1, got $rc" >&2; exit 1; }
grep -q '^FAIL log panic/not-wired' "$root/panic.out" || { echo "test: panic not reported" >&2; exit 1; }

rc=0
"$check" --data-dir "$data" --log "$log" >"$root/noport.out" 2>&1 || rc=$?
[ "$rc" -eq 2 ] || { echo "test: missing --port expected rc 2, got $rc" >&2; exit 1; }

rc=0
env -u AM_BOT_ID -u AM_BOT_TOKEN "$check" "${base[@]}" >"$root/nocreds.out" 2>&1 || rc=$?
cat "$root/nocreds.out"
grep -q '^SKIP state/quota/models/requests' "$root/nocreds.out" || { echo "test: no-creds run did not SKIP" >&2; exit 1; }
grep -q '^OK   capabilities served-by go' "$root/nocreds.out" || { echo "test: no-creds served-by not go" >&2; exit 1; }
[ "$rc" -eq 0 ] || { echo "test: no-creds run expected rc 0, got $rc" >&2; exit 1; }

echo "post-swap-check self-test: PASS"
