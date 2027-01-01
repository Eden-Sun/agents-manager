#!/usr/bin/env bash
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
for d in "$HOME/.local/go/bin" "$HOME/go/bin"; do
    [ -d "$d" ] && PATH="$d:$PATH"
done
if ! command -v go >/dev/null 2>&1 || ! command -v python3 >/dev/null 2>&1; then
    echo "go-test-reuse: 略過（缺 go 或 python3）"
    exit 0
fi

TMP="$(mktemp -d "${TMPDIR:-/tmp}/go-test-reuse.XXXXXX")"
trap '/bin/rm -rf "${TMP:?}"' EXIT
export GOCACHE="$TMP/gocache" GOFLAGS="" GOPROXY=off GOTOOLCHAIN=local
unset CHECK_GO_UNCACHED

FAILED=0
check() {
    if [ "$2" = "$3" ]; then
        printf 'ok   - %s\n' "$1"
    else
        printf 'FAIL - %s（是 %s，預期 %s）\n' "$1" "$2" "$3"
        FAILED=1
    fi
}

SRC="$TMP/src"
REPO="$TMP/repo"
MOD="$REPO/godaemon"
put() { mkdir -p "$(dirname "$SRC/$1")"; printf '%s\n' "$2" >"$SRC/$1"; }
put godaemon/go.mod $'module example.com/x/godaemon\n\ngo 1.22'
put godaemon/dep/dep.go $'package dep\n\nconst N = 1'
put godaemon/data/testdata/in.txt aaaa
put godaemon/data/list/one one
put godaemon/data/emb.txt embedded
put godaemon/data/data.go $'package data\n\nimport _ "embed"\n\n//go:embed emb.txt\nvar E string'
put godaemon/data/data_test.go 'package data

import (
	"os"
	"testing"

	"example.com/x/godaemon/dep"
)

func TestData(t *testing.T) {
	os.ReadFile("testdata/in.txt")
	os.ReadDir("list")
	t.Log(E, dep.N)
}'
put scripts/run.sh 'echo one'
put godaemon/script/script_test.go 'package script

import (
	"os/exec"
	"testing"
)

func TestScript(t *testing.T) {
	if err := exec.Command("sh", "../../scripts/run.sh").Run(); err != nil {
		t.Fatal(err)
	}
}'
put godaemon/cmd/agents-managerd-go/main.go $'package main\n\nfunc main() {}'
put godaemon/cmd/agents-managerd-go/plain_test.go $'package main\n\nimport "testing"\n\nfunc TestPlain(t *testing.T) {}'
put godaemon/cmd/agents-managerd-go/outside_test.go $'package main\n\nimport "testing"\n\nfunc TestOutside(t *testing.T) {}'

GITREPO=0
worktree() {
    /bin/rm -rf "${REPO:?}"
    cp -R "$SRC" "$REPO"
    [ "$GITREPO" = 0 ] || git init -q "$REPO"
}
normalize() { env PATH="${AM_CANARY_DIR:+$AM_CANARY_DIR:}$PATH" python3 -B "$HERE/go-test-mtimes.py" "$MOD" "$TMP/manifest"; }
age() {
    python3 -B -c 'import os,sys
for top, dirs, files in os.walk(sys.argv[1], topdown=False):
    for n in files + [""]:
        os.utime(os.path.join(top, n), (1600000000, 1600000000))' "$MOD"
}
run() {
    local out
    out="$(cd "$MOD" && go test ./data 2>&1)" || { printf '%s\n' "$out" >&2; echo failed; return; }
    case "$out" in *"(cached)"*) echo cached ;; *) echo ran ;; esac
}

worktree; normalize
check "第一次要跑" "$(run)" ran
check "第二次快取" "$(run)" cached
sleep 1; worktree; normalize
check "另一個 worktree（同路徑、mtime 不同）用得到快取" "$(run)" cached
sleep 1; worktree; age; run >/dev/null; python3 -B -c 'import os,sys
os.utime(sys.argv[1], (1500000000, 1500000000))' "$MOD/data/testdata/in.txt"
check "沒有 normalize 時，mtime 不同就快取不到" "$(run)" ran

