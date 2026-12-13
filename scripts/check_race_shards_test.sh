#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
ROOT="$(pwd)"
tmp="$(mktemp -d "${TMPDIR:-/tmp}/am-check-race-shards.XXXXXX")"
trap '/bin/rm -rf "$tmp"' EXIT
fail=0
bad() { printf 'FAIL: %s\n' "$*" >&2; fail=1; }
sysbin="$(dirname "$(command -v dirname)"):/bin"
mkdir -p "$tmp/fake" "$tmp/home"
printf 'TestAlpha\nTestBeta\nTestDelta\nTestEpsilon\nTestGamma\nTestZeta\nFuzzParse\nExampleThing\n' >"$tmp/list.txt"
for t in gofmt staticcheck exhaustive; do
    printf '#!/bin/sh\nexit 0\n' >"$tmp/fake/$t"
    chmod +x "$tmp/fake/$t"
done
cat >"$tmp/fake/go" <<SH
#!/bin/sh
printf '%s\n' "\$*" >> "$tmp/calls.log"
case "\$*" in
    "list ./cmd/agents-managerd-go/") printf 'github.com/Eden-Sun/agents-manager/godaemon/cmd/agents-managerd-go\n' ;;
    "list ./...") printf 'github.com/Eden-Sun/agents-manager/godaemon/cmd/agents-managerd-go\ngithub.com/Eden-Sun/agents-manager/godaemon/internal/a\ngithub.com/Eden-Sun/agents-manager/godaemon/internal/b\n' ;;
    *"test -list"*)
        if [ -s "$tmp/fail_list" ]; then exit 1; fi
        cat "$tmp/list.txt"
        ;;
    *"test -race"*)
        printf 'ran: %s\n' "\$*"
        if [ -n "\${FAKE_FAIL_NAME:-}" ]; then
            case "\$*" in *"\$FAKE_FAIL_NAME"*)
                printf 'panic: test timed out after 20m0s\n'
                exit 1
                ;;
            esac
        fi
        ;;
esac
exit 0
SH
chmod +x "$tmp/fake/go"
run_check() {
    rc=0
    env -u AGM_GO_REMOTE AGM_GO_REMOTE_ENV=/dev/null PATH="$tmp/fake:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$sysbin" HOME="$tmp/home" "$BASH" "$ROOT/scripts/check.sh" go >"$tmp/out.log" 2>&1 || rc=$?
}
export FAKE_FAIL_NAME=""

rm -f "$tmp/calls.log"
run_check
[ "$rc" = 0 ] || { bad "全綠情境 rc 要 0，實際 ${rc}"; cat "$tmp/out.log" >&2; }
others_line="$(grep '^test -race -count=1 -timeout 20m github' "$tmp/calls.log" || true)"
case "$others_line" in
    *internal/a*internal/b*) ;;
    *) bad "其餘套件那行要含 internal/a 與 internal/b：${others_line}" ;;
esac
case "$others_line" in
    *cmd/agents-managerd-go*) bad "其餘套件那行不可含 cmd/agents-managerd-go：${others_line}" ;;
esac
shard_lines="$(grep -- '-run ' "$tmp/calls.log" || true)"
[ "$(printf '%s\n' "$shard_lines" | grep -c .)" = 4 ] || bad "shard 應有 4 行，實際：${shard_lines}"
printf '%s\n' "$shard_lines" | grep -v -- '-timeout 20m' && bad "每片都要 -timeout 20m"
extract_names() {
    awk '{ i = index($0, "-run ^("); if (i == 0) next; s = substr($0, i + 7); j = index(s, ")$"); print substr(s, 1, j - 1) }' | tr '|' '\n'
}
all_names="$(printf '%s\n' "$shard_lines" | extract_names | LC_ALL=C sort)"
want_names="$(LC_ALL=C sort "$tmp/list.txt")"
[ "$all_names" = "$want_names" ] || bad "shard 併集要等於完整清單（含 Fuzz／Example），want：${want_names} got：${all_names}"
dup="$(printf '%s\n' "$shard_lines" | extract_names | sort | uniq -d)"
[ -z "$dup" ] || bad "shard 不可重複：${dup}"
grep -q '分 4 片（共 8 項）' "$tmp/out.log" || bad "輸出要印總項數 8，實際：$(grep '分 4 片' "$tmp/out.log" || true)"

rm -f "$tmp/calls.log"
export FAKE_FAIL_NAME="TestGamma"
run_check
[ "$rc" != 0 ] || bad "任一片紅時整支 check.sh 要非零"
grep -q 'go: cmd/agents-managerd-go shard [0-9]/4 輸出' "$tmp/out.log" || bad "失敗片輸出要整段印出並有 shard 標題"
grep -q 'ran: test -race' "$tmp/out.log" || bad "失敗片的完整輸出要出現"
grep -q 'go test -race 失敗' "$tmp/out.log" || bad "失敗摘要要點名 shard"
grep -q '逾時：go test -timeout 20m' "$tmp/out.log" || bad "逾時要印 shard 與 20m 上限"
export FAKE_FAIL_NAME=""

rm "$tmp/list.txt"
printf 'not-a-test\n' >"$tmp/list.txt"
run_check
[ "$rc" != 0 ] || bad "清單沒有任何測試時要失敗，不可放行"
grep -q '測試清單是空的' "$tmp/out.log" || bad "空清單要說明原因"
printf 'TestAlpha\nTestBeta\nTestDelta\nTestEpsilon\nTestGamma\nTestZeta\nFuzzParse\nExampleThing\n' >"$tmp/list.txt"

printf 'x\n' >"$tmp/fail_list"
run_check
[ "$rc" != 0 ] || bad "go test -list 失敗時要失敗"
grep -q 'go test -list' "$tmp/out.log" || bad "list 失敗要說明"

if [ "$fail" = 0 ]; then echo "check_race_shards_test: ok"; fi
exit "$fail"
