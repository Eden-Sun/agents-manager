#!/usr/bin/env bash
set -uo pipefail
cd "$(dirname "$0")/../../.."
ROOT="$(pwd)"
SCRIPT="$ROOT/scripts/ops/go-front/go-front.sh"
tmp="$(mktemp -d "${TMPDIR:-/tmp}/am-go-front.XXXXXX")"
fail=0
sysbin="$(dirname "$(command -v dirname)")"
have_proc=0
[ -d /proc ] && have_proc=1

fake="$tmp/fake"
home="$tmp/home"
state="$tmp/state"
front="$tmp/front"
mkdir -p "$fake" "$home" "$state" "$front"

cleanup() {
    if [ -f "$state/daemon.pid" ]; then
        kill "$(cat "$state/daemon.pid")" 2>/dev/null
    fi
    /bin/rm -rf "$tmp"
}
trap cleanup EXIT

note_fail() {
    printf 'FAIL: %s\n' "$*" >&2
    fail=1
}

command -v jq >/dev/null 2>&1 || { echo "SKIP: 需要 jq"; exit 0; }

cat >"$fake/timeout" <<'EOS'
#!/bin/sh
shift
exec "$@"
EOS

cat >"$fake/flock" <<'EOS'
#!/usr/bin/env python3
import fcntl, os, sys
args = [a for a in sys.argv[1:] if a != "-n"]
fd = int(args[0])
try:
    fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
except OSError:
    sys.exit(1)
EOS

cat >"$fake/sha256sum" <<'EOS'
#!/bin/sh
exec shasum -a 256 "$@"
EOS

cat >"$fake/tailscale" <<'EOS'
#!/bin/bash
printf 'tailscale %s\n' "$*" >>"$FAKE_STATE/calls.log"
if [ "${1:-}" = "serve" ] && [ "${2:-}" = "status" ]; then
    [ "${FAKE_TS_STATUS_FAIL:-0}" = 1 ] && exit 1
    cat "$FAKE_STATE/serve.json"
    exit 0
fi
if [ "${1:-}" = "serve" ]; then
    n=0
    [ -f "$FAKE_STATE/ts-count" ] && n=$(cat "$FAKE_STATE/ts-count")
    n=$((n + 1))
    printf '%s' "$n" >"$FAKE_STATE/ts-count"
    if [ "${FAKE_TS_MODE:-ok}" = sleep ] && [ "$n" = 1 ]; then
        sleep "${FAKE_TS_SLEEP:-3}"
    fi
    if [ "${FAKE_TS_MODE:-ok}" = fail ]; then
        exit 1
    fi
    if [ "${FAKE_TS_MODE:-ok}" = fail-after-first ] && [ "$n" -gt 1 ]; then
        exit 1
    fi
    if [ "${FAKE_TS_MODE:-ok}" = noop ]; then
        exit 0
    fi
    port=""
    url=""
    for a in "$@"; do
        case "$a" in
            --https=*) port="${a#--https=}" ;;
            http://*|https://*) url="$a" ;;
        esac
    done
    tmp="$FAKE_STATE/.serve.tmp.$$"
    jq --arg p ":$port" --arg u "$url" '
        (.Web | keys[] | select(endswith($p))) as $k
        | .Web[$k].Handlers["/"].Proxy = $u
    ' "$FAKE_STATE/serve.json" >"$tmp" || exit 1
    if [ "${FAKE_TS_MODE:-ok}" = others-change ]; then
        jq --arg u "$url" '.Web["other.example:9999"].Handlers["/"].Proxy = ($u + "-changed")' "$tmp" >"$tmp.2" && mv "$tmp.2" "$tmp"
    fi
    mv "$tmp" "$FAKE_STATE/serve.json"
    exit 0
fi
exit 1
EOS
chmod +x "$fake/timeout" "$fake/flock" "$fake/sha256sum" "$fake/tailscale"