changed() {
    worktree; normalize; run >/dev/null
    check "$1：改之前是快取的" "$(run)" cached
    eval "$2"
    normalize
    check "$1：重跑" "$(run)" ran
}
changed "依賴的 .go 改了" 'printf "package dep\n\nconst N = 2\n" >"$MOD/dep/dep.go"'
changed "testdata 改了" 'echo bbbbbb >"$MOD/data/testdata/in.txt"'
changed "embed 的檔改了" 'echo other >"$MOD/data/emb.txt"'
changed "列目錄多了檔" 'echo two >"$MOD/data/list/two"'
changed "列目錄少了檔" '/bin/rm "$MOD/data/list/one"'

same_size_old_mtime() {
    python3 -B -c 'import os,sys
p = sys.argv[1]
st = os.stat(p)
open(p, "w").write("zzzz\n")
os.utime(p, ns=(st.st_atime_ns, st.st_mtime_ns))' "$MOD/data/testdata/in.txt"
}
changed "同大小且保留舊 mtime 的修改" same_size_old_mtime
worktree; normalize; run >/dev/null; same_size_old_mtime
check "沒有 normalize 時，同大小舊 mtime 的修改會假綠" "$(run)" cached

. "$HERE/race-shards.sh"
gorun() { (cd "$MOD" && "$@"); }
mkdir -p "$TMP/scripts"
GO_SCRIPTS_DIR="$REPO/scripts"
GO_UNCACHED_FILE="$TMP/scripts/go-uncached.txt"
split() {
    local out
    out="$(go_test_split gorun go test -- ./script 2>&1)" || { printf '%s\n' "$out" >&2; echo failed; return; }
    case "$out" in *"(cached)"*) echo cached ;; *) echo ran ;; esac
}
script_change() {
    worktree; normalize; split >/dev/null
    echo 'echo two' >"$REPO/scripts/run.sh"
    split
}
: >"$GO_UNCACHED_FILE"
check "沒列在清單：改了被子行程跑的腳本仍是快取（假綠）" "$(script_change)" cached
echo script >"$GO_UNCACHED_FILE"
check "列在清單：改了被子行程跑的腳本會重跑" "$(script_change)" ran
: >"$GO_UNCACHED_FILE"
worktree; normalize; split >/dev/null
check "CHECK_GO_UNCACHED=1 全部重跑" "$(CHECK_GO_UNCACHED=1; split)" ran

echo "cmd/agents-managerd-go outside_test.go" >"$GO_UNCACHED_FILE"
cmd_run() { go_cmd_split gorun go test -v -- "$1" 2>&1 | grep -cE "^ok .*\(cached\)" || true; }
cmd_seen() { go_cmd_split gorun go test -v -- "$1" 2>&1 | sed -n 's/^=== RUN *//p' | LC_ALL=C sort | tr '\n' ' '; }
worktree; normalize
check "cmd 全部：兩支都跑到" "$(cmd_seen "")" "TestOutside TestPlain "
check "cmd 全部：只有清單外的那份快取" "$(cmd_run "")" 1
check "cmd 指名：兩支都跑到" "$(cmd_seen "TestPlain|TestOutside")" "TestOutside TestPlain "
check "cmd 指名清單內的：不快取" "$(cmd_run TestOutside)" 0

mkdir -p "$SRC/scripts"
cp "$HERE/go-test-mtimes.py" "$SRC/scripts/"
GO_SCRIPTS_DIR="$REPO/scripts"
GO_SALT_FILE="$TMP/salt"
GO_UNCACHED_FILE="$TMP/scripts/go-uncached.txt"
echo script >"$GO_UNCACHED_FILE"
real_state="${AGM_GO_LOCAL_STATE:-$HOME/.cache/agents-manager/go-local}"
export AGM_GO_LOCAL_STATE="$TMP/state"
mkdir -p "$TMP/state" "$real_state/slots"
ln -s "$real_state/slots" "$TMP/state/slots"
if ! go_hiding_available; then
    echo "go-test-reuse: 略過需要本機沙箱的部分"
    exit "$FAILED"
