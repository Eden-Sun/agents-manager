#!/usr/bin/env bash
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
T="$(mktemp -d)"
trap 'rm -rf "${T:?}"' EXIT
export AGM_GO_MUTATION_LOCAL=1 AGM_GO_LOCAL=1 AGM_GO_MUTATION_LOCAL_LOCK="$T/lock" AGM_GO_MUTATION_LOCK="$T/remote-lock" AGM_GO_MUTATION_SLOTS_DIR="$T/no-slots" GOFLAGS=-mod=mod
pass=0 fail=0
ok() { pass=$((pass + 1)); echo "ok   - $1"; }
bad() { fail=$((fail + 1)); echo "FAIL - $1"; }

R="$T/repo"
mkdir -p "$R/scripts/gomutate" "$R/godaemon/gate"
cp "$HERE/go-mutation.sh" "$R/scripts/"
cp "$HERE/gomutate/main.go" "$HERE/gomutate/go.mod" "$R/scripts/gomutate/"
printf 'module example.com/fixture\n\ngo 1.27.4\n' >"$R/godaemon/go.mod"
cat >"$R/godaemon/gate/gate.go" <<'EOF'
package gate

func Allow(n int, admin bool) bool {
	return n < 10
}
EOF
cat >"$R/godaemon/gate/strong.go" <<'EOF'
package gate

func Same(a, b int) bool {
	return a == b
}
EOF
cat >"$R/godaemon/gate/gate_test.go" <<'EOF'
package gate

import "testing"

func TestAllow(t *testing.T) {
	if !Allow(1, true) {
		t.Fatal("admin small n")
	}
}

func TestSame(t *testing.T) {
	if !Same(1, 1) || Same(1, 2) {
		t.Fatal("same")
	}
}
EOF
(
    cd "$R"
    git init -q -b main
    git -c user.email=t@t -c user.name=t add -A
    git -c user.email=t@t -c user.name=t commit -qm base
    git update-ref refs/remotes/origin/main HEAD
)
M="$R/scripts/go-mutation.sh"

out="$("$M" 2>&1)" && rc=0 || rc=$?
if [ "$rc" = 0 ] && grep -q "不用跑" <<<"$out"; then ok "沒有改動就不跑"; else bad "沒有改動 rc=$rc: $out"; fi

cat >"$R/godaemon/gate/gate.go" <<'EOF'
package gate

func Allow(n int, admin bool) bool {
	if !admin {
		return false
	}
	return n < 10
}
EOF
out="$("$M" --timeout 30 2>&1)" && rc=0 || rc=$?
if [ "$rc" = 1 ] && grep -q "^SURVIVED gate/gate.go:4: 刪除 return 前的 if 守門: !admin → false" <<<"$out"; then ok "抓到拿掉安全閘測試仍綠"; else bad "守門存活沒抓到 rc=$rc: $out"; fi
if ! grep -q "gate.go:7:" <<<"$out" && grep -q "存活率 66.7%" <<<"$out"; then ok "只變異改到的行並算出存活率"; else bad "改到的行／存活率: $out"; fi
out="$("$M" --timeout 30 gate/gate.go 2>&1)" && rc=0 || rc=$?
if [ "$rc" = 1 ] && grep -q "^SURVIVED gate/gate.go:7: 邊界: < → <=" <<<"$out" && grep -q "^SURVIVED gate/gate.go:7: 邊界 +1: 10 → 11" <<<"$out"; then ok "直接給檔案就整檔變異（邊界、±1）"; else bad "整檔 rc=$rc: $out"; fi
if ! grep -q "strong.go" <<<"$out"; then ok "預設只變異相對 origin/main 改到的檔"; else bad "變異了沒改的檔: $out"; fi

out="$("$M" --timeout 30 gate/strong.go 2>&1)" && rc=0 || rc=$?
if [ "$rc" = 0 ] && grep -q "存活 0" <<<"$out"; then ok "測試夠的檔結束碼 0"; else bad "strong rc=$rc: $out"; fi

out="$("$M" HEAD..HEAD 2>&1)" && rc=0 || rc=$?
if [ "$rc" = 0 ] && grep -q "不用跑" <<<"$out"; then ok "ref 範圍沒有檔就不跑"; else bad "ref 範圍 rc=$rc: $out"; fi

cat >"$R/godaemon/gate/sql.go" <<'EOF'
package gate

const q = 3