cat >"$fake/systemctl" <<'EOS'
#!/bin/bash
printf 'systemctl %s\n' "$*" >>"$FAKE_STATE/calls.log"
[ "${1:-}" = "--user" ] && shift
cmd="${1:-}"
case "$cmd" in
    cat)
        [ "${FAKE_SC_CAT_FAIL:-0}" = 1 ] && exit 1
        exit 0
        ;;
    is-active)
        pid=$(cat "$FAKE_STATE/daemon.pid" 2>/dev/null || true)
        if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
            echo active
            exit 0
        fi
        exit 3
        ;;
    show)
        cat "$FAKE_STATE/daemon.pid"
        exit 0
        ;;
    restart)
        if [ "${FAKE_SC_SLEEP:-0}" != 0 ]; then
            sleep "$FAKE_SC_SLEEP"
        fi
        [ "${FAKE_SC_RESTART_FAIL:-0}" = 1 ] && exit 1
        routes=""
        if [ -f "$FAKE_FRONT/routes.env" ]; then
            routes=$(sed -n 's/^AM_GO_READ_ROUTES=//p' "$FAKE_FRONT/routes.env" | tail -n 1)
        fi
        n=0
        [ -f "$FAKE_STATE/sc-count" ] && n=$(cat "$FAKE_STATE/sc-count")
        n=$((n + 1))
        printf '%s' "$n" >"$FAKE_STATE/sc-count"
        if [ "${FAKE_SC_WRONG_FIRST:-0}" = 1 ] && [ "$n" = 1 ]; then
            routes="/wrong"
        fi
        if [ -f "$FAKE_STATE/daemon.pid" ]; then
            kill "$(cat "$FAKE_STATE/daemon.pid")" 2>/dev/null
        fi
        env AM_GO_READ_ROUTES="$routes" nohup sleep 600 >/dev/null 2>&1 &
        echo $! >"$FAKE_STATE/daemon.pid"
        exit 0
        ;;
esac
exit 1
EOS

cat >"$fake/curl" <<'EOS'
#!/bin/bash
printf 'curl %s\n' "$*" >>"$FAKE_STATE/calls.log"
url=""
for a in "$@"; do
    case "$a" in
        http://*|https://*) url="$a" ;;
    esac
done
respond() {
    printf 'HTTP/1.1 %s\n%s\n\n%s\n%s' "$1" "$2" "$3" "$4"
}
case "$url" in
    *127.0.0.1:7791/healthz*)
        [ "${FAKE_GO_DOWN:-0}" = 1 ] && exit 7
        respond 200 "x-am-served-by: go" '{"ok":true}' 200
        ;;
    *127.0.0.1:7791/api/healthz*)
        [ "${FAKE_GO_RUST_DOWN:-0}" = 1 ] && exit 7
        respond 200 "" '{"ok":true}' 200
        ;;
    *127.0.0.1:7788/api/healthz*)
        [ "${FAKE_RUST_DOWN:-0}" = 1 ] && exit 7
        respond 200 "" '{"ok":true}' 200
        ;;
    https://machine.example:8443/healthz*)
        [ "${FAKE_ENTRY_DOWN:-0}" = 1 ] && exit 7
        cur=$(jq -r '.Web["machine.example:8443"].Handlers["/"].Proxy // ""' "$FAKE_STATE/serve.json")
        if [ "$cur" = "http://127.0.0.1:7791" ]; then
            respond 200 "x-am-served-by: go" '{"ok":true}' 200
        else
            respond 200 "" '{"ok":true}' 200
        fi
        ;;
    https://machine.example:8443/api/healthz*)
        [ "${FAKE_ENTRY_DOWN:-0}" = 1 ] && exit 7
        respond 200 "" '{"ok":true}' 200
        ;;
    *)
        respond 404 "" '{}' 404
        ;;
esac
EOS
chmod +x "$fake/systemctl" "$fake/curl"

reset_state() {
    if [ -f "$state/daemon.pid" ]; then
        kill "$(cat "$state/daemon.pid")" 2>/dev/null
        rm -f "$state/daemon.pid"
    fi
    rm -rf "$front"
    mkdir -p "$front/backups" "$state"
    rm -f "$state/calls.log" "$state/ts-count" "$state/sc-count"
    cat >"$state/serve.json" <<'JSON'
{
  "TCP": {"8443": {"HTTPS": true}},
  "Web": {
    "machine.example:8443": {"Handlers": {"/": {"Proxy": "http://127.0.0.1:7788"}}},
    "other.example:9999": {"Handlers": {"/": {"Proxy": "http://127.0.0.1:9999"}}}
  },
  "AllowFunnel": {"machine.example:8443": false}
}
JSON
    unset FAKE_TS_MODE FAKE_TS_STATUS_FAIL FAKE_TS_SLEEP FAKE_SC_CAT_FAIL FAKE_SC_RESTART_FAIL FAKE_SC_SLEEP FAKE_SC_WRONG_FIRST FAKE_GO_DOWN FAKE_GO_RUST_DOWN FAKE_RUST_DOWN FAKE_ENTRY_DOWN
}

