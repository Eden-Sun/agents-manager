#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
unset CHECK_GO_UNCACHED
ROOT="$(pwd)"
tmp="$(mktemp -d "${TMPDIR:-/tmp}/am-check-go-part.XXXXXX")"
trap '/bin/rm -rf "$tmp"' EXIT
fail=0
sysbin="$tmp/sys"
mkdir -p "$sysbin"
for d in /bin "$(dirname "$(command -v dirname)")"; do
    for f in "$d"/*; do
        case "${f##*/}" in go|gofmt|staticcheck|exhaustive) continue ;; esac
        if [ -f "$f" ] && [ -x "$f" ]; then ln -sf "$f" "$sysbin/${f##*/}"; fi
    done
done

realgo="$(command -v go || true)"
[ -n "$realgo" ] || realgo="$HOME/.local/go/bin/go"
mkdir -p "$tmp/fake" "$tmp/home"
for t in go gofmt staticcheck exhaustive; do
    printf '#!/bin/sh\necho "%s $*" >> "%s/calls.log"\n' "$t" "$tmp" >"$tmp/fake/$t"
    chmod +x "$tmp/fake/$t"
done
{
printf '%s\n' '#!/bin/sh'
printf '%s\n' "echo \"go \$*\" >> \"$tmp/calls.log\""
printf '%s\n' "if [ \"\$1\" = list ]; then exec env HOME=\"$HOME\" \"$realgo\" \"\$@\"; fi"
printf '%s\n' 'case "$*" in *"test -list"*) printf "%s\n" TestAlpha TestBeta TestGamma TestDelta TestEpsilon ;; esac'
} >"$tmp/fake/go"
chmod +x "$tmp/fake/go"
printf '#!/bin/sh\necho "gofmt $*" >> "%s/calls.log"\n[ -f "%s/gofmt.out" ] && cat "%s/gofmt.out"\nexit 0\n' "$tmp" "$tmp" "$tmp" >"$tmp/fake/gofmt"
run_check() {
    rc=0
    env PATH="$tmp/fake:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$sysbin" HOME="$tmp/home" "$BASH" "$ROOT/scripts/check.sh" "$@" >"$tmp/out.log" 2>&1 || rc=$?
}

run_check go
want_head=$'gofmt -l .\ngo vet ./...\nstaticcheck ./...\nexhaustive ./...\ngo build ./...\ngo vet ./...\ngo build ./...\ngo vet ./...\ngo build ./...\ngo vet ./...'
if [ "$(head -1 "$tmp/calls.log")" != 'gofmt -l .' ] || [ "$(head -10 "$tmp/calls.log" | LC_ALL=C sort)" != "$(printf '%s\n' "$want_head" | LC_ALL=C sort)" ]; then
    printf 'FAIL: check.sh go 的靜態檢查呼叫不對（gofmt 要先，其餘九個都要在 go test 之前）：\n%s\n' "$(head -10 "$tmp/calls.log")" >&2
    fail=1
fi
if ! grep -q '^go list ./cmd/agents-managerd-go/' "$tmp/calls.log" || ! grep -q '^go list ./\.\.\.$' "$tmp/calls.log" || ! grep -q 'test -list' "$tmp/calls.log"; then
    echo "FAIL: 全量時應先列套件與測試清單再分片" >&2
    fail=1
fi
if [ "$(grep -c -- '-run ' "$tmp/calls.log")" != 5 ]; then
    echo "FAIL: 全量時 cmd/agents-managerd-go 應跑 5 片，實際 calls：$(grep -- '-run ' "$tmp/calls.log")" >&2
    fail=1
fi
others_line="$(grep '^go test -race' "$tmp/calls.log" | grep -v -- '-run ' || true)"
case "$others_line" in
    *" -timeout 20m "*) ;;
    *) echo "FAIL: 其餘套件應帶 -timeout 20m：${others_line}" >&2; fail=1 ;;
esac
case "$others_line" in
    *"/cmd/agents-managerd-go"*) echo "FAIL: 其餘套件不可含 cmd/agents-managerd-go：${others_line}" >&2; fail=1 ;;
esac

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
if [ "$(head -1 "$tmp/calls.log")" != 'gofmt -l .' ] || ! grep -qx 'go vet ./...' "$tmp/calls.log"; then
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
if [ "$rc" != 0 ] || ! grep -qx 'go: 缺 staticcheck，只略過這一項，其餘 Go 檢查照跑' "$tmp/out.log" || ! grep -qx 'go: 略過（缺 staticcheck）' "$tmp/out.log"; then
    printf 'FAIL: lenient（full／default 模式）缺 staticcheck 應只略過 staticcheck 並 rc=0，實際 rc=%s：\n' "$rc" >&2
    cat "$tmp/out.log" >&2
    fail=1