fi
GITREPO=1
data="$MOD/data/testdata/in.txt"
during() {
    worktree
    (
        unset CHECK_GO_UNCACHED
        GO_TEST_TIMEOUT=20m GO_MANIFEST="" GO_MIRROR="" GO_FAIL_FLAG=""
        go_cache_prepare >/dev/null 2>&1
        eval "$1"
        go_cache_finish 0 >/dev/null 2>&1 && echo pass || echo fail
    )
}
check "跑的途中沒有改檔：過" "$(during true)" pass
check "跑的途中正常編輯：過" "$(during 'echo bbbb >"$data"')" pass
/bin/rm -f "$GO_SALT_FILE"
check "跑的途中換內容、放回舊 mtime：紅" "$(during same_size_old_mtime)" fail
check "缺 salt 檔寫的是非零值，紅了再換掉" "$([ "$(cat "$GO_SALT_FILE")" -gt 0 ] && echo yes)" yes
check "換掉後舊檔案用 mv 換回來：紅" "$(during 'mv "$data" "$TMP/bk"; echo good >"$data"; /bin/rm "$data"; mv "$TMP/bk" "$data"')" fail
check "跑的途中 cp -p 一個新檔：紅" "$(during 'cp -p "$data" "$data.new"')" fail
check "跑的途中 chmod +x：紅" "$(during 'chmod +x "$data"')" fail
check "跑的途中用另一個舊 mtime 的內容蓋掉：紅" "$(during 'echo cccc >"$data"; python3 -B -c "import os,sys; os.utime(sys.argv[1], (1000000000, 1000000000))" "$data"')" fail
check "清單（manifest）不見了：紅" "$(during '/bin/rm -f "$GO_MANIFEST"')" fail
check "清單（manifest）壞了：紅" "$(during 'echo x >"$GO_MANIFEST"')" fail

prepared() {
    (
        unset CHECK_GO_UNCACHED
        GO_TEST_TIMEOUT=20m GO_MANIFEST="" GO_MIRROR="" GO_FAIL_FLAG=""
        go_cache_prepare >/dev/null 2>&1
        echo "${CHECK_GO_UNCACHED:-0}"
        go_cache_finish 0 >/dev/null 2>&1
    )
}
worktree
check "好的清單：用快取" "$(prepared)" 0
for bad in "" "nowhere" "script extra_test.go" "data data.go" "script script_test.go more"; do
    echo "$bad" >"$GO_UNCACHED_FILE"
    check "清單是「${bad}」：不用快取" "$(prepared)" 1
done
/bin/rm -f "$GO_UNCACHED_FILE"
check "清單不見了：不用快取" "$(prepared)" 1
echo script >"$GO_UNCACHED_FILE"
check "repoguard 就算清單沒列也不快取" "$(go_uncached_package x/godaemon/internal/repoguard && echo yes || echo no)" yes
check "沒列的其他套件照常快取" "$(go_uncached_package x/godaemon/internal/data && echo yes || echo no)" no
echo x >"$GO_SALT_FILE"
check "salt 壞了：不用快取" "$(prepared)" 1
echo 5 >"$GO_SALT_FILE"
ln -s ../../scripts/run.sh "$MOD/data/link"
check "module 裡有 symlink：不用快取" "$(prepared)" 1
/bin/rm "$MOD/data/link"
check "拿掉 symlink：用快取" "$(prepared)" 0

salted() {
    (
        unset CHECK_GO_UNCACHED
        GO_TEST_TIMEOUT=20m GO_MANIFEST="" GO_MIRROR="" GO_FAIL_FLAG=""
        go_cache_prepare >/dev/null 2>&1
        gorun() { (cd "$MOD" && "$@"); }
        out="$(gorun go_cached go test -timeout "$GO_TEST_TIMEOUT" ./data 2>&1)" || { echo failed; return; }
        go_cache_finish 0 >/dev/null 2>&1
        case "$out" in *"(cached)"*) echo cached ;; *) echo ran ;; esac
    )
}
red() {
    (
        export CHECK_GO_UNCACHED="$1"
        GO_MANIFEST="" GO_MIRROR="" GO_CACHE_PREPARED=0 GO_FAIL_FLAG="$TMP/flag"
        printf '%s\n' "$2" >"$TMP/red.log"
        go_note_red "$TMP/red.log"
        go_cache_finish 1
        cat "$GO_SALT_FILE"
    )
}
echo 7 >"$GO_SALT_FILE"
check "用快取的那輪紅了不換 salt" "$(red 0 '--- FAIL: TestX (0.00s)')" 7
check "不快取的那輪只有靜態檢查或中斷：不換 salt" "$(red 1 'signal: interrupt')" 7
check "不快取的那輪 go test 紅了：換 salt" "$(red 1 '--- FAIL: TestX (0.00s)')" 8
worktree
salted >/dev/null
check "salt 之前：快取" "$(salted)" cached
red 1 '--- FAIL: TestX (0.00s)' >/dev/null
check "紅過之後舊的 pass 不再命中" "$(salted)" ran
echo 0 >"$GO_SALT_FILE"
salted >/dev/null
check "salt 0 不算數" "$(prepared)" 1
/bin/rm -f "$GO_SALT_FILE"
check "salt 檔刪掉後不會回到舊值" "$(salted)" ran
echo "cmd/agents-managerd-go" >"$GO_UNCACHED_FILE"
check "整個 cmd 套件一行：拒絕" "$(prepared)" 1
echo script >"$GO_UNCACHED_FILE"

