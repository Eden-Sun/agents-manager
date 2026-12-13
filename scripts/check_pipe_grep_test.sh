#!/usr/bin/env bash
set -euo pipefail
export CHECK_RUST=1

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
fail=0
bad() { printf 'FAIL: %s\n' "$*" >&2; fail=1; }

pipe_q='\|[[:space:]]*grep([[:space:]]+-[^[:space:]]+)*[[:space:]]+(-[A-Za-z]*q[A-Za-z]*|--quiet|--silent)([[:space:]]|$)'
for sample in "echo \"\$x\" | grep -q a" "printf '%s\\n' \"\$x\" | grep -Eq a" "echo \"\$x\" | grep -qx a" \
    "printf '%s\\n' \"\$x\" | grep -qxF -- a" "echo \"\$x\" |grep -qE a" "echo \"\$x\" | grep -E -q a" "echo \"\$x\" | grep --quiet a"; do
    grep -Eq "$pipe_q" <<<"$sample" || bad "靜態檢查漏抓：$sample"
done
for sample in "grep -qx a <<<\"\$x\"" "printf '%s\\n' \"\$x\" | grep -E a >/dev/null" "printf '%s\\n' \"\$x\" | grep -Ev a"; do
    if grep -Eq "$pipe_q" <<<"$sample"; then bad "靜態檢查誤抓：$sample"; fi
done
hits="$(grep -nE "$pipe_q" "$ROOT/scripts/check.sh" | grep -vE '^[0-9]+:[[:space:]]*#' || true)"
[ -z "$hits" ] || bad "check.sh 仍有 '| grep -q…' 管線，pipefail 下大量輸入會 EPIPE：
$hits"

tmp="$(mktemp -d "${TMPDIR:-/tmp}/am-check-pipe-grep.XXXXXX")"
trap '/bin/rm -rf "$tmp"' EXIT
fx="$tmp/repo"
mkdir -p "$fx/scripts" "$fx/web" "$fx/bin"
cp "$ROOT/scripts/check.sh" "$ROOT/scripts/race-shards.sh" "$ROOT/scripts/ci-changed-parts.sh" "$ROOT/scripts/ci-daemon-filters.sh" "$ROOT/scripts/ci-rules.tsv" "$fx/scripts/"
seq -f 'daemon/src/gen/m%05g.rs' 1 20000 >"$tmp/changed"

cat >"$fx/bin/git" <<'SH'
#!/usr/bin/env bash
case "$*" in
    "diff --name-only origin/main...HEAD") ;;
    "diff --name-only HEAD") cat "$AM_TEST_CHANGED_FILE" ;;
    "ls-files --others --exclude-standard") ;;
    *) printf 'unexpected git invocation: %s\n' "$*" >&2; exit 90 ;;
esac
SH
cat >"$fx/bin/cargo" <<'SH'
#!/usr/bin/env bash
case "$1" in
    check) exit 0 ;;
    test)
        printf 'running 1 test\ntest a::tests::fine ... ok\n\ntest result: ok. 1 passed; 0 failed; 0 ignored\n'
        exit 0 ;;
esac
SH
printf '#!/usr/bin/env bash\nexit 0\n' >"$fx/bin/x86_64-w64-mingw32-gcc"
chmod +x "$fx/bin/git" "$fx/bin/cargo" "$fx/bin/x86_64-w64-mingw32-gcc"

rc=0
out="$(cd "$fx" && AM_TEST_CHANGED_FILE="$tmp/changed" CHECK_TESTS=x PATH="$fx/bin:$PATH" bash scripts/check.sh changed origin/main 2>&1)" || rc=$?
[ "$rc" = 0 ] || bad "兩萬行變更檔下 check.sh changed 中途退出（rc=${rc}）：$(printf '%s\n' "$out" | tail -20)"
case "$out" in *"daemon: cargo test"*) ;; *) bad "兩萬行 daemon 變更卻沒跑 daemon 測試：$(printf '%s\n' "$out" | tail -20)" ;; esac
case "$out" in *"web"*"bun"*) bad "只改 daemon 卻跑了 web：$(printf '%s\n' "$out" | tail -20)" ;; esac

[ "$fail" = 0 ] && echo "check.sh pipe-grep guard: OK"
exit "$fail"