fi
if grep -q '^staticcheck' "$tmp/calls.log" || [ "$(head -1 "$tmp/calls.log")" != 'gofmt -l .' ] ||
    [ "$(grep -cx 'go vet ./...' "$tmp/calls.log")" != 4 ] || [ "$(grep -cx 'go build ./...' "$tmp/calls.log")" != 3 ] ||
    ! grep -qx 'exhaustive ./...' "$tmp/calls.log" || [ "$(grep -c -- '-run ' "$tmp/calls.log")" != 5 ]; then
    echo "FAIL: lenient 缺一個 linter 時，gofmt、vet、exhaustive、三平台 build 與 go test 都要照跑：" >&2
    cat "$tmp/calls.log" >&2
    fail=1
fi

mv "$tmp/fake/go" "$tmp/fake/go.keep"
rm -f "$tmp/calls.log"
run_check go lenient
if [ "$rc" != 0 ] || ! grep -qx 'go: 略過（缺 go）' "$tmp/out.log" || [ -e "$tmp/calls.log" ]; then
    printf 'FAIL: lenient 連 go 都沒有時才整段略過，實際 rc=%s：\n' "$rc" >&2
    cat "$tmp/out.log" >&2
    fail=1
fi
mv "$tmp/fake/go.keep" "$tmp/fake/go"

run_check bogus-mode
if [ "$rc" != 2 ] || ! grep -q 'web-bundle' "$tmp/out.log" || ! grep -q 'web-verify' "$tmp/out.log" || ! grep -q 'default' "$tmp/out.log" || ! grep -q 'ops \[<base> <main> \[<head>\]\]' "$tmp/out.log"; then
    printf 'FAIL: 不認得的模式應 rc=2 並列出全部模式，實際 rc=%s：\n' "$rc" >&2
    cat "$tmp/out.log" >&2
    fail=1
fi

restore_fakes() {
    for t in staticcheck exhaustive; do
        printf '#!/bin/sh\necho "%s $*" >> "%s/calls.log"\n' "$t" "$tmp" >"$tmp/fake/$t"
        chmod +x "$tmp/fake/$t"
    done
}
break_fake() {
    printf '#!/bin/sh\necho "%s $*" >> "%s/calls.log"\necho "%s-output-marker"\nexit 1\n' "$1" "$tmp" "$1" >"$tmp/fake/$1"
    chmod +x "$tmp/fake/$1"
}
other_static_ran() {
    [ "$(grep -cx 'go vet ./...' "$tmp/calls.log")" = 4 ] && [ "$(grep -cx 'go build ./...' "$tmp/calls.log")" = 3 ] &&
        grep -qx 'exhaustive ./...' "$tmp/calls.log" && grep -qx 'staticcheck ./...' "$tmp/calls.log"
}

restore_fakes
break_fake staticcheck
rm -f "$tmp/calls.log"
run_check go
if [ "$rc" = 0 ] || ! other_static_ran || ! grep -q '^staticcheck-output-marker$' "$tmp/out.log" ||
    [ "$(grep '靜態檢查失敗' "$tmp/out.log")" != '!! go 靜態檢查失敗：staticcheck ./...' ] || grep -q '^go test' "$tmp/calls.log"; then
    printf 'FAIL: staticcheck 失敗要點名它、其餘靜態檢查照跑、不跑 go test，rc=%s\n' "$rc" >&2
    cat "$tmp/out.log" >&2
    fail=1
fi
if [ "$(grep -A1 '^==> go: staticcheck' "$tmp/out.log" | tail -1)" != 'staticcheck-output-marker' ]; then
    echo "FAIL: 失敗步驟的輸出要在它自己的步驟標題底下" >&2
    cat "$tmp/out.log" >&2
    fail=1
fi

restore_fakes
break_fake staticcheck
break_fake exhaustive
rm -f "$tmp/calls.log"
run_check go
if [ "$rc" = 0 ] || [ "$(grep -c '靜態檢查失敗' "$tmp/out.log")" != 2 ] || ! grep -qx '!! go 靜態檢查失敗：exhaustive ./...' "$tmp/out.log"; then
    printf 'FAIL: 兩個靜態檢查都失敗要兩個都點名，rc=%s\n' "$rc" >&2
    cat "$tmp/out.log" >&2
    fail=1
