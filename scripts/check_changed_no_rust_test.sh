#!/usr/bin/env bash
set -euo pipefail
unset CHECK_RUST CHECK_TESTS CHECK_MAX_LOAD

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp="$(mktemp -d "${TMPDIR:-/tmp}/am-check-no-rust.XXXXXX")"
trap '/bin/rm -rf "$tmp"' EXIT
fx="$tmp/repo"
mkdir -p "$fx/scripts" "$fx/web" "$fx/godaemon" "$fx/bin" "$tmp/home"
for f in check.sh race-shards.sh ci-changed-parts.sh ci-daemon-filters.sh ci-rules.tsv check-go-affected.sh web-test-shards.sh wait-load.sh; do
    cp "$ROOT/scripts/$f" "$fx/scripts/"
done
printf '#!/usr/bin/env bash\necho mount >>"$AM_TEST_MOUNT_LOG"\nexit "${AM_TEST_MOUNT_RC:-0}"\n' >"$fx/scripts/rust_test_mount_test.sh"
printf '#!/usr/bin/env bash\nexit 0\n' >"$fx/scripts/ci-daemon-filters_test.sh"

cat >"$fx/bin/git" <<'SH'
#!/usr/bin/env bash
case "$*" in
    "diff --name-only HEAD") printf '%s\n' "$AM_TEST_CHANGED" ;;
    "diff --name-only origin/main...HEAD" | "ls-files --others --exclude-standard") ;;
    *) printf 'unexpected git invocation: %s\n' "$*" >&2; exit 90 ;;
esac
SH
cat >"$fx/bin/cargo" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$AM_TEST_CARGO_LOG"
[ "${1:-}" != test ] || echo 'test result: ok. 1 passed; 0 failed; 0 ignored; 0 measured; 0 filtered out; finished in 0.00s'
SH
for tool in bun bunx; do
    printf '#!/usr/bin/env bash\necho "%s $*" >>"$AM_TEST_WEB_LOG"\nexit "${AM_TEST_WEB_RC:-0}"\n' "$tool" >"$fx/bin/$tool"
done
for tool in gofmt staticcheck exhaustive x86_64-w64-mingw32-gcc; do
    printf '#!/usr/bin/env bash\necho "%s $*" >>"$AM_TEST_GO_LOG"\n' "$tool" >"$fx/bin/$tool"
done
cat >"$fx/bin/go" <<'SH'
#!/usr/bin/env bash
echo "go $*" >>"$AM_TEST_GO_LOG"
case "$*" in
    "list ./cmd/agents-managerd-go/") echo "example.com/main/cmd/agents-managerd-go" ;;
    "list ./...") printf '%s\n' "example.com/main/cmd/agents-managerd-go" "example.com/main/internal/a" ;;
    *"test -list"*) printf '%s\n' TestA TestB TestC TestD TestE ;;
esac
exit 0
SH
for tool in rustc rustup; do cp "$fx/bin/cargo" "$fx/bin/$tool"; done
chmod +x "$fx/bin/"*

export AM_TEST_CARGO_LOG="$tmp/cargo.log" AM_TEST_WEB_LOG="$tmp/web.log" AM_TEST_GO_LOG="$tmp/go.log" AM_TEST_MOUNT_LOG="$tmp/mount.log"
export AGM_GO_REMOTE_ENV=/dev/null AGM_GO_REMOTE=
out="$tmp/out.log"
changed() {
    export AM_TEST_CHANGED="$1"
    : >"$AM_TEST_CARGO_LOG"; : >"$AM_TEST_WEB_LOG"; : >"$AM_TEST_GO_LOG"; : >"$AM_TEST_MOUNT_LOG"
    (cd "$fx" && HOME="$tmp/home" PATH="$fx/bin:$PATH" bash scripts/check.sh changed origin/main) >"$out" 2>&1
}
fail() { printf 'FAIL: %s\n' "$1" >&2; cat "$out" "$AM_TEST_CARGO_LOG" >&2; exit 1; }
notice='!! Rust 建置已略過，未驗證；要跑設 CHECK_RUST=1'
skipped() {
    [ ! -s "$AM_TEST_CARGO_LOG" ] || fail "${1}：沒設 CHECK_RUST 卻叫了 cargo／rustc"
    [ "$(grep -c mount "$AM_TEST_MOUNT_LOG")" = 1 ] || fail "${1}：rust_test_mount 不編譯，略過建置時仍要跑一次"
    [ "$(grep -cxF "$notice" "$out")" = 2 ] || fail "${1}：未驗證那一行要印兩次（當下與結尾）"
    [ "$(tail -1 "$out")" = "$notice" ] || fail "${1}：最後一行要是未驗證"
}

