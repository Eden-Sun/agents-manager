#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "${work:?}"' EXIT

bin=${AM_RUST_TEST_BIN:-$(cd "$root" && AGM_RUST_ENGINE=cargo cargo build -p agents-managerd --lib --tests --message-format=json |
    jq -r 'select(.reason == "compiler-artifact" and .profile.test and .target.name == "agents_managerd") | .executable // empty')}
[ -x "$bin" ] || { echo "no agents-managerd test binary" >&2; exit 1; }
export AGM_GO_LOCAL=1 AM_P2_REQUIRE=1
(cd "$root/godaemon" && "${GO:-go}" build -o "$work/agents-managerd-go" ./cmd/agents-managerd-go)
cd "$root/godaemon"
AM_P2_RUST_BIN="$bin" AM_P2_GO_BIN="$work/agents-managerd-go" AM_P2_DAEMON_DIR="$root/daemon" \
    "${GO:-go}" test -count=1 -v -timeout 9m -run "${RUN:-TestP2}" ./contract "$@" | tee "$work/test.log"
if grep -q -- '^--- SKIP' "$work/test.log"; then
    echo "run-p2-contract: a contract test skipped; this script never allows a skip" >&2
    exit 1
fi
