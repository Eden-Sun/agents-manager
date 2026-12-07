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
env PATH="$tmp/fake:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$sysbin" HOME="$tmp/home" /bin/bash "$ROOT/scripts/check.sh" go >"$tmp/out.log" 2>&1
want=$'go vet ./...\nstaticcheck ./...\nexhaustive ./...\ngo test -race -count=1 ./...'
got="$(cat "$tmp/calls.log")"
if [ "$got" != "$want" ]; then
    printf 'FAIL: check.sh go 的呼叫順序不對：\n%s\n' "$got" >&2
    fail=1
fi

rm -f "$tmp/fake/staticcheck"
rc=0
env PATH="$tmp/fake:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$sysbin" HOME="$tmp/home" /bin/bash "$ROOT/scripts/check.sh" go >"$tmp/out2.log" 2>&1 || rc=$?
if [ "$rc" != 2 ] || ! grep -q '缺 staticcheck' "$tmp/out2.log"; then
    printf 'FAIL: 缺 staticcheck 時應該明確失敗（rc=2 並印出缺哪個工具），實際 rc=%s：\n' "$rc" >&2
    cat "$tmp/out2.log" >&2
    fail=1
fi

if [ "$fail" = 0 ]; then echo "check_go_part_test: ok"; fi
exit "$fail"