var Query = "SELECT id FROM bots WHERE id = ?"
var Label = "bot"
EOF
out="$("$M" --list godaemon/gate/sql.go 2>&1)" && rc=0 || rc=$?
if [ "$rc" = 0 ] && grep -q '"bot" → ""' <<<"$out" && ! grep -q SELECT <<<"$out" && ! grep -q "3 →" <<<"$out"; then ok "預設跳過 SQL 字串與 const 數字"; else bad "--list rc=$rc: $out"; fi
out="$("$M" --list --sql godaemon/gate/sql.go 2>&1)" || true
if grep -q 'SELECT id FROM bots WHERE id = ?" → ""' <<<"$out"; then ok "--sql 會變異 SQL 字串"; else bad "--sql: $out"; fi
rm "$R/godaemon/gate/sql.go"

out="$("$M" --budget 0 gate/strong.go 2>&1)" && rc=0 || rc=$?
if [ "$rc" = 4 ] && grep -q "結果不完整" <<<"$out"; then ok "總時間用完回 4 並輸出已跑部分"; else bad "budget rc=$rc: $out"; fi

exec 8>"$T/lock"
flock 8
out="$("$M" --wait 1 gate/strong.go 2>&1)" && rc=0 || rc=$?
if [ "$rc" = 75 ] && grep -q "本機上已有變異工作在跑" <<<"$out"; then ok "本機模式同時只准一個變異工作（本機鎖）"; else bad "local lock rc=$rc: $out"; fi
flock -u 8
exec 8>&-

mkdir -p "$T/slots"
exec 7>"$T/slots/heavy.1"
flock 7
out="$(AGM_GO_MUTATION_SLOTS_DIR="$T/slots" AGM_GO_MUTATION_SLOT_COUNT=1 "$M" --wait 1 gate/strong.go 2>&1)" && rc=0 || rc=$?
if [ "$rc" = 75 ] && grep -q "heavy 名額" <<<"$out"; then ok "建置機 heavy 名額滿時等到上限就放棄"; else bad "slot full rc=$rc: $out"; fi
flock -u 7
out="$(AGM_GO_MUTATION_SLOTS_DIR="$T/slots" AGM_GO_MUTATION_SLOT_COUNT=1 "$M" --timeout 30 gate/strong.go 2>&1)" && rc=0 || rc=$?
if [ "$rc" = 0 ]; then ok "拿到 heavy 名額後整個工作照跑"; else bad "slot free rc=$rc: $out"; fi
exec 7>&-

cat >>"$R/godaemon/gate/gate_test.go" <<'EOF'

func TestBroken(t *testing.T) { t.Fatal("broken") }
EOF
out="$("$M" gate/strong.go 2>&1)" && rc=0 || rc=$?
if [ "$rc" = 2 ] && grep -q "未變異時" <<<"$out"; then ok "未變異就失敗時拒絕判定"; else bad "baseline rc=$rc: $out"; fi

out="$("$M" --bogus 2>&1)" && rc=0 || rc=$?
if [ "$rc" = 2 ]; then ok "不認得的選項回 2"; else bad "bogus rc=$rc"; fi

cat >"$T/fakebin-nice" <<'EOF'
#!/bin/sh
echo "nice $*" >>"$NICE_LOG"
exec /usr/bin/nice "$@"
EOF
mkdir -p "$T/fakebin"
mv "$T/fakebin-nice" "$T/fakebin/nice"
chmod +x "$T/fakebin/nice"
sed -i '/TestBroken/d' "$R/godaemon/gate/gate_test.go"
out="$(NICE_LOG="$T/nice.log" PATH="$T/fakebin:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$PATH" "$M" --timeout 30 gate/strong.go 2>&1)" && rc=0 || rc=$?
if [ "$rc" = 0 ] && grep -q "^nice -n 19 " "$T/nice.log" 2>/dev/null; then ok "本機模式也用 nice 19"; else bad "local nice rc=$rc: $(cat "$T/nice.log" 2>/dev/null) $out"; fi

cat >"$R/scripts/go-remote.sh" <<'EOF'
#!/usr/bin/env bash
echo "job=${AGM_GO_REMOTE_JOB:-} args=$*"
EOF
chmod +x "$R/scripts/go-remote.sh"
out1="$(env -u AGM_GO_MUTATION_LOCAL "$M" gate/strong.go 2>/dev/null)"
out2="$(env -u AGM_GO_MUTATION_LOCAL "$M" gate/strong.go 2>/dev/null)"
j1="$(sed -n 's/^job=\([^ ]*\) .*/\1/p' <<<"$out1")"
j2="$(sed -n 's/^job=\([^ ]*\) .*/\1/p' <<<"$out2")"
if [[ "$j1" == mutation-* ]] && [ "$j1" != "$j2" ] && grep -q -- "--inner" <<<"$out1"; then ok "遠端每次用獨立的同步目錄（AGM_GO_REMOTE_JOB）"; else bad "remote job: $out1 / $out2"; fi

echo "${pass} passed, ${fail} failed"
[ "$fail" = 0 ]
