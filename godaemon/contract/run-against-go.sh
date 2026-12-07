#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
goport=${AM_GO_CONTRACT_PORT:-7792}
work=$(mktemp -d)
go= ; server= ; dataDir=
cleanup() {
    [ -z "$go" ] || { kill "$go" 2>/dev/null || true; wait "$go" 2>/dev/null || true; }
    [ -z "$dataDir" ] || rm -f "$dataDir/ui-token" "$dataDir/agents-manager.sqlite3"
    rm -f "${work:?}/target.json"
    [ -z "$server" ] || wait "$server" || true
    rm -rf "${work:?}"
}
trap cleanup EXIT

if ss -ltn | grep -q "127.0.0.1:$goport "; then
    echo "port $goport is already in use; set AM_GO_CONTRACT_PORT" >&2
    exit 1
fi

export AM_CONTRACT_TARGET="$work/target.json"
bin=$(cd "$root" && AGM_RUST_ENGINE=cargo cargo build -p agents-managerd --lib --tests --message-format=json |
    jq -r 'select(.reason == "compiler-artifact" and .profile.test and .target.name == "agents_managerd") | .executable // empty')
[ -x "$bin" ] || { echo "no agents-managerd test binary" >&2; exit 1; }
(cd "$root/daemon" && CARGO_MANIFEST_DIR="$root/daemon" exec "$bin" serve_a_contract_target --ignored) >"$work/rust.log" 2>&1 &
server=$!
for _ in $(seq 1 1800); do
    [ -f "$AM_CONTRACT_TARGET" ] && break
    kill -0 "$server" 2>/dev/null || break
    sleep 1
done
if [ ! -f "$AM_CONTRACT_TARGET" ]; then
    echo "the Rust test daemon did not start" >&2
    tail -n 40 "$work/rust.log" >&2
    exit 1
fi

rustURL=$(jq -r .base_url "$AM_CONTRACT_TARGET")
botA=$(jq -r .bot_a "$AM_CONTRACT_TARGET")
uiToken=$(jq -r .ui_token "$AM_CONTRACT_TARGET")
for db in $(ls -t "${TMPDIR:-/tmp}"/am-test-*/data/db.sqlite3 2>/dev/null); do
    if [ "$(sqlite3 -readonly "$db" "SELECT count(*) FROM bots WHERE id = '$botA'")" = 1 ]; then
        dataDir=$(dirname "$db")
        break
    fi
done
[ -n "$dataDir" ] || { echo "cannot find the Rust test data dir for $botA" >&2; exit 1; }
printf '%s' "$uiToken" > "$dataDir/ui-token"
ln -s db.sqlite3 "$dataDir/agents-manager.sqlite3"

gobin="$work/agents-managerd-go"
(cd "$root/godaemon" && "${GO:-go}" build -o "$gobin" ./cmd/agents-managerd-go)
"$gobin" --port "$goport" --data-dir "$dataDir" --upstream "$rustURL" >"$work/go.log" 2>&1 &
go=$!
ready=
for _ in $(seq 1 60); do
    kill -0 "$go" 2>/dev/null || break
    if curl -s -m 2 -o /dev/null "http://127.0.0.1:$goport/api/healthz"; then ready=1; break; fi
    sleep 1
done
if [ -z "$ready" ]; then
    echo "the Go daemon did not start on $goport" >&2
    tail -n 40 "$work/go.log" >&2
    exit 1
fi

jq --arg base "http://127.0.0.1:$goport" '.base_url = $base' "$AM_CONTRACT_TARGET" > "$work/go-target.json"
export AM_CONTRACT_TARGET="$work/go-target.json"
(cd "$root/godaemon" && "${GO:-go}" test -count=1 -v -run TestAgainstTarget ./contract)