start_daemon() {
    env AM_GO_READ_ROUTES="$1" nohup sleep 600 >/dev/null 2>&1 &
    echo $! >"$state/daemon.pid"
}

make_report() {
    local pid routes="$1"
    pid=$(cat "$state/daemon.pid")
    local sha
    sha=$(sha256sum "/proc/$pid/exe" | awk '{print $1}')
    jq -n --arg sha "$sha" --arg routes "$routes" '{
        passed: true,
        served_by_checked: true,
        go_front: {sha256: $sha, finished_at: "2026-01-01T00:00:00Z"},
        routes: ($routes | split(",") | map(select(. != "")) | map({route: ., passed: true}))
    }' >"$front/compare.json"
}

OUT=""
RC=0
run_front() {
    OUT=$(env \
        HOME="$home" \
        GO_FRONT_DIR="$front" \
        GO_FRONT_DATA_DIR="$tmp/data" \
        FAKE_STATE="$state" \
        FAKE_FRONT="$front" \
        TAILSCALE_BIN="$fake/tailscale" \
        SYSTEMCTL_BIN="$fake/systemctl" \
        CURL_BIN="$fake/curl" \
        PATH="$fake:$sysbin:/usr/bin:/bin" \
        /bin/bash "$SCRIPT" "$@" 2>&1) && RC=0 || RC=$?
}

expect_rc() {
    if [ "$1" != "$2" ]; then
        note_fail "$3: rc=$RC want $1 (out: $OUT)"
    fi
}

expect_contains() {
    case "$OUT" in
        *"$1"*) ;;
        *) note_fail "$2: output missing [$1] (out: $OUT)" ;;
    esac
}

entry_proxy() {
    jq -r '.Web["machine.example:8443"].Handlers["/"].Proxy // ""' "$state/serve.json"
}

expect_entry() {
    local got
    got=$(entry_proxy)
    if [ "$got" != "$1" ]; then
        note_fail "$2: entry=$got want $1"
    fi
}

expect_other_unchanged() {
    local got
    got=$(jq -r '.Web["other.example:9999"].Handlers["/"].Proxy // ""' "$state/serve.json")
    if [ "$got" != "http://127.0.0.1:9999" ]; then
        note_fail "$1: other entry changed to $got"
    fi
}

reset_state
printf 'AM_GO_READ_ROUTES=/api/drafts\n' >"$front/routes.env"
run_front routes '/api/state'
expect_rc 0 0 "routes dry-run"
expect_contains "沒有執行" "routes dry-run"
if [ "$(cat "$front/routes.env")" != "AM_GO_READ_ROUTES=/api/drafts" ]; then
    note_fail "routes dry-run changed the routes file"
fi

reset_state
printf 'AM_GO_READ_ROUTES=/api/drafts\n' >"$front/routes.env"
start_daemon "/api/drafts"
export FAKE_SC_RESTART_FAIL=1
run_front routes '/api/state' --yes
expect_rc 1 1 "routes restart failure"
if [ "$(cat "$front/routes.env")" != "AM_GO_READ_ROUTES=/api/drafts" ]; then
    note_fail "routes restart failure did not restore the old routes file: $(cat "$front/routes.env")"
fi

if [ "$have_proc" = 1 ]; then
    reset_state
    printf 'AM_GO_READ_ROUTES=/api/drafts\n' >"$front/routes.env"
    start_daemon "/api/drafts"
    run_front routes '' --yes
    expect_rc 0 0 "routes to empty"
    if [ "$(cat "$front/routes.env")" != "AM_GO_READ_ROUTES=" ]; then
        note_fail "routes to empty wrote $(cat "$front/routes.env")"
    fi
    run_front routes '1A,/api/drafts' --yes
    expect_rc 0 0 "routes batch"
    if ! grep -q '^AM_GO_READ_ROUTES=/api/capabilities,' "$front/routes.env"; then
        note_fail "routes batch did not expand 1A first: $(cat "$front/routes.env")"
    fi
    if [ "$(tr ',' '\n' <"$front/routes.env" | grep -c '^/api/drafts$')" != 1 ]; then
        note_fail "routes batch kept a duplicate /api/drafts"
    fi

    reset_state
    printf 'AM_GO_READ_ROUTES=/api/drafts\n' >"$front/routes.env"
    start_daemon "/api/drafts"
    export FAKE_SC_WRONG_FIRST=1
    run_front routes '/api/state' --yes
    expect_rc 1 1 "routes wait failure"
    if [ "$(cat "$front/routes.env")" != "AM_GO_READ_ROUTES=/api/drafts" ]; then
        note_fail "routes wait failure did not restore the old routes file: $(cat "$front/routes.env")"
    fi
