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

worktree() {
    /bin/rm -rf "${REPO:?}"
    cp -R "$SRC" "$REPO"
}
normalize() { env PATH="${AM_CANARY_DIR:+$AM_CANARY_DIR:}$PATH" python3 -B "$HERE/go-test-mtimes.py" "$MOD"; }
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

GO_SCRIPTS_DIR="$TMP/nowhere"
check "normalize 失敗就改成不快取" "$(go_cache_prepare 2>/dev/null; echo "${CHECK_GO_UNCACHED:-0}")" 1

exit "$FAILED"
