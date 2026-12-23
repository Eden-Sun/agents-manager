#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
ROOT="$(pwd)"
tmp="$(mktemp -d "${TMPDIR:-/tmp}/am-go-remote.XXXXXX")"
trap '/bin/rm -rf "$tmp"' EXIT
fail=0
unset -f ssh 2>/dev/null || true
bad() { printf 'FAIL: %s\n' "$*" >&2; fail=1; }

mkdir -p "$tmp/fake" "$tmp/remote" "$tmp/home"
cat >"$tmp/fake/ssh" <<EOF
#!/usr/bin/env bash
printf '%s\n' "\$*" >> "$tmp/ssh.log"
[ -z "\${FAKE_SSH_FAIL:-}" ] || { echo "ssh: connect to host: Connection timed out" >&2; exit 255; }
while [ "\$#" -gt 0 ]; do
    case "\$1" in
        -o) shift 2 ;;
        *) break ;;
    esac
done
shift
cd "$tmp/remote"
exec env HOME="$tmp/remote" bash -c "\$*"
EOF
chmod +x "$tmp/fake/ssh"
sysbin="$(dirname "$(command -v tar)")"

repo="$tmp/repo"
mkdir -p "$repo/scripts" "$repo/godaemon/assets" "$repo/docs"
cp scripts/go-remote.sh scripts/check.sh scripts/race-shards.sh "$repo/scripts/"
(
    cd "$repo"
    git init -q
    git config user.email t@example.invalid
    git config user.name t
    printf 'ignored.txt\n/godaemon/internal/webui/dist/*\n' >.gitignore
    printf 'package x\n' >godaemon/x.go
    printf 'tracked\n' >godaemon/tracked.txt
    printf 'gone\n' >godaemon/gone.txt
    printf 'png\n' >godaemon/assets/logo.png
    printf 'png\n' >docs/shot.png
    git add -A
    git commit -qm init
    printf 'dirty\n' >godaemon/tracked.txt
    rm godaemon/gone.txt
    printf 'new\n' >godaemon/untracked.txt
    printf 'secret\n' >ignored.txt
)

gr() {
    rc=0
    (cd "$repo" && env -u AGM_GO_REMOTE_SSH_OPTS PATH="$tmp/fake:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$sysbin:/usr/bin:/bin" HOME="$tmp/home" AM_AGENT_NAME="t/x" AGM_GO_REMOTE_ENV="$tmp/none.env" AGM_GO_REMOTE=u@h "$@") >"$tmp/out" 2>"$tmp/err" || rc=$?
}

mkdir -p "$tmp/remote/agm-ci/stale" "$tmp/remote/agm-ci/fresh"
touch -t "$(date -v-2d +%Y%m%d%H%M 2>/dev/null || date -d '2 days ago' +%Y%m%d%H%M)" "$tmp/remote/agm-ci/stale"
gr bash scripts/go-remote.sh sh -c 'pwd; cat tracked.txt; echo to-stderr >&2; exit 7'
[ "$rc" = 7 ] || bad "遠端指令的結束碼要原樣帶回，want 7 got $rc"
if command -v flock >/dev/null 2>&1; then
    grep -q 'agm-ci/w/1\.d/godaemon$' "$tmp/out" || bad "要在固定名額路徑 agm-ci/w/<k>.d/godaemon 下執行，Go 快取鍵才不隨工作樹變：$(cat "$tmp/out")"
    [ "$(readlink "$tmp/remote/agm-ci/w/1.d")" = "$(ls -d "$tmp"/remote/agm-ci/t_x-????????????)" ] || bad "名額路徑要指向這棵工作樹的同步目錄"
else
    grep -q 'agm-ci/t_x-[0-9a-f]\{12\}/godaemon$' "$tmp/out" || bad "沒有 flock 時應在同步目錄直接執行：$(cat "$tmp/out")"
fi
grep -qx dirty "$tmp/out" || bad "要送工作樹的未提交改動，不是 HEAD"
grep -qx to-stderr "$tmp/err" || bad "stderr 要原樣帶回"
d="$(ls -d "$tmp"/remote/agm-ci/t_x-????????????)"
[ -f "$d/godaemon/untracked.txt" ] || bad "未追蹤未忽略的檔要送"
[ -f "$d/godaemon/assets/logo.png" ] || bad "godaemon/ 內的媒體檔要送"
[ ! -e "$d/ignored.txt" ] || bad "被忽略的檔不送"
[ ! -e "$d/godaemon/gone.txt" ] || bad "已刪除的追蹤檔不送"
[ ! -e "$d/docs/shot.png" ] || bad "godaemon/ 以外的媒體檔不送"
[ ! -e "$tmp/remote/agm-ci/stale" ] || bad "超過 24 小時的 agm-ci 目錄要清掉"
[ -d "$tmp/remote/agm-ci/fresh" ] || bad "24 小時內的別人目錄不可清"
grep -q -- '-o BatchMode=yes -o ConnectTimeout=10' "$tmp/ssh.log" || bad "ssh 要帶 BatchMode 與 ConnectTimeout 10"

