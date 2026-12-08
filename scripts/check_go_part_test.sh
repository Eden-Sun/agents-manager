#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
ROOT="$(pwd)"
tmp="$(mktemp -d "${TMPDIR:-/tmp}/am-check-go-part.XXXXXX")"
trap '/bin/rm -rf "$tmp"' EXIT
fail=0
sysbin="$(dirname "$(command -v dirname)")"

mkdir -p "$tmp/fake" "$tmp/home"
for t in go gofmt staticcheck exhaustive; do
    printf '#!/bin/sh\necho "%s $*" >> "%s/calls.log"\n' "$t" "$tmp" >"$tmp/fake/$t"
    chmod +x "$tmp/fake/$t"
done
printf '#!/bin/sh\necho "gofmt $*" >> "%s/calls.log"\n[ -f "%s/gofmt.out" ] && cat "%s/gofmt.out"\nexit 0\n' "$tmp" "$tmp" "$tmp" >"$tmp/fake/gofmt"
run_check() {
    rc=0
    env PATH="$tmp/fake:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$sysbin" HOME="$tmp/home" /bin/bash "$ROOT/scripts/check.sh" "$@" >"$tmp/out.log" 2>&1 || rc=$?
}

run_check go
want=$'gofmt -l .\ngo vet ./...\nstaticcheck ./...\nexhaustive ./...\ngo build ./...\ngo vet ./...\ngo build ./...\ngo vet ./...\ngo build ./...\ngo vet ./...\ngo test -race -count=1 ./...'
got="$(cat "$tmp/calls.log")"
if [ "$got" != "$want" ]; then
    printf 'FAIL: check.sh go 的呼叫順序不對：\n%s\n' "$got" >&2
    fail=1
fi

rm -f "$tmp/calls.log"
printf 'internal/shadow/diff.go\n' >"$tmp/gofmt.out"
run_check go
if [ "$rc" = 0 ] || ! grep -q 'internal/shadow/diff.go' "$tmp/out.log" || ! grep -q '未 gofmt' "$tmp/out.log"; then
    printf 'FAIL: gofmt -l 列出未格式化檔案時 check.sh go 應失敗並點名檔案，實際 rc=%s：\n' "$rc" >&2
    cat "$tmp/out.log" >&2
    fail=1
fi
if grep -q '^go vet' "$tmp/calls.log" 2>/dev/null; then
    echo "FAIL: gofmt 失敗後不應繼續跑 go vet" >&2
    fail=1
fi
rm -f "$tmp/gofmt.out" "$tmp/calls.log"
run_check go
want_after_gofmt=$'gofmt -l .\ngo vet ./...'
if [ "$(cat "$tmp/calls.log" | head -2)" != "$want_after_gofmt" ]; then
    echo "FAIL: 格式乾淨時 gofmt 應先於 go vet 執行" >&2
    fail=1
fi
rm -f "$tmp/fake/staticcheck" "$tmp/calls.log"
run_check go
if [ "$rc" != 2 ] || ! grep -q '^go: 缺 staticcheck' "$tmp/out.log"; then
    printf 'FAIL: strict（check.sh go）缺 staticcheck 應 rc=2 並印出缺哪個，實際 rc=%s：\n' "$rc" >&2
    cat "$tmp/out.log" >&2
    fail=1
fi
if [ -e "$tmp/calls.log" ]; then
    echo "FAIL: strict 缺工具時不應跑任何 go 指令" >&2
    fail=1
fi

run_check go lenient
if [ "$rc" != 0 ] || ! grep -qx 'go: 略過（缺 staticcheck）' "$tmp/out.log"; then
    printf 'FAIL: lenient（full／default 模式）缺 staticcheck 應印「go: 略過（缺 staticcheck）」並 rc=0，實際 rc=%s：\n' "$rc" >&2
    cat "$tmp/out.log" >&2
    fail=1
fi
if [ -e "$tmp/calls.log" ]; then
    echo "FAIL: lenient 缺工具時不應跑任何 go 指令" >&2
    fail=1
fi

if [ "$fail" = 0 ]; then echo "check_go_part_test: ok"; fi
exit "$fail"