for path in daemon/src/queue.rs crates/am-core/src/lib.rs Cargo.lock; do
    changed "$path" || fail "${path}：略過 Rust 要 exit 0"
    skipped "$path"
done

changed daemon/src/cli_update.rs || fail '平台敏感模組要 exit 0'
skipped '平台敏感模組'
grep -q 'Mac 未驗證' "$out" || fail '平台敏感模組要標 Mac 未驗證'

CHECK_RUST=0 changed daemon/src/queue.rs || fail 'CHECK_RUST=0 要 exit 0'
skipped 'CHECK_RUST=0'

CHECK_TESTS=queue:: changed daemon/src/queue.rs || fail 'CHECK_TESTS 沒配 CHECK_RUST 要 exit 0'
skipped 'CHECK_TESTS'
grep -q 'CHECK_TESTS=queue:: 沒有用到' "$out" || fail 'CHECK_TESTS 沒生效要講'

printf '99 99 99 1/1 1\n' >"$tmp/load"
WAIT_LOAD_FILE="$tmp/load" CHECK_MAX_LOAD=1 CHECK_LOAD_TIMEOUT=0 changed daemon/src/queue.rs || fail '沒有東西要跑時不該等負載'
skipped '負載閘'

changed $'daemon/src/queue.rs\nweb/src/a.ts' || fail 'web 與 Rust 混改要過'
skipped 'web 與 Rust 混改'
grep -q '^bunx tsc -b' "$AM_TEST_WEB_LOG" || fail 'Rust 略過時 web 檢查要照跑'

if AM_TEST_MOUNT_RC=1 changed daemon/src/queue.rs; then fail 'Rust 測試掛載紅時要非零'; fi
skipped '掛載紅'

if AM_TEST_WEB_RC=1 changed $'daemon/src/queue.rs\nweb/src/a.ts'; then fail 'web 紅時要非零'; fi
skipped 'web 紅'

changed $'daemon/src/queue.rs\ngodaemon/internal/a.go' || fail 'go 與 Rust 混改要過'
skipped 'go 與 Rust 混改'
grep -q '^go vet' "$AM_TEST_GO_LOG" || fail 'Rust 略過時 go 檢查要照跑'

changed web/src/a.ts || fail '只改 web 要過'
! grep -qF 'Rust 建置已略過' "$out" || fail '沒改 Rust 不該印未驗證'
[ ! -s "$AM_TEST_MOUNT_LOG" ] || fail '沒改 Rust 不該跑 rust_test_mount'

CHECK_RUST=1 changed daemon/src/queue.rs || fail 'CHECK_RUST=1 要過'
grep -q '^test -p agents-managerd --locked -- .*queue::' "$AM_TEST_CARGO_LOG" || fail 'CHECK_RUST=1 沒跑改到模組的測試'
[ -s "$AM_TEST_MOUNT_LOG" ] || fail 'CHECK_RUST=1 沒跑 rust_test_mount'
if [ "$(uname -s)" = Linux ]; then
    grep -q 'x86_64-pc-windows-gnu' "$AM_TEST_CARGO_LOG" || fail 'CHECK_RUST=1 沒跑 windows-gnu'
fi
! grep -qF 'Rust 建置已略過' "$out" || fail 'CHECK_RUST=1 不該印未驗證'

echo 'check-changed-no-rust: 預設不叫 cargo、照跑測試掛載檢查並印未驗證、CHECK_RUST=1 照舊'