touch "$d/marker"
gr bash scripts/go-remote.sh --no-sync sh -c 'ls ../marker'
[ "$rc" = 0 ] || bad "--no-sync 要沿用上次同步的目錄，rc=$rc $(cat "$tmp/err")"
gr bash scripts/go-remote.sh sh -c 'test ! -e ../marker'
[ "$rc" = 0 ] || bad "同步前要先清掉舊目錄"
[ "$(ls -d "$tmp"/remote/agm-ci/t_x-???????????? | wc -l | tr -d '[:space:]')" = 1 ] || bad "同一棵工作樹要固定一個目錄"
if command -v flock >/dev/null 2>&1; then
    (cd "$tmp/remote/agm-ci/w" && exec 9>1.lock && flock -n 9 && cd "$repo" && env -u AGM_GO_REMOTE_SSH_OPTS PATH="$tmp/fake:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$sysbin:/usr/bin:/bin" HOME="$tmp/home" AM_AGENT_NAME="t/x" AGM_GO_REMOTE_ENV="$tmp/none.env" AGM_GO_REMOTE=u@h bash scripts/go-remote.sh --no-sync sh -c pwd) >"$tmp/out" 2>"$tmp/err" || bad "名額 1 被占用時要能執行：$(cat "$tmp/err")"
    grep -q 'agm-ci/w/2\.d/godaemon$' "$tmp/out" || bad "名額 1 被占用時要改用下一個名額：$(cat "$tmp/out")"
    cat >"$tmp/fake/fd9go" <<'EOF'
#!/usr/bin/env bash
exec 9>"$HOME/other.lock"
flock -n 9
flock -n "$HOME/agm-ci/w/1.lock" true && echo slot-released
flock -n "$(readlink "$HOME/agm-ci/w/1.d").lock" true && echo dir-released
echo ran
EOF
    chmod +x "$tmp/fake/fd9go"
    gr bash scripts/go-remote.sh --no-sync "$tmp/fake/fd9go"
    [ "$(cat "$tmp/out")" = ran ] || bad "指令自己用 fd 9（go-slot 包裝就是）時，名額鎖與目錄鎖都不可放掉：$(cat "$tmp/out" "$tmp/err")"

    touch "$d/running"
    mkfifo "$tmp/run.ready" "$tmp/run.release"
    exec 5<>"$tmp/run.ready" 6<>"$tmp/run.release"
    (gr bash scripts/go-remote.sh --no-sync bash -c 'ls ../running && printf "%s\n" ready >&5 && read -r -t 10 release <&6 && ls ../running'; cp "$tmp/out" "$tmp/out.run"; exit "$rc") &
    run_pid=$!
    read -r -t 10 ready <&5 || bad "執行中的指令應先拿到同步鎖並讀到檔案"
    env -u AGM_GO_REMOTE_SSH_OPTS PATH="$tmp/fake:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$sysbin:/usr/bin:/bin" HOME="$tmp/home" AM_AGENT_NAME="t/x" AGM_GO_REMOTE_ENV="$tmp/none.env" AGM_GO_REMOTE=u@h \
        AGM_GO_REMOTE_LOCK_WAIT=0 bash "$repo/scripts/go-remote.sh" --sync-only >/dev/null 2>"$tmp/err.sync" && bad "同一棵工作樹的指令還在跑時，同步不可換掉它的檔案"
    grep -q '等不到同步鎖' "$tmp/err.sync" || bad "等不到同步鎖要說明原因：$(cat "$tmp/err.sync")"
    printf '%s\n' release >&6
    env -u AGM_GO_REMOTE_SSH_OPTS PATH="$tmp/fake:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$sysbin:/usr/bin:/bin" HOME="$tmp/home" AM_AGENT_NAME="t/x" AGM_GO_REMOTE_ENV="$tmp/none.env" AGM_GO_REMOTE=u@h \
        bash "$repo/scripts/go-remote.sh" --sync-only || bad "指令跑完後，排隊的同步要成功"
    wait "$run_pid" || bad "併跑同步時，執行中的指令不可看到檔案消失"
    exec 5>&- 6>&-
    [ "$(wc -l <"$tmp/out.run" | tr -d '[:space:]')" = 2 ] || bad "執行中的指令前後要看到同一份檔案：$(cat "$tmp/out.run")"
    [ ! -e "$d/running" ] || bad "排隊的同步完成後要是新的一份"
    [ -d "$tmp/remote/agm-ci/w" ] || bad "固定名額目錄不可被 24 小時清理刪掉"
