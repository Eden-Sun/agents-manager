#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
ROOT="$(pwd)"
tmp="$(mktemp -d "${TMPDIR:-/tmp}/am-check-go-part.XXXXXX")"
trap '/bin/rm -rf "$tmp"' EXIT
fail=0
sysbin="$(dirname "$(command -v dirname)")"

mkdir -p "$tmp/fake" "$tmp/home"
for t in go staticcheck exhaustive; do
    printf '#!/bin/sh\necho "%s $*" >> "%s/calls.log"\n' "$t" "$tmp" >"$tmp/fake/$t"
    chmod +x "$tmp/fake/$t"
done
run_check() {
    rc=0
    env PATH="$tmp/fake:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$sysbin" HOME="$tmp/home" /bin/bash "$ROOT/scripts/check.sh" "$@" >"$tmp/out.log" 2>&1 || rc=$?
}

run_check go
want=$'go vet ./...\nstaticcheck ./...\nexhaustive ./...\ngo build ./...\ngo vet ./...\ngo build ./...\ngo vet ./...\ngo build ./...\ngo vet ./...\ngo test -race -count=1 ./...'
got="$(cat "$tmp/calls.log")"
if [ "$got" != "$want" ]; then
    printf 'FAIL: check.sh go 的呼叫順序不對：\n%s\n' "$got" >&2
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
