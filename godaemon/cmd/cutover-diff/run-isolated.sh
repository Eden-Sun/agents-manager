#!/usr/bin/env bash
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$here/../../.." && pwd)
goport=${AM_GO_CONTRACT_PORT:-7792}
work=$(mktemp -d)
go= ; server=
cleanup() {
    [ -z "$go" ] || { kill "$go" 2>/dev/null || true; wait "$go" 2>/dev/null || true; }
    rm -f "${work:?}/target.json"
    [ -z "$server" ] || wait "$server" || true
    rm -rf "${work:?}"
}
trap cleanup EXIT

if [ "$goport" = 7788 ] || ss -ltn | grep -q "127.0.0.1:$goport "; then
    echo "port $goport is unusable; set AM_GO_CONTRACT_PORT" >&2
    exit 1
fi

bin=${AM_RUST_TEST_BIN:-$(cd "$root" && AGM_RUST_ENGINE=cargo cargo build -p agents-managerd --lib --tests --message-format=json |
    jq -r 'select(.reason == "compiler-artifact" and .profile.test and .target.name == "agents_managerd") | .executable // empty')}
[ -x "$bin" ] || { echo "no agents-managerd test binary" >&2; exit 1; }
(cd "$root/godaemon" && "${GO:-go}" build -o "$work/" ./cmd/agents-managerd-go ./cmd/cutover-diff)

mkdir "$work/home"
isolated=(env -i PATH=/usr/bin:/bin "HOME=$work/home" "TMPDIR=$work/home")
(cd "$root/daemon" && exec "${isolated[@]}" "CARGO_MANIFEST_DIR=$root/daemon" "AM_CONTRACT_TARGET=$work/target.json" \
    "$bin" serve_a_contract_target --ignored) >"$work/rust.log" 2>&1 &
server=$!
for _ in $(seq 1 300); do
    [ -f "$work/target.json" ] && break
    kill -0 "$server" 2>/dev/null || break
    sleep 1
done
[ -f "$work/target.json" ] || { echo "the Rust test daemon did not start" >&2; tail -n 40 "$work/rust.log" >&2; exit 1; }

rust=$(jq -r .base_url "$work/target.json")
data=$(jq -r .data_dir "$work/target.json")
case "$data" in
    "$work"/*) ;;
    *) echo "the Rust test data dir is not inside the isolated directory" >&2; exit 1 ;;
esac
(umask 077 && jq -jr .ui_token "$work/target.json" >"$data/ui-token")
ln -s db.sqlite3 "$data/agents-manager.sqlite3"
sqlite3 -bail "$data/db.sqlite3" <"$here/isolated-seed.sql" >/dev/null

version=$(sed -n 's/^const PROMPT_VERSION: &str = "\(.*\)";$/\1/p' "$root/daemon/src/message_translate.rs")
mkdir -p "$data/message-translate"
for i in 00620 00619 00618; do
    id=SEEDMSGA$i
    key=$({ printf '%s\0%s\0' "$version" "$id"; sqlite3 -readonly "$data/db.sqlite3" "SELECT hex(content) FROM messages WHERE id = '$id'" | xxd -r -p; } | sha256sum | cut -d' ' -f1)
    jq -n --arg id "$id" --arg v "$version" --arg at "2026-03-0${i: -1}T00:00:00.000Z" \
        '{translation: "譯文 <b>", model: "seed", prompt_version: $v, cost_usd: 0.0000001, jev_prob: 1.0, low_confidence: false, message_id: $id, project_id: "pa", translated_at: $at}' \
        >"$data/message-translate/$key.json"
done

"${isolated[@]}" "$work/agents-managerd-go" --port "$goport" --data-dir "$data" --upstream "$rust" >"$work/go.log" 2>&1 &
go=$!
ready=
for _ in $(seq 1 60); do
    kill -0 "$go" 2>/dev/null || break
    if curl -s -m 2 -o /dev/null "http://127.0.0.1:$goport/api/healthz"; then ready=1; break; fi
    sleep 1
done
[ -n "$ready" ] || { echo "the Go daemon did not start on $goport" >&2; tail -n 40 "$work/go.log" >&2; exit 1; }

"$work/cutover-diff" --rust "$rust" --go "http://127.0.0.1:$goport" --data-dir "$data" "$@"
