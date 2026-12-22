#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
tmp="$(mktemp -d "${TMPDIR:-/tmp}/am-go-merge.XXXXXX")"
trap '/bin/rm -rf "${tmp:?}"' EXIT
fail=0
unset -f ssh 2>/dev/null || true
bad() { printf 'FAIL: %s\n' "$*" >&2; fail=1; }
export GIT_CONFIG_GLOBAL=/dev/null GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.invalid GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.invalid

origin="$tmp/origin.git" repo="$tmp/repo" other="$tmp/other" remote="$tmp/remote" local_tmp="$tmp/local-tmp"
mkdir -p "$tmp/fake" "$remote/.local/go/bin" "$tmp/home" "$local_tmp"
cat >"$tmp/fake/ssh" <<EOF
#!/usr/bin/env bash
[ -z "\${FAKE_SSH_DOWN:-}" ] || exit 255
while [ "\$1" = -o ]; do shift 2; done
echo "\$1" >>"$tmp/ssh-hosts.log"
shift
if [ -n "\${FAKE_SSH_DROP:-}" ] && [ "\$*" != true ]; then exit 255; fi
cd "$remote"
exec env HOME="$remote" sh -c "\$*"
EOF
cat >"$remote/.local/go/bin/go" <<EOF
#!/usr/bin/env bash
echo "go \$*" >>"$tmp/calls.log"
case "\$*" in
    "list ./cmd/agents-managerd-go/") echo "example.com/main/cmd/agents-managerd-go" ;;
    "list ./...") printf '%s\n' "example.com/main/cmd/agents-managerd-go" "example.com/main/internal/a" ;;
    *"test -list"*) printf '%s\n' TestA TestB TestC TestD TestE ;;
esac
if [ -f "$tmp/failname" ]; then
    _failname="\$(cat "$tmp/failname")"
    case "\$*" in *"-run"*\$_failname*) echo "fake race failure" >&2; exit 1 ;; esac
fi
if [ "\$1" = test ]; then
    pwd -P >>"$tmp/dirs.log"
    pwd >>"$tmp/paths.log"
    [ ! -f "$tmp/barrier" ] || { touch "$tmp/barrier.\$\$"; for _ in \$(seq 100); do [ "\$(ls "$tmp"/barrier.* | wc -l)" -ge 2 ] && break; sleep 0.1; done; }
fi
[ ! -f "$tmp/race" ] || [ "\$1" != "\$(cat "$tmp/race-on" 2>/dev/null || echo test)" ] || bash "$tmp/race"
[ ! -e "broken-\$1" ] || { echo "\$1 broken" >&2; exit 1; }
EOF
printf '#!/bin/sh\necho "gofmt $*" >>"%s/calls.log"\nls unformatted.go 2>/dev/null || true\n' "$tmp" >"$remote/.local/go/bin/gofmt"
chmod +x "$tmp/fake/ssh" "$remote/.local/go/bin/go" "$remote/.local/go/bin/gofmt"

git init -q --bare -b main "$origin"
git init -q -b main "$repo"
mkdir -p "$repo/scripts" "$repo/docs" "$repo/web" "$repo/godaemon/contract/fixtures"
cp scripts/go-merge.sh scripts/race-shards.sh scripts/ci-changed-parts.sh scripts/ci-rules.tsv scripts/ci-rules-golden.tsv "$repo/scripts/"
printf '#!/bin/sh\n[ ! -f docs/rules-broken.md ]\n' >"$repo/scripts/ci-rules_test.sh"
printf '#!/bin/sh\ncat >>"%s/affected.log"\necho ./affected\n' "$tmp" >"$repo/scripts/check-go-affected.sh"
printf 'one\ntwo\nthree\n' >"$repo/godaemon/a.go"
printf '# Go\n\n| a |\n' >"$repo/docs/GO-DAEMON.md"
printf 'x\n' >"$repo/godaemon/contract/fixtures/p3_pending.tsv"
printf 'x\n' >"$repo/web/a.ts"
git -C "$repo" add -A
git -C "$repo" commit -qm init
git -C "$repo" remote add origin "$origin"
git -C "$repo" push -q origin main
git clone -q "$origin" "$other"