fi

for sig in INT TERM; do
    reset_state
    printf 'AM_GO_READ_ROUTES=/api/drafts\n' >"$front/routes.env"
    start_daemon "/api/drafts"
    export FAKE_SC_SLEEP=3
    SIG="$sig" SIG_LOG="$tmp/sig-$sig.log" SIG_RC="$tmp/sig-$sig.rc" \
    HOME="$home" GO_FRONT_DIR="$front" GO_FRONT_DATA_DIR="$tmp/data" \
    FAKE_STATE="$state" FAKE_FRONT="$front" \
    TAILSCALE_BIN="$fake/tailscale" SYSTEMCTL_BIN="$fake/systemctl" CURL_BIN="$fake/curl" \
    PATH="$fake:$sysbin:/usr/bin:/bin" \
    SCRIPT_PATH="$SCRIPT" python3 - <<'PYEOF'
import os, signal, subprocess, sys, time
signal.signal(signal.SIGINT, signal.SIG_DFL)
with open(os.environ["SIG_LOG"], "wb") as log:
    p = subprocess.Popen(["/bin/bash", os.environ["SCRIPT_PATH"], "routes", "/api/state", "--yes"], stdout=log, stderr=subprocess.STDOUT)
    time.sleep(1)
    p.send_signal(signal.SIGINT if os.environ["SIG"] == "INT" else signal.SIGTERM)
    rc = p.wait()
with open(os.environ["SIG_RC"], "w") as f:
    f.write(str(rc))
PYEOF
    want_rc=130
    [ "$sig" = TERM ] && want_rc=143
    got_rc=$(cat "$tmp/sig-$sig.rc")
    if [ "$got_rc" != "$want_rc" ]; then
        note_fail "routes interrupted by $sig: rc=$got_rc want $want_rc (log: $(cat "$tmp/sig-$sig.log"))"
    fi
    if [ "$(cat "$front/routes.env")" != "AM_GO_READ_ROUTES=/api/drafts" ]; then
        note_fail "routes interrupted by $sig did not restore the old routes file: $(cat "$front/routes.env") (log: $(cat "$tmp/sig-$sig.log"))"
    fi
done

reset_state
start_daemon "/api/drafts"
export FAKE_GO_DOWN=1
run_front to-go --https 8443 --yes
expect_rc 1 1 "to-go with Go down"
expect_entry "http://127.0.0.1:7788" "to-go with Go down must not switch"

reset_state
start_daemon "/api/drafts"
export FAKE_GO_RUST_DOWN=1
run_front to-go --https 8443 --yes
expect_rc 1 1 "to-go with Rust unreachable through Go"
expect_entry "http://127.0.0.1:7788" "to-go with Rust unreachable through Go must not switch"

reset_state
start_daemon "/api/drafts"
run_front to-go --https 8443 --yes
expect_rc 1 1 "to-go without a compare report"
expect_entry "http://127.0.0.1:7788" "to-go without a compare report must not switch"

reset_state
start_daemon "/api/drafts"
make_report "/api/drafts"
jq '.AllowFunnel["machine.example:8443"] = true' "$state/serve.json" >"$state/serve.json.tmp"
mv "$state/serve.json.tmp" "$state/serve.json"
run_front to-go --https 8443 --yes
expect_rc 1 1 "to-go with funnel on"
expect_entry "http://127.0.0.1:7788" "to-go with funnel on must not switch"

reset_state
export FAKE_GO_DOWN=1 FAKE_RUST_DOWN=1
run_front to-rust --https 8443 --yes
expect_rc 0 0 "to-rust with Go and Rust down"
expect_entry "http://127.0.0.1:7788" "to-rust with Go down"
run_front to-rust --https 8443 --yes
expect_rc 0 0 "to-rust repeated"

reset_state
export FAKE_TS_STATUS_FAIL=1
run_front to-rust --https 8443 --yes
expect_rc 0 0 "to-rust when serve status is unreadable"
expect_entry "http://127.0.0.1:7788" "to-rust when serve status is unreadable"

