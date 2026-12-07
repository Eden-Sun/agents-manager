#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
work=$(mktemp -d)
export AM_CONTRACT_TARGET="$work/target.json"
server=
cleanup() {
    rm -f "$AM_CONTRACT_TARGET"
    [ -z "$server" ] || wait "$server" || true
    rm -rf "${work:?}"
}
trap cleanup EXIT

bin=$(cd "$root" && AGM_RUST_ENGINE=cargo cargo build -p agents-managerd --lib --tests --message-format=json |
    jq -r 'select(.reason == "compiler-artifact" and .profile.test and .target.name == "agents_managerd") | .executable // empty')
[ -x "$bin" ] || { echo "no agents-managerd test binary" >&2; exit 1; }
(cd "$root/daemon" && CARGO_MANIFEST_DIR="$root/daemon" exec "$bin" serve_a_contract_target --ignored) >"$work/server.log" 2>&1 &
server=$!
for _ in $(seq 1 1800); do
    [ -f "$AM_CONTRACT_TARGET" ] && break
    kill -0 "$server" 2>/dev/null || break
    sleep 1
done
if [ ! -f "$AM_CONTRACT_TARGET" ]; then
    echo "the Rust test daemon did not start" >&2
    tail -n 40 "$work/server.log" >&2
    exit 1
fi
(cd "$root/godaemon" && "${GO:-go}" test -count=1 -v -run TestAgainstTarget ./contract)