fi

web=godaemon/internal/webui/dist
mkdir -p "$tmp/remote/.local/go/bin" "$repo/$web/assets"
printf '#!/bin/sh\ntrue\n' >"$tmp/remote/.local/go/bin/go"
chmod +x "$tmp/remote/.local/go/bin/go"
gr bash scripts/go-remote.sh go build -o out ./cmd/agents-managerd-go
[ "$rc" = 0 ] || bad "沒有網頁檔時只警告、不擋編譯，rc=$rc"
grep -q '警告.*沒有 index.html' "$tmp/err" || bad "編 agents-managerd-go 而 dist 沒有 index.html 要警告：$(cat "$tmp/err")"
shell_builds=(
    'go build -ldflags "-X main.version=dev" ./cmd/agents-managerd-go'
    'go build ./cmd/agents-managerd-go >build.log 2>&1'
    'go test ./...; echo go build ./cmd/agents-managerd-go'
    'go test ./cmd/agents-managerd-go; echo go build agents-managerd-go'
    'go install ./...'
    'go run ./cmd/agents-managerd-go'
)
for c in "${shell_builds[@]}"; do
    gr bash scripts/go-remote.sh sh -c "$c"
    [ "$rc" = 0 ] || bad "sh -c 缺網頁檔時應保留成功狀態：${c}，rc=$rc"
    ! grep -q '警告' "$tmp/err" || bad "sh -c 缺網頁檔時不該警告：$c"
done
for flags in -ce -ec; do
    gr bash scripts/go-remote.sh bash "$flags" 'go build ./cmd/agents-managerd-go'
    [ "$rc" = 0 ] || bad "bash $flags 缺網頁檔時應保留成功狀態，rc=$rc"
    ! grep -q '警告' "$tmp/err" || bad "bash $flags 缺網頁檔時不該警告"
done
printf 'page\n' >"$repo/$web/index.html"
printf 'js\n' >"$repo/$web/assets/a b.js"
sent() {
    local what="$*"
    gr bash scripts/go-remote.sh "$@"
    [ "$rc" = 0 ] || bad "$what 執行失敗，rc=$rc"
    { [ "$(cat "$d/$web/index.html")" = page ] && [ "$(cat "$d/$web/assets/a b.js")" = js ]; } || bad "$what 要把被忽略的網頁檔一併送去"
    ! grep -q '警告' "$tmp/err" || bad "$what 有網頁檔時不該警告"
}
kept() {
    local what="$*"
    gr bash scripts/go-remote.sh "$@"
    [ "$rc" = 0 ] || bad "$what 執行失敗，rc=$rc"
    [ ! -e "$d/$web/index.html" ] || bad "$what 不產出 agents-managerd-go，不可多送網頁檔，免得測試多傳檔、快取鍵改變"
    ! grep -q '警告' "$tmp/err" || bad "$what 不產出 agents-managerd-go，不該警告"
}
mkdir -p "$repo/godaemon/cmd/agents-managerd-go"
printf 'package main\n' >"$repo/godaemon/cmd/agents-managerd-go/main.go"
sent go build -o out ./cmd/agents-managerd-go
sent env GOOS=darwin go build ./cmd/agents-managerd-go
sent go build -o out ./...
sent go build -tags x -o=bin/ ./cmd/...
sent go install ./...
sent go install ./cmd/...
sent go -C cmd/agents-managerd-go build .
sent go -C cmd/agents-managerd-go build
sent go build -C cmd -o x ./agents-managerd-go/../agents-managerd-go
sent go build github.com/Eden-Sun/agents-manager/godaemon/cmd/agents-managerd-go
sent go build -o x cmd/agents-managerd-go/main.go
sent go run ./cmd/agents-managerd-go --port 1
sent sh -c 'go vet ./... && go build -o "out" ./cmd/agents-managerd-go'
sent bash -c 'cd cmd && go build ./agents-managerd-go'
for c in "${shell_builds[@]}"; do
    sent sh -c "$c"