if [ "$have_proc" = 1 ]; then
    reset_state
    start_daemon "/api/drafts"
    make_report "/api/drafts"
    run_front to-go --https 8443
    expect_rc 0 0 "to-go dry-run"
    expect_entry "http://127.0.0.1:7788" "to-go dry-run must not switch"

    reset_state
    start_daemon "/api/drafts"
    make_report "/api/drafts"
    : >"$state/calls.log"
    run_front to-go --https 8443 --yes
    expect_rc 0 0 "to-go happy path"
    expect_entry "http://127.0.0.1:7791" "to-go happy path"
    expect_other_unchanged "to-go happy path"
    if ! grep -q '^tailscale serve --bg --yes --https=8443 http://127.0.0.1:7791$' "$state/calls.log"; then
        note_fail "to-go happy path did not run the expected tailscale serve command: $(cat "$state/calls.log")"
    fi
    run_front to-go --https 8443 --yes
    expect_rc 0 0 "to-go repeated"
    expect_entry "http://127.0.0.1:7791" "to-go repeated"

    reset_state
    start_daemon "/api/drafts"
    make_report "/api/drafts"
    export FAKE_ENTRY_DOWN=1
    run_front to-go --https 8443 --yes
    expect_rc 1 1 "to-go entry verification failure"
    expect_entry "http://127.0.0.1:7788" "to-go entry verification failure must roll back"
    expect_other_unchanged "to-go entry verification failure"

    reset_state
    start_daemon "/api/drafts"
    make_report "/api/drafts"
    export FAKE_TS_MODE=fail
    run_front to-go --https 8443 --yes
    expect_rc 1 1 "to-go serve failure"
    expect_entry "http://127.0.0.1:7788" "to-go serve failure"
    expect_contains "改回 Rust" "to-go serve failure attempts the rollback"

    reset_state
    start_daemon "/api/drafts"
    make_report "/api/drafts"
    export FAKE_TS_MODE=fail-after-first FAKE_ENTRY_DOWN=1
    run_front to-go --https 8443 --yes
    expect_rc 1 1 "rollback failure"
    expect_entry "http://127.0.0.1:7791" "rollback failure leaves the entry on Go"
    expect_contains "改回失敗" "rollback failure"
    expect_contains "tailscale serve --bg --yes --https=8443 http://127.0.0.1:7788" "rollback failure prints the manual command"
    expect_contains "8443" "rollback failure prints where the entry points"

    reset_state
    start_daemon "/api/drafts"
    make_report "/api/drafts"
    export FAKE_TS_MODE=noop
    run_front to-go --https 8443 --yes
    expect_rc 1 1 "to-go switch did not take effect"
    expect_entry "http://127.0.0.1:7788" "to-go switch did not take effect"

    reset_state
    start_daemon "/api/drafts"
    make_report "/api/drafts"
    export FAKE_TS_MODE=sleep FAKE_TS_SLEEP=3
    (
        export HOME="$home" GO_FRONT_DIR="$front" GO_FRONT_DATA_DIR="$tmp/data"
        export FAKE_STATE="$state" FAKE_FRONT="$front"
        export FAKE_TS_MODE FAKE_TS_SLEEP
        export TAILSCALE_BIN="$fake/tailscale" SYSTEMCTL_BIN="$fake/systemctl" CURL_BIN="$fake/curl"
        export PATH="$fake:$sysbin:/usr/bin:/bin"
        /bin/bash "$SCRIPT" to-go --https 8443 --yes >"$tmp/conc1.log" 2>&1 &
        pid=$!
        for i in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20; do
            grep -q 'serve --bg' "$state/calls.log" 2>/dev/null && break
            sleep 0.25
        done
        /bin/bash "$SCRIPT" to-go --https 8443 --yes >"$tmp/conc2.out" 2>&1
        printf '%s' "$?" >"$tmp/conc2.rc"
        wait "$pid"
        printf '%s' "$?" >"$tmp/conc1.rc"
    )
    if [ "$(cat "$tmp/conc1.rc")" != 0 ]; then
        note_fail "concurrent to-go: the lock holder failed rc=$(cat "$tmp/conc1.rc") (log: $(cat "$tmp/conc1.log"))"
    fi
    if [ "$(cat "$tmp/conc2.rc")" = 0 ]; then
        note_fail "concurrent to-go: the second run also succeeded (out: $(cat "$tmp/conc2.out"))"
    fi
    expect_entry "http://127.0.0.1:7791" "concurrent to-go final state"
    if [ "$(grep -c 'serve --bg' "$state/calls.log")" != 1 ]; then
        note_fail "concurrent to-go ran tailscale serve $(grep -c 'serve --bg' "$state/calls.log") times, want 1"
    fi
fi

if [ "$fail" != 0 ]; then
    echo "go-front_test: FAILED"
    exit 1
fi
echo "go-front_test: OK"