fi
go_test_line() {
    grep '^go test' "$tmp/calls.log" | tail -1
}
godaemon_mod=github.com/Eden-Sun/agents-manager/godaemon

if [ -x "$realgo" ]; then
    restore_fakes
    rm -f "$tmp/calls.log"
    run_check go strict "godaemon/cmd/golden-replay/main.go"
    want="go test -race -timeout 20m -parallel=8 -count=1 ${godaemon_mod}/cmd/golden-replay"
    if [ "$rc" != 0 ] || [ "$(go_test_line)" != "$want" ]; then
        printf 'FAIL: 葉套件改動應只測該套件，want=%s got=%s rc=%s\n' "$want" "$(go_test_line)" "$rc" >&2
        cat "$tmp/out.log" >&2
        fail=1
    fi
    if ! grep -qx 'go build ./...' "$tmp/calls.log" || ! grep -qx 'go vet ./...' "$tmp/calls.log" || ! grep -qx 'staticcheck ./...' "$tmp/calls.log"; then
        echo "FAIL: 受影響套件只能縮小 go test，gofmt／vet／build 仍要全樹" >&2
        fail=1
    fi

    restore_fakes
    rm -f "$tmp/calls.log"
    run_check go strict "godaemon/internal/golden/golden.go"
    line="$(grep '^go test -race' "$tmp/calls.log" | grep -v -- '-run ' | tr '\n' ' ')"
    if [ "$rc" != 0 ] || ! grep -q "${godaemon_mod}/internal/golden" <<<"$line" || ! grep -q "${godaemon_mod}/cmd/golden-replay" <<<"$line" || grep -q "${godaemon_mod}/internal/access" <<<"$line"; then
        printf 'FAIL: 改到被 import 的套件，應測它加上所有反向依賴，且不含無關套件，got=%s rc=%s\n' "$line" "$rc" >&2
        cat "$tmp/out.log" >&2
        fail=1
    fi

    restore_fakes
    rm -f "$tmp/calls.log"
    run_check go strict "godaemon/internal/golden/testdata/x.json"
    want="go test -race -timeout 20m -parallel=8 -count=1 ${godaemon_mod}/internal/golden"
    if [ "$rc" != 0 ] || [ "$(go_test_line)" != "$want" ]; then
        printf 'FAIL: testdata 只測它自己的套件，want=%s got=%s rc=%s\n' "$want" "$(go_test_line)" "$rc" >&2
        cat "$tmp/out.log" >&2
        fail=1
    fi
else
    echo "check_go_part_test: 找不到真的 go（${realgo}），略過要 go list 的受影響套件兩條" >&2
fi

for files in "godaemon/go.mod" "godaemon/go.sum" "godaemon/contract/fixtures/a.json" "crates/am-base/src/db.rs"; do
    restore_fakes
    rm -f "$tmp/calls.log"
    run_check go strict "$files"
    if [ "$rc" != 0 ] || [ "$(grep -c -- "-run " "$tmp/calls.log")" != 5 ] || grep "^go test -race" "$tmp/calls.log" | grep -v -- "-run " | grep -q "/cmd/agents-managerd-go"; then
        printf 'FAIL: %s 應退回全量 ./...，got=%s rc=%s\n' "$files" "$(go_test_line)" "$rc" >&2
        cat "$tmp/out.log" >&2
        fail=1
    fi
done

restore_fakes
rm -f "$tmp/calls.log"
run_check go strict "docs/x.md"
if [ "$rc" != 0 ] || [ -n "$(go_test_line)" ] || ! grep -q '略過 go test' "$tmp/out.log"; then
    printf 'FAIL: 沒有影響 Go 的改動應略過 go test，rc=%s\n' "$rc" >&2
    cat "$tmp/out.log" >&2
    fail=1
fi

restore_fakes
rm -f "$tmp/calls.log"
run_check go
if [ "$(grep -c -- "-run " "$tmp/calls.log")" != 5 ] || grep "^go test -race" "$tmp/calls.log" | grep -v -- "-run " | grep -q "/cmd/agents-managerd-go"; then
    echo "FAIL: 不帶檔案（全量／CI）應分 5 片跑 cmd/agents-managerd-go，其餘套件不可含它" >&2
    fail=1
fi

if [ "$fail" = 0 ]; then echo "check_go_part_test: ok"; fi
exit "$fail"