done
for flags in -ce -ec; do
    sent bash "$flags" 'go build ./cmd/agents-managerd-go'
done
kept go test ./...
kept go test -run 'go build agents-managerd-go' ./...
kept go vet ./cmd/agents-managerd-go
kept go build ./...
kept go build ./cmd/agents-managerd-go ./cmd/shadow-replay
kept go build -o bin/ ./internal/...
kept go build -o agents-managerd-go ./cmd/shadow-replay
kept go install ./cmd/shadow-replay
kept go run ./cmd/shadow-replay agents-managerd-go
kept go build -o /dev/null ./cmd/agents-managerd-go
kept go build -o=/dev/null ./cmd/agents-managerd-go
kept sh -c 'echo build'
kept sh -c 'go test ./...'
gr bash scripts/go-remote.sh --no-sync go build -o out ./cmd/agents-managerd-go
grep -q '警告.*沒有 index.html' "$tmp/err" || bad "--no-sync 沿用沒有網頁檔的目錄編執行檔時要警告"

mkdir -p "$tmp/badgit"
printf '#!/bin/sh\ncase " $* " in *" ls-files "*) printf "godaemon/x.go\\0"; exit 128 ;; esac\nexit 0\n' >"$tmp/badgit/git"
chmod +x "$tmp/badgit/git"
for c in "go version" "go build -o out ./cmd/agents-managerd-go"; do
    # shellcheck disable=SC2086
    gr sh -c 'PATH="$1:$PATH"; shift; exec "$@"' _ "$tmp/badgit" bash scripts/go-remote.sh $c
    [ "$rc" = 128 ] || bad "git ls-files 失敗（${c}）要當同步失敗，不可拿不完整的工作樹繼續，rc=$rc"
done

mkdir -p "$tmp/probe-bin"
ln -s "$BASH" "$tmp/probe-bin/bash"
for t in dirname env; do
    ln -s "$(command -v "$t")" "$tmp/probe-bin/$t"
done
gr env PATH="$tmp/fake:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$tmp/probe-bin" bash scripts/go-remote.sh --probe
[ "$rc" = 0 ] || bad "--probe 沒有 timeout 時仍可透過 SSH 探測，rc=${rc}：$(cat "$tmp/err")"

gr env FAKE_SSH_FAIL=1 bash scripts/go-remote.sh go version
[ "$rc" = 75 ] || bad "連不上要 exit 75，got $rc"
grep -q '連不上' "$tmp/err" || bad "連不上要說明原因"

gr env AGM_GO_REMOTE= bash scripts/go-remote.sh go version
[ "$rc" = 3 ] || bad "沒設定 AGM_GO_REMOTE 要 exit 3，got $rc"

printf "AGM_GO_REMOTE=cfg@host\nAGM_GO_REMOTE_SSH_OPTS='-o ControlPath=/x/cm'\n" >"$tmp/cfg.env"
: >"$tmp/ssh.log"
gr env AGM_GO_REMOTE= AGM_GO_REMOTE_ENV="$tmp/cfg.env" bash scripts/go-remote.sh --probe
[ "$rc" = 0 ] || bad "設定檔裡的 AGM_GO_REMOTE 要生效，rc=$rc"
grep -q -- '-o ControlPath=/x/cm cfg@host' "$tmp/ssh.log" || bad "設定檔裡的 ssh 參數與主機要帶上：$(cat "$tmp/ssh.log")"

mkdir -p "$tmp/remote/.local/go/bin"
for t in go staticcheck exhaustive; do
for t in staticcheck exhaustive; do
    printf '#!/bin/sh\necho "remote %s $*" >> "%s/calls.log"\n' "$t" "$tmp" >"$tmp/remote/.local/go/bin/$t"
    chmod +x "$tmp/remote/.local/go/bin/$t"
done
{
printf '%s\n' '#!/bin/sh'
printf '%s\n' "echo \"remote go \$*\" >> \"$tmp/calls.log\""
printf '%s\n' 'case "$*" in "list ./cmd/agents-managerd-go/") echo "github.com/Eden-Sun/agents-manager/godaemon/cmd/agents-managerd-go" ;; "list ./...") printf "%s\n" "github.com/Eden-Sun/agents-manager/godaemon/cmd/agents-managerd-go" "github.com/Eden-Sun/agents-manager/godaemon/internal/a" ;; *"test -list"*) printf "%s\n" TestA TestB TestC TestD TestE ;; esac'
} >"$tmp/remote/.local/go/bin/go"
chmod +x "$tmp/remote/.local/go/bin/go"
    chmod +x "$tmp/remote/.local/go/bin/$t"
