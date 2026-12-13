#!/usr/bin/env bash
set -euo pipefail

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
cp "$ROOT/scripts/check.sh" "$ROOT/scripts/race-shards.sh" "$ROOT/scripts/ci-changed-parts.sh" "$ROOT/scripts/ci-rules.tsv" "$fx/scripts/"
printf '#!/usr/bin/env bash\nexit 0\n' >"$fx/scripts/web-test-shards.sh"
seq -f 'web/src/gen/m%05g.ts' 1 20000 >"$tmp/changed"

cat >"$fx/bin/git" <<'SH'
#!/usr/bin/env bash
case "$*" in
    "diff --name-only origin/main...HEAD") ;;
    "diff --name-only HEAD") cat "$AM_TEST_CHANGED_FILE" ;;
    "ls-files --others --exclude-standard") ;;
    *) printf 'unexpected git invocation: %s\n' "$*" >&2; exit 90 ;;
esac
SH
for tool in bun bunx; do
    printf '#!/usr/bin/env bash\nexit 0\n' >"$fx/bin/$tool"
    chmod +x "$fx/bin/$tool"
done
printf '#!/usr/bin/env bash\nexit 0\n' >"$fx/bin/x86_64-w64-mingw32-gcc"
chmod +x "$fx/bin/git" "$fx/bin/x86_64-w64-mingw32-gcc"

rc=0
out="$(cd "$fx" && AM_TEST_CHANGED_FILE="$tmp/changed" PATH="$fx/bin:$PATH" bash scripts/check.sh changed origin/main 2>&1)" || rc=$?
[ "$rc" = 0 ] || bad "兩萬行變更檔下 check.sh changed 中途退出（rc=${rc}）：$(printf '%s\n' "$out" | tail -20)"
case "$out" in *"web: bun install"*) ;; *) bad "兩萬行 web 變更卻沒跑 web 檢查：$(printf '%s\n' "$out" | tail -20)" ;; esac
case "$out" in *"go: gofmt"*) bad "只改 web 卻跑了 go：$(printf '%s\n' "$out" | tail -20)" ;; esac

[ "$fail" = 0 ] && echo "check.sh pipe-grep guard: OK"
exit "$fail"