commit_on() {
    local dir="$1" branch="$2" script="$3"
    git -C "$dir" fetch -q origin
    git -C "$dir" checkout -q --detach "${4:-origin/main}"
    (cd "$dir" && eval "$script")
    git -C "$dir" add -A
    git -C "$dir" commit -qm "$branch"
    git -C "$dir" push -q origin "HEAD:refs/heads/$branch"
}
merge() {
    rc=0
    (cd "$repo" && env PATH="$tmp/fake:$PATH" HOME="$tmp/home" TMPDIR="$local_tmp" AGM_GO_REMOTE_ENV="$tmp/none.env" AGM_GO_REMOTE=u@h AGM_GO_REMOTE_SSH_OPTS='-o Foo=bar' "$@") >"$tmp/out" 2>"$tmp/err" || rc=$?
}
main_sha() { git -C "$origin" rev-parse main; }
on_main() { git -C "$origin" show "main:$1" 2>/dev/null; }
dump() { cat "$tmp/out" "$tmp/err" >&2; }
want_rc() { [ "$rc" = "$1" ] || { bad "$2：want exit $1 got $rc"; dump; }; }
unchanged() { [ "$(main_sha)" = "$1" ] || bad "$2：origin/main 不可以動"; }
clean() {
    [ "$(git -C "$repo" worktree list | wc -l)" = 1 ] || bad "$1：暫時 worktree 要收掉"
    [ -z "$(ls -A "$local_tmp")" ] || bad "$1：本機暫存目錄要刪掉"
    [ -z "$(find "$remote/agm-merge" -mindepth 1 -maxdepth 1 -name 'run.*' 2>/dev/null)" ] || bad "$1：遠端目錄要刪掉"
}
reset_logs() { rm -f "$tmp"/*.log "$tmp/race" "$tmp/barrier"*; }

base="$(main_sha)"
commit_on "$other" feat/a 'echo a >godaemon/new.go; echo y >>godaemon/contract/fixtures/p3_pending.tsv' "$base"
commit_on "$other" main 'echo m >godaemon/main.go'
before="$(main_sha)"
echo wip >"$repo/wip.txt"
tree_before="$(git -C "$repo" rev-parse HEAD main; git -C "$repo" status --porcelain)"
mkdir -p "$remote/agm-merge/run.stale" "$remote/agm-merge/run.fresh"
touch -t 202001010000 "$remote/agm-merge/run.stale"
merge bash scripts/go-merge.sh --main feat/a
want_rc 0 "一般合併"
[ "$(git -C "$origin" rev-parse main^)" = "$before" ] || bad "要接在最新主幹上面，不可蓋掉別人的 commit"
[ "$(on_main godaemon/new.go)" = a ] || bad "分支的改動要在主幹上"
grep -q "$(main_sha)" "$tmp/out" || bad "要印出推上去的 hash"
[ "$(head -3 "$tmp/calls.log")" = $'gofmt -l .\ngo build ./...\ngo vet ./...' ] || bad "Go 全套要依序跑完：$(cat "$tmp/calls.log")"
[ "$(grep -c -- '-run ' "$tmp/calls.log")" = 5 ] || bad "cmd/agents-managerd-go 要分 5 片：$(cat "$tmp/calls.log")"
grep '^go test -race' "$tmp/calls.log" | grep -v -- '-run ' | grep -q -- '-timeout 20m \(-p=16 \)\{0,1\}example.com/main/internal/a' || bad "其餘套件要帶 -timeout 20m 且不含主套件：$(cat "$tmp/calls.log")"
grep -q '/agm-merge/w/1\.d/godaemon$' "$tmp/paths.log" || bad "要在固定名額路徑下執行，Go 快取才用得到：$(cat "$tmp/paths.log")"
[ ! -e "$remote/agm-ci" ] || bad "不可用到 go-remote.sh 的目錄"
[ "$tree_before" = "$(git -C "$repo" rev-parse HEAD main; git -C "$repo" status --porcelain)" ] || bad "主樹的 HEAD、main 與工作樹不可以動"
[ ! -e "$remote/agm-merge/run.stale" ] || bad "超過 24 小時的殘留要清掉"
[ -d "$remote/agm-merge/run.fresh" ] || bad "別人正在用的目錄不可清"
rmdir "$remote/agm-merge/run.fresh"
clean "一般合併"

before="$(main_sha)"
merge bash scripts/go-merge.sh --main feat/a
want_rc 0 "重跑已合併的分支"
grep -q '已經在 origin/main' "$tmp/out" || bad "已合併要講清楚"
unchanged "$before" "重跑已合併的分支"

reset_logs
commit_on "$other" feat/conflict 'printf "one\nBRANCH\nthree\n" >godaemon/a.go'
commit_on "$other" main 'printf "one\nMAIN\nthree\n" >godaemon/a.go'
before="$(main_sha)"
merge bash scripts/go-merge.sh --main feat/conflict
want_rc 3 "衝突"
grep -qx godaemon/a.go "$tmp/err" || bad "衝突要列出檔案"
unchanged "$before" "衝突"
[ ! -e "$tmp/calls.log" ] || bad "衝突時不應跑檢查"
clean "衝突"

commit_on "$other" feat/union 'echo "| branch |" >>docs/GO-DAEMON.md; sed -i.bak "s#^\*|FULL.*#zz/branch|go|-|@default\n&#" scripts/ci-rules.tsv; rm scripts/*.bak'
commit_on "$other" main 'echo "| main |" >>docs/GO-DAEMON.md; sed -i.bak "s#^\*|FULL.*#zz/main|go|-|@default\n&#" scripts/ci-rules.tsv; rm scripts/*.bak'
merge bash scripts/go-merge.sh --main feat/union
want_rc 0 "兩個共用檔兩邊都留"
for want in '| branch |' '| main |'; do
    grep -qxF "$want" <<<"$(on_main docs/GO-DAEMON.md)" || bad "GO-DAEMON.md 少了 $want"
done
for want in zz/branch zz/main; do
    grep -qF "$want|go" <<<"$(on_main scripts/ci-rules.tsv)" || bad "ci-rules.tsv 少了 $want"
done

commit_on "$other" feat/clash 'sed -i.bak "s#^zz/main|go#zz/main|go,web#" scripts/ci-rules.tsv; rm scripts/*.bak'
commit_on "$other" main 'sed -i.bak "s#^zz/main|go#zz/main|go,ops#" scripts/ci-rules.tsv; rm scripts/*.bak'
before="$(main_sha)"
merge bash scripts/go-merge.sh --main feat/clash
want_rc 3 "ci-rules.tsv 同一樣式兩種內容"
grep -q zz/main "$tmp/err" || bad "要指出是哪個樣式"
unchanged "$before" "ci-rules.tsv 同一樣式兩種內容"

for step in build vet test; do
    reset_logs
    commit_on "$other" "feat/bad-$step" "touch godaemon/broken-$step; echo >>godaemon/broken-$step"
    merge bash scripts/go-merge.sh --main "feat/bad-$step"
    want_rc 4 "go $step 失敗"
    unchanged "$before" "go $step 失敗"
    clean "go $step 失敗"
done
reset_logs
commit_on "$other" feat/racefail 'echo f >godaemon/racefail.go'
printf 'TestC\n' >"$tmp/failname"
merge bash scripts/go-merge.sh --main feat/racefail
want_rc 4 "race 分片失敗"
unchanged "$before" "race 分片失敗"
grep -q 'cmd/agents-managerd-go shard' "$tmp/out" "$tmp/err" || bad "race 失敗要點名分片"
rm -f "$tmp/failname"
clean "race 分片失敗"

commit_on "$other" feat/bad-fmt 'echo x >godaemon/unformatted.go'
merge bash scripts/go-merge.sh --main feat/bad-fmt
want_rc 4 "未 gofmt"
commit_on "$other" feat/bad-rules 'echo x >docs/rules-broken.md'
merge bash scripts/go-merge.sh --main feat/bad-rules
want_rc 4 "ci-rules_test.sh 失敗"
unchanged "$before" "未 gofmt 或 ci-rules_test.sh 失敗"

for f in web/a.ts daemon/src/x.rs crates/x/src/lib.rs scripts/x.sh Cargo.toml; do
    reset_logs
    commit_on "$other" feat/mixed "mkdir -p \$(dirname $f); echo z >>$f; echo $f >godaemon/mixed.go" 2>/dev/null ||
        git -C "$other" push -qf origin HEAD:refs/heads/feat/mixed
    merge bash scripts/go-merge.sh --main feat/mixed
    want_rc 6 "改到 $f"
    grep -qx "$f" "$tmp/err" || bad "要列出 $f"
    grep -q 'scripts/check.sh changed' "$tmp/err" || bad "要講另外跑 scripts/check.sh changed"
    [ ! -e "$tmp/calls.log" ] || bad "拒絕時不應跑檢查"
    unchanged "$before" "改到 $f"
done
merge bash scripts/go-merge.sh --main --checked feat/mixed
want_rc 0 "--checked 放行"
grep -q '^go test' "$tmp/calls.log" || bad "--checked 仍要跑 Go 全套"

reset_logs
commit_on "$other" feat/race 'echo r >godaemon/race.go'
cat >"$tmp/race" <<EOF
rm "$tmp/race"
cd "$other" && git fetch -q origin && git checkout -q --detach origin/main && echo w >godaemon/winner.go && git add -A && git commit -qm winner && git push -q origin HEAD:main
EOF
merge bash scripts/go-merge.sh --main feat/race
want_rc 0 "撞到別人先推"
[ "$(on_main godaemon/race.go)$(on_main godaemon/winner.go)" = rw ] || bad "兩邊的 commit 都要在主幹上"
[ "$(grep '^go test' "$tmp/calls.log" | tail -1)" = 'go test -race -count=1 -timeout 20m ./affected' ] || bad "第二輪只跑受影響的套件：$(cat "$tmp/calls.log")"
[ "$(grep -c -- '-run ' "$tmp/calls.log")" = 5 ] || bad "第一輪 cmd/agents-managerd-go 要分 5 片：$(cat "$tmp/calls.log")"
[ "$(cat "$tmp/affected.log")" = godaemon/winner.go ] || bad "受影響的算法要以上一輪驗過的內容為準：$(cat "$tmp/affected.log")"
[ "$(sort -u "$tmp/dirs.log" | wc -l)" = 2 ] || bad "每一輪都要用新的遠端目錄"
clean "撞到別人先推"

reset_logs
commit_on "$other" feat/starve 'echo s >godaemon/starve.go'
cat >"$tmp/race" <<EOF
cd "$other" && git fetch -q origin && git checkout -q --detach origin/main && echo w >>godaemon/winner.go && git add -A && git commit -qm winner && git push -q origin HEAD:main
EOF
merge bash scripts/go-merge.sh --main feat/starve
want_rc 5 "一直被別人先推"
[ "$(grep -c '^gofmt' "$tmp/calls.log")" = 4 ] || bad "最多重接 3 次：$(cat "$tmp/calls.log")"
[ -z "$(on_main godaemon/starve.go)" ] || bad "放棄時不可推上去"

reset_logs
printf '#!/bin/sh\nexit 1\n' >"$origin/hooks/pre-receive"
chmod +x "$origin/hooks/pre-receive"
before="$(main_sha)"
merge bash scripts/go-merge.sh --main feat/starve
rm "$origin/hooks/pre-receive"
want_rc 5 "推送被拒"
[ "$(grep -c '^gofmt' "$tmp/calls.log")" = 1 ] || bad "主幹沒變的推送失敗不應重跑"
unchanged "$before" "推送被拒"

merge env FAKE_SSH_DOWN=1 bash scripts/go-merge.sh --main feat/starve
want_rc 75 "遠端連不上"
merge env FAKE_SSH_DROP=1 bash scripts/go-merge.sh --main feat/starve
want_rc 75 "遠端中途斷線"
merge env AGM_GO_REMOTE= bash scripts/go-merge.sh --main feat/starve
want_rc 2 "沒設定遠端"
merge bash scripts/go-merge.sh --main no/such-branch
want_rc 2 "分支不存在"
merge bash scripts/go-merge.sh main
want_rc 2 "不可合併 main 自己"
merge bash scripts/go-merge.sh --main main
want_rc 2 "--main 不可合併 main 自己"
merge bash scripts/go-merge.sh
want_rc 2 "沒給分支"
merge bash scripts/go-merge.sh --main
want_rc 2 "--main 沒給分支"
merge bash scripts/go-merge.sh --checked feat/starve
want_rc 2 "--checked 沒有搭配 --main"
merge bash scripts/go-merge.sh --main --stage feat/starve
want_rc 2 "--main 與 --stage 並用"
unchanged "$before" "遠端不可用或用法錯誤"
clean "遠端不可用或用法錯誤"
printf 'AGM_GO_REMOTE=cfg@host\n' >"$tmp/cfg.env"
reset_logs
merge env AGM_GO_REMOTE= AGM_GO_REMOTE_ENV="$tmp/cfg.env" bash scripts/go-merge.sh --main feat/starve
want_rc 0 "設定檔裡的遠端"
[ "$(sort -u "$tmp/ssh-hosts.log")" = cfg@host ] || bad "要連設定檔裡的主機"

reset_logs
commit_on "$other" feat/p1 'echo 1 >godaemon/p1.go'
commit_on "$other" feat/p2 'echo 2 >godaemon/p2.go'
touch "$tmp/barrier"
pids=()
for b in p1 p2; do
    (cd "$repo" && exec env PATH="$tmp/fake:$PATH" HOME="$tmp/home" TMPDIR="$local_tmp" AGM_GO_REMOTE_ENV="$tmp/none.env" AGM_GO_REMOTE=u@h bash scripts/go-merge.sh --main "feat/$b") >"$tmp/out.$b" 2>&1 &
    pids+=("$!")
done
for p in "${pids[@]}"; do
    wait "$p" || { bad "兩個人同時合併都要成功"; cat "$tmp/out.p1" "$tmp/out.p2" >&2; }
done
[ "$(on_main godaemon/p1.go)$(on_main godaemon/p2.go)" = 12 ] || bad "同時合併的兩個分支都要在主幹上"
[ "$(sort -u "$tmp/paths.log" | wc -l)" = 2 ] || bad "同時跑的兩份要用不同名額：$(cat "$tmp/paths.log")"
clean "兩個人同時合併"

stage_sha() { git -C "$origin" rev-parse "${1:-go/stage1}"; }
on_stage() { git -C "$origin" show "${2:-go/stage1}:$1" 2>/dev/null; }
reset_logs
before="$(main_sha)"
git -C "$origin" branch go/stage1 main
git -C "$origin" branch go/other main
commit_on "$other" s/a 'echo a >godaemon/stage.go; mkdir -p daemon/src; echo z >daemon/src/x.rs; echo x >docs/rules-broken.md; echo x >godaemon/broken-test' origin/go/stage1
commit_on "$other" go/stage1 'echo s >godaemon/stage-other.go' origin/go/stage1
stage_before="$(stage_sha)"
merge bash scripts/go-merge.sh s/a
want_rc 0 "不帶參數"
unchanged "$before" "不帶參數"
[ "$(git -C "$origin" rev-parse go/stage1^1)" = "$stage_before" ] || bad "不帶參數要接在最新 go/stage1 上面"
[ "$(git -C "$origin" rev-parse go/stage1^2)" = "$(git -C "$origin" rev-parse s/a)" ] || bad "不帶參數要把分支原樣併進去"
[ "$(on_stage godaemon/stage.go)$(on_stage godaemon/stage-other.go)" = as ] || bad "兩邊的改動都要在 go/stage1 上"
[ "$(cat "$tmp/calls.log")" = $'gofmt -l .\ngo build ./...' ] || bad "不帶參數只跑 gofmt 與 build：$(cat "$tmp/calls.log")"
merge bash scripts/go-merge.sh --stage s/a
want_rc 0 "--stage 重跑已合併的分支"
grep -q '已經在 origin/go/stage1' "$tmp/out" || bad "--stage 已合併要講清楚"
merge bash scripts/go-merge.sh --stage go/other s/a
want_rc 0 "--stage 指定基底"
[ "$(on_stage godaemon/stage.go go/other)" = a ] || bad "要推到指定的基底"

stage_before="$(stage_sha)"
commit_on "$other" s/conflict 'echo B >godaemon/stage.go' origin/go/stage1
commit_on "$other" go/stage1 'echo S >godaemon/stage.go' origin/go/stage1
stage_before="$(stage_sha)"
merge bash scripts/go-merge.sh s/conflict
want_rc 3 "不帶參數衝突"
grep -qx godaemon/stage.go "$tmp/err" || bad "--stage 衝突要列出檔案"
commit_on "$other" s/alias 'echo l >godaemon/alias.go' origin/go/stage1
merge bash scripts/go-merge.sh --stage s/alias
want_rc 0 "--stage 別名"
[ "$(on_stage godaemon/alias.go)" = l ] || bad "--stage 別名要照樣併進 go/stage1"
stage_before="$(stage_sha)"
commit_on "$other" s/broken 'echo x >godaemon/broken-build' origin/go/stage1
merge bash scripts/go-merge.sh --stage s/broken
want_rc 4 "--stage 編不過"
commit_on "$other" s/fmt 'echo x >godaemon/unformatted.go' origin/go/stage1
merge bash scripts/go-merge.sh --stage s/fmt
want_rc 4 "--stage 未 gofmt"
merge bash scripts/go-merge.sh --stage main s/a
want_rc 2 "--stage 不可推 main"
[ "$(stage_sha)" = "$stage_before" ] || bad "--stage 失敗時基底不可以動"

echo build >"$tmp/race-on"
commit_on "$other" s/race 'echo r >godaemon/s-race.go' origin/go/stage1
cat >"$tmp/race" <<EOF
echo x >>"$tmp/races.log"
[ "\$(wc -l <"$tmp/races.log")" -lt 5 ] || rm "$tmp/race"
cd "$other" && git fetch -q origin && git checkout -q --detach origin/go/stage1 && echo w >>godaemon/s-winner.go && git add -A && git commit -qm winner && git push -q origin HEAD:go/stage1
EOF
merge bash scripts/go-merge.sh s/race
want_rc 0 "--stage 撞推 5 次後成功"
[ "$(on_stage godaemon/s-race.go)" = r ] && [ "$(on_stage godaemon/s-winner.go | wc -l)" = 5 ] || bad "--stage 撞推後兩邊的 commit 都要在"
commit_on "$other" s/starve 'echo r >godaemon/s-starve.go' origin/go/stage1
rm -f "$tmp/calls.log"
cat >"$tmp/race" <<EOF
cd "$other" && git fetch -q origin && git checkout -q --detach origin/go/stage1 && echo w >>godaemon/s-winner.go && git add -A && git commit -qm winner && git push -q origin HEAD:go/stage1
EOF
merge bash scripts/go-merge.sh --stage s/starve
want_rc 5 "--stage 一直被別人先推"
[ "$(grep -c '^go build' "$tmp/calls.log")" = 6 ] || bad "--stage 最多重試 5 次：$(cat "$tmp/calls.log")"
unchanged "$before" "--stage"
clean "--stage"

if [ "$fail" = 0 ]; then echo "go-merge_test: ok"; fi
exit "$fail"