done
for t in go gofmt; do
    printf '#!/bin/sh\necho "local %s $*" >> "%s/calls.log"\n' "$t" "$tmp" >"$tmp/fake/$t"
    chmod +x "$tmp/fake/$t"
done
{
printf '%s\n' '#!/bin/sh'
printf '%s\n' "echo \"local go \$*\" >> \"$tmp/calls.log\""
printf '%s\n' 'case "$*" in "list ./cmd/agents-managerd-go/") echo "github.com/Eden-Sun/agents-manager/godaemon/cmd/agents-managerd-go" ;; "list ./...") printf "%s\n" "github.com/Eden-Sun/agents-manager/godaemon/cmd/agents-managerd-go" "github.com/Eden-Sun/agents-manager/godaemon/internal/a" ;; *"test -list"*) printf "%s\n" TestA TestB TestC TestD TestE ;; esac'
} >"$tmp/fake/go"
chmod +x "$tmp/fake/go"
gr env CHECK_MAX_LOAD=0 CHECK_LOAD_TIMEOUT=1 bash scripts/check.sh go
[ "$rc" = 0 ] || { bad "遠端可用時 check.sh go 要成功，rc=$rc"; cat "$tmp/out" "$tmp/err" >&2; }
grep -q '走遠端建置機' "$tmp/out" || bad "走遠端要印一行說明"
grep -q '不等本機負載' "$tmp/out" || bad "走遠端時不跑本機負載閘"
grep -qx 'local gofmt -l .' "$tmp/calls.log" || bad "gofmt 留在本機"
for want in 'remote go vet ./...' 'remote staticcheck ./...' 'remote exhaustive ./...' 'remote go build ./...' 'remote go install honnef.co/go/tools/cmd/staticcheck@v0.8.2' 'remote go install github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0'; do
    grep -qxF "$want" "$tmp/calls.log" || bad "遠端要跑：$want"
done
[ "$(grep -c '^remote go build' "$tmp/calls.log")" = 3 ] || bad "三平台 build 都要走遠端"
[ "$(grep -c '^remote go test.*-run ' "$tmp/calls.log")" = 5 ] || bad "遠端 cmd/agents-managerd-go 要分 5 片：$(grep '^remote go test' "$tmp/calls.log")"
grep '^remote go test -race' "$tmp/calls.log" | grep -v -- '-run ' | grep -q -- '-timeout 20m' || bad "遠端其餘套件要帶 -timeout 20m"
grep '^remote go test -race' "$tmp/calls.log" | grep -v -- '-run ' | grep -q '/cmd/agents-managerd-go' && bad "遠端其餘套件不可含 cmd/agents-managerd-go"
if grep -q '^local go \(vet\|build\|test\)' "$tmp/calls.log"; then bad "走遠端時本機不應再跑 vet／build／test"; fi

rm -f "$tmp/calls.log"
for t in staticcheck exhaustive; do
    printf '#!/bin/sh\necho "local %s $*" >> "%s/calls.log"\n' "$t" "$tmp" >"$tmp/fake/$t"
    chmod +x "$tmp/fake/$t"
done
gr env FAKE_SSH_FAIL=1 bash scripts/check.sh go
[ "$rc" = 0 ] || { bad "連不上時要退回本機並成功，rc=$rc"; cat "$tmp/out" "$tmp/err" >&2; }
grep -q '退回本機' "$tmp/out" || bad "連不上要印一行退回本機的說明"
[ "$(grep -c '^local go test.*-run ' "$tmp/calls.log")" = 5 ] || bad "退回本機 cmd/agents-managerd-go 要分 5 片：$(grep '^local go test' "$tmp/calls.log")"
grep '^local go test -race' "$tmp/calls.log" | grep -v -- '-run ' | grep -qx 'local go test -race -count=1 -timeout 20m \(-p=16 \)\{0,1\}github.com/Eden-Sun/agents-manager/godaemon/internal/a' || bad "退回本機其餘套件要跑 go test（不含主套件）"
if grep -q '^remote' "$tmp/calls.log"; then bad "連不上時不應碰遠端"; fi

if [ "$fail" = 0 ]; then echo "go-remote_test: ok"; fi
exit "$fail"