two() {
    (
        unset CHECK_GO_UNCACHED
        GO_MANIFEST="" GO_MIRROR="" GO_FAIL_FLAG=""
        go_cache_prepare >/dev/null 2>&1
        (GO_MANIFEST="" GO_MIRROR="" GO_CACHE_PREPARED=0; go_cache_prepare >/dev/null 2>&1; echo "${CHECK_GO_UNCACHED:-0}")
        go_cache_finish 0 >/dev/null 2>&1
    )
}
worktree
check "同一 worktree 第二個檢查：不蓋 mtime、不用快取" "$(two)" 1
check "第一個結束後鎖就放掉" "$(prepared)" 0

put agm.py X
mkdir -p "$SRC/scripts"
mv "$SRC/agm.py" "$SRC/scripts/agm.py"
probe() {
    put "godaemon/internal/$1/p_test.go" "package p

import (
    \"testing\"
    $2
)

const script = \"grep -q X ../../../scripts/agm.py\"

$3

func TestProbe(t *testing.T) {
    if err := $4; err != nil {
        t.Fatal(err)
    }
}"
}
probe method 'exec "os/exec"' 'type s struct{}
func (s) Run() error { return exec.Command("sh", "-c", script).Run() }' 'new(s).Run()'
probe starter 'exec "os/exec"' 'type s struct{}
func run() error { return exec.Command("sh", "-c", script).Run() }
func (s) Run() error { return run() }' 'new(s).Run()'
probe funcvar 'exec "os/exec"' 'var run = func() error { return exec.Command("sh", "-c", script).Run() }' 'run()'
probe value 'exec "os/exec"' 'func run() error { start := exec.Command; return start("sh", "-c", script).Run() }' 'run()'
probe alias 'osx "os/exec"' '' 'osx.Command("sh", "-c", script).Run()'
probe literal 'exec "os/exec"' '' '(&exec.Cmd{Path: "/bin/sh", Args: []string{"sh", "-c", script}}).Run()'
sed -i.bak 's/\\"/"/g' "$SRC"/godaemon/internal/*/p_test.go && /bin/rm -f "$SRC"/godaemon/internal/*/p_test.go.bak
probes="method starter funcvar value alias literal"
probed() {
    (
        export CHECK_GO_UNCACHED="$1"
        [ "$1" = 1 ] || unset CHECK_GO_UNCACHED
        GO_MANIFEST="" GO_MIRROR="" GO_FAIL_FLAG="" GO_TEST_TIMEOUT=20m
        gorun() { (cd "$MOD" && "$@"); }
        go_cache_prepare >/dev/null 2>&1
        for p in $probes; do
            if go_test_retrying go_test_split gorun go test -- "./internal/$p" >"$TMP/probe.log" 2>&1; then echo "$p:green"; else echo "$p:red"; fi
        done
        go_cache_finish 0 >/dev/null 2>&1
    ) | tr '\n' ' '
}
worktree
check "沒遮蔽：六支讀 module 外的探針都是綠的" "$(probed 1)" "method:green starter:green funcvar:green value:green alias:green literal:green "
check "遮蔽下：六支都紅（重試也不能轉綠）" "$(probed 0)" "method:red starter:red funcvar:red value:red alias:red literal:red "

GO_SCRIPTS_DIR="$TMP/nowhere"
check "normalize 失敗就改成不快取" "$(go_cache_prepare 2>/dev/null; echo "${CHECK_GO_UNCACHED:-0}")" 1

exit "$FAILED"
