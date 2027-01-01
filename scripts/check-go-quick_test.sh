#!/usr/bin/env bash
set -euo pipefail
unset CHECK_GO_UNCACHED
cd "$(dirname "$0")/.."
ROOT="$(pwd)"
tmp="$(mktemp -d "${TMPDIR:-/tmp}/am-check-go-quick.XXXXXX")"
trap '/bin/rm -rf "$tmp"' EXIT
fail=0

ok() { printf 'ok   - %s\n' "$1"; }
bad() { printf 'FAIL - %s\n' "$1" >&2; fail=1; }

assert_fallback() {
    local file="$1" want="$2" out
    out="$(printf '%s\n' "$file" | bash "$ROOT/scripts/check-go-quick.sh")"
    case "$out" in
        "FALLBACK ${want}"*) ok "fallback: ${file} -> ${out}" ;;
        *) bad "expected FALLBACK ${want} for ${file}, got: ${out}" ;;
    esac
}

assert_fallback "godaemon/internal/schemaguard/migrate.go" "schemaguard"
assert_fallback "godaemon/internal/auth/policy.go" "auth/policy"
assert_fallback "godaemon/internal/auth/policy_table.go" "auth/policy"
assert_fallback "godaemon/internal/db/db.go" "db"
assert_fallback "godaemon/internal/ports/ports.go" "ports"
assert_fallback "godaemon/go.mod" "go.mod"
assert_fallback "godaemon/go.sum" "go.sum"
assert_fallback "godaemon/contract/fixtures/role_matrix.json" "unmapped file"
assert_fallback "godaemon/internal/gone/gone.go" "unmapped file"
assert_fallback "docs/openapi/spec.yaml" "docs/openapi/spec.yaml"

out_quota="$(printf 'godaemon/internal/quota/store.go\n' | bash "$ROOT/scripts/check-go-quick.sh")"
if grep -qx 'RACE github.com/Eden-Sun/agents-manager/godaemon/internal/quota' <<<"$out_quota" \
    && grep -qx 'RACE github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota' <<<"$out_quota" \
    && ! grep -q 'RACE .*/cmd/agents-managerd-go$' <<<"$out_quota" \
    && grep -q '^CMD_RUN ' <<<"$out_quota" \
    && ! grep -q '^FALLBACK ' <<<"$out_quota"; then
    ok "quota: direct importers get RACE, cmd gets filtered CMD_RUN without RACE"
else
    bad "quota plan unexpected: ${out_quota}"
fi

out_changelog="$(printf 'godaemon/internal/changelog/changelog.go\n' | bash "$ROOT/scripts/check-go-quick.sh")"
if grep -qx 'RACE github.com/Eden-Sun/agents-manager/godaemon/internal/changelog' <<<"$out_changelog" \
    && grep -qx 'RACE github.com/Eden-Sun/agents-manager/godaemon/internal/api/updatesread' <<<"$out_changelog" \
    && grep -q '^CMD_RUN TestShadowChangelogUsesOnlyTheDenyPortForTheFeedAndFallback$' <<<"$out_changelog"; then
    ok "changelog: direct importers + matching cmd test"
else
    bad "changelog plan unexpected: ${out_changelog}"
fi

out_cmd_test="$(printf 'godaemon/cmd/agents-managerd-go/bot_open_routes_test.go\n' | bash "$ROOT/scripts/check-go-quick.sh")"
if ! grep -q '^RACE ' <<<"$out_cmd_test" && grep -q '^CMD_RUN ' <<<"$out_cmd_test"; then
    ok "cmd *_test.go only: no RACE packages, targeted CMD_RUN"
else
    bad "cmd test file plan unexpected: ${out_cmd_test}"
fi

out_cmd_main="$(printf 'godaemon/cmd/agents-managerd-go/main.go\n' | bash "$ROOT/scripts/check-go-quick.sh")"
if [ "$out_cmd_main" = "CMD_ALL" ]; then
    ok "cmd main.go: CMD_ALL (no specific test stem)"
else
    bad "cmd main.go expected CMD_ALL, got: ${out_cmd_main}"
fi

out_leaf="$(printf 'godaemon/internal/fsbound/fsbound.go\n' | bash "$ROOT/scripts/check-go-quick.sh")"
if grep -qx 'RACE github.com/Eden-Sun/agents-manager/godaemon/internal/fsbound' <<<"$out_leaf" \
    && ! grep -q '^FALLBACK ' <<<"$out_leaf"; then
    ok "leaf package: RACE without fallback"
else
    bad "leaf package plan unexpected: ${out_leaf}"
fi

m=github.com/Eden-Sun/agents-manager/godaemon
repo="$tmp/repo"
mkdir -p "$repo/godaemon/internal/leaf" "$repo/godaemon/internal/quota" "$repo/godaemon/internal/schemaguard" "$repo/godaemon/internal/guarded" "$repo/scripts"
git -C "$repo" init -q
git -C "$repo" config user.email test@example.com
git -C "$repo" config user.name test
cp "$ROOT/scripts/check.sh" "$ROOT/scripts/race-shards.sh" "$ROOT/scripts/check-go-affected.sh" \
   "$ROOT/scripts/check-go-quick.sh" "$ROOT/scripts/ci-changed-parts.sh" "$ROOT/scripts/ci-rules.tsv" \
   "$ROOT/scripts/check-go-ci-plan.sh" "$ROOT/scripts/go-cross-reads.tsv" "$repo/scripts/"
cp "$ROOT/scripts/go-test-mtimes.py" "$repo/scripts/"
cp "$ROOT/scripts/check-stats.sh" "$repo/scripts/"
printf '#!/bin/sh\necho waited >>"%s/load.log"\n' "$tmp" >"$repo/scripts/wait-load.sh"
printf '#!/bin/sh\necho "reuse $*" >> "%s/calls.log"\n' "$tmp" >"$repo/scripts/go-test-reuse_test.sh"
chmod +x "$repo/scripts/go-test-reuse_test.sh"
echo internal/leaf >"$repo/scripts/go-uncached.txt"
printf 'internal/quota\ninternal/guarded\ncmd/agents-managerd-go/wire_test.go\n' >"$repo/scripts/ci-go-guards.txt"
cp "$ROOT/godaemon/go.mod" "$repo/godaemon/go.mod"
mkdir -p "$repo/godaemon/cmd"
cp -R "$ROOT/godaemon/cmd/agents-managerd-go" "$repo/godaemon/cmd/agents-managerd-go"
printf 'package quota\n' >"$repo/godaemon/internal/quota/q.go"
printf 'package schemaguard\n' >"$repo/godaemon/internal/schemaguard/s.go"
printf 'package guarded\n' >"$repo/godaemon/internal/guarded/g.go"
printf 'package leaf\n' >"$repo/godaemon/internal/leaf/l.go"
git -C "$repo" add -A
git -C "$repo" commit -q -m init

sysbin="$tmp/sys"
mkdir -p "$sysbin" "$tmp/fake" "$tmp/home"
for d in /bin "$(dirname "$(command -v dirname)")"; do
    for f in "$d"/*; do
        case "${f##*/}" in go|gofmt|staticcheck|exhaustive) continue ;; esac
        if [ -f "$f" ] && [ -x "$f" ]; then ln -sf "$f" "$sysbin/${f##*/}"; fi
    done
done
for t in gofmt staticcheck exhaustive; do
    printf '#!/bin/sh\necho "%s $*" >> "%s/calls.log"\n' "$t" "$tmp" >"$tmp/fake/$t"
    chmod +x "$tmp/fake/$t"
done
mkdir -p "$tmp/home/.config/agents-manager" "$tmp/home/.cache/agents-manager/go-local"
echo 1 >"$tmp/home/.cache/agents-manager/go-local/test-salt"
for t in "$tmp/home/.config/agents-manager/go-shim-local.sh" "$tmp/fake/bwrap"; do
    printf '#!/bin/sh\nexit 0\n' >"$t"
    chmod +x "$t"
done
cat >"$tmp/fake/go" <<EOF
#!/usr/bin/env bash
: AGM_GO_SHIM_LOCAL
echo "go GOMAXPROCS=\${GOMAXPROCS:-} \$*" >> "$tmp/calls.log"
if [ "\$1" = list ] && [[ " \$* " == *" -json "* ]]; then
    printf '{"ImportPath":"$m/internal/quota","Dir":"%s/godaemon/internal/quota","Imports":[]}\n' "$repo"
    printf '{"ImportPath":"$m/internal/direct","Dir":"%s/godaemon/internal/direct","Imports":["$m/internal/quota"]}\n' "$repo"
    printf '{"ImportPath":"$m/internal/guarded","Dir":"%s/godaemon/internal/guarded","Imports":[]}\n' "$repo"
    printf '{"ImportPath":"$m/internal/schemaguard","Dir":"%s/godaemon/internal/schemaguard","Imports":[]}\n' "$repo"
    printf '{"ImportPath":"$m/internal/leaf","Dir":"%s/godaemon/internal/leaf","Imports":[]}\n' "$repo"
    printf '{"ImportPath":"$m/internal/twohop","Dir":"%s/godaemon/internal/twohop","Imports":["$m/internal/direct"]}\n' "$repo"
    printf '{"ImportPath":"$m/cmd/agents-managerd-go","Dir":"%s/godaemon/cmd/agents-managerd-go","Imports":["$m/internal/quota"]}\n' "$repo"
    exit 0
fi
if [ "\$1" = list ]; then
    printf '$m/internal/quota\n$m/internal/direct\n$m/internal/twohop\n$m/cmd/agents-managerd-go\n'
    exit 0
fi
case "\$*" in
    *"test -list"*) printf 'TestA\nTestB\nTestC\nTestD\nTestE\n' ;;
    test\ *) printf 'ok  \\tx/one\\t(cached)\\nok  \\tx/two\\t0.1s\\n' ;;
esac
EOF
chmod +x "$tmp/fake/go"

printf '\n' >>"$repo/godaemon/internal/quota/q.go"
rc=0
env PATH="$tmp/fake:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$sysbin" HOME="$tmp/home" bash "$repo/scripts/check.sh" quick HEAD >"$tmp/quick.out" 2>&1 || rc=$?
if [ "$rc" = 0 ] \
    && grep -q "go GOMAXPROCS=4 test -race -timeout 1200s1ms[0-9]*ns -p=4 -parallel=8 $m/internal/direct $m/internal/guarded $m/internal/quota\$" "$tmp/calls.log" \
    && ! grep -q 'internal/twohop' "$tmp/calls.log" \
    && grep -q 'go GOMAXPROCS=4 test -timeout 1200s1ms[0-9]*ns -p=4 -parallel=8 -run ' "$tmp/calls.log" \
    && ! grep -q 'test -race.*agents-managerd-go' "$tmp/calls.log"; then
    ok "check.sh quick: runs direct+self with -race (4 cores), skips 2-hop, runs cmd without -race"
else
    bad "check.sh quick calls unexpected (rc=${rc}): $(cat "$tmp/calls.log") / $(cat "$tmp/quick.out")"
fi

rm "$tmp/calls.log"

guard_test="$(sed -nE 's/^func (Test[A-Za-z0-9_]*)\(.*/\1/p' "$ROOT/godaemon/cmd/agents-managerd-go/wire_test.go" | head -1)"
quick_run() {
    rm -f "$tmp/calls.log"
    rc=0
    env PATH="$tmp/fake:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$sysbin" HOME="$tmp/home" bash "$repo/scripts/check.sh" "$1" HEAD >"$tmp/g.out" 2>&1 || rc=$?
}
guards_once() {
    [ "$rc" = 0 ] && [ "$(grep -c -- "test -race.* $m/internal/guarded" "$tmp/calls.log")" = 1 ] &&
        [ -z "$(grep -- 'test -race' "$tmp/calls.log" | grep -v -- '-run ' | tr ' ' '\n' | grep / | sort | uniq -d)" ]
}
for mode in quick changed; do
    for pkg in quota leaf; do
        git -C "$repo" checkout -q -- godaemon
        printf '\n' >>"$(ls "$repo/godaemon/internal/$pkg"/*.go)"
        quick_run "$mode"
        if [ "$mode-$pkg" = changed-quota ]; then
            cmd_ran="$(grep -c -- 'test -race.*-run ' "$tmp/calls.log")"
            want=5
        else
            cmd_ran="$(grep -v -- -race "$tmp/calls.log" | grep -c -- "-run .*[(|]${guard_test}[|)]")"
            want=1
        fi
        if guards_once && [ "$cmd_ran" = "$want" ]; then
            ok "check.sh ${mode} (${pkg} changed): guards are in the plan, nothing twice"
        else
            bad "check.sh ${mode} ${pkg} guards (rc=${rc}): $(cat "$tmp/calls.log") / $(cat "$tmp/g.out")"
        fi
    done
done
cp "$tmp/fake/go" "$tmp/fake/go.quick"
for guard_rc in 0 1; do
    cp "$tmp/fake/go.quick" "$tmp/fake/go"
    printf 'case "$*" in *-race*) ;; *"-run "*) sleep 1; echo guard-job-%s; exit %s ;; esac\n' "$guard_rc" "$guard_rc" >>"$tmp/fake/go"
    git -C "$repo" checkout -q -- godaemon
    printf '\n' >>"$repo/godaemon/internal/leaf/l.go"
    quick_run changed
    if [ "$((rc != 0))" = "$guard_rc" ] && grep -q "^guard-job-$guard_rc\$" "$tmp/g.out"; then
        ok "check.sh changed: waits for the slower guard job (guard rc=$guard_rc)"
    else
        bad "check.sh changed slow guard job $guard_rc (rc=${rc}): $(cat "$tmp/g.out")"
    fi
done
cp "$tmp/fake/go.quick" "$tmp/fake/go"
cp "$repo/scripts/ci-go-guards.txt" "$tmp/guards.keep"
for broken in 'internal/nowhere' 'cmd/agents-managerd-go/nowhere_test.go' '' absent; do
    case "$broken" in
        absent) rm "$repo/scripts/ci-go-guards.txt" ;;
        '') : >"$repo/scripts/ci-go-guards.txt" ;;
        *) printf '%s' "$broken" >"$repo/scripts/ci-go-guards.txt" ;;
    esac
    for mode in quick changed; do
        quick_run "$mode"
        if [ "$rc" != 0 ] && grep -q '拒絕放行' "$tmp/g.out" && ! grep -q '^go .* test ' "$tmp/calls.log" 2>/dev/null; then
            ok "check.sh ${mode}: bad guard list '${broken:-empty}' is red"
        else
            bad "check.sh ${mode} with guard list '${broken:-empty}' (rc=${rc}): $(cat "$tmp/g.out")"
        fi
    done
    cp "$tmp/guards.keep" "$repo/scripts/ci-go-guards.txt"
done
git -C "$repo" checkout -q -- godaemon
printf '#!/bin/sh\nexit 0\n' >"$tmp/fake/bun"
printf '#!/bin/sh\nexit 0\n' >"$tmp/fake/bunx"
chmod +x "$tmp/fake/bun" "$tmp/fake/bunx"
printf '#!/bin/sh\nexit 0\n' >"$repo/scripts/web-test-shards.sh"
git -C "$repo" add scripts/web-test-shards.sh
git -C "$repo" commit -q -m shards
for changed_file in docs/x.md web/src/x.ts; do
    mkdir -p "$repo/$(dirname "$changed_file")"
    echo x >"$repo/$changed_file"
    for mode in quick changed; do
        quick_run "$mode"
        if [ "$rc" = 0 ] && ! grep -q '^go ' "$tmp/calls.log" 2>/dev/null; then
            ok "check.sh ${mode}: ${changed_file} runs no guards"
        else
            bad "check.sh ${mode} ${changed_file} (rc=${rc}): $(cat "$tmp/g.out")"
        fi
    done
    rm "$repo/$changed_file"
done
printf '\n' >>"$repo/godaemon/internal/schemaguard/s.go"
rm -f "$tmp/calls.log"
rc=0
env PATH="$tmp/fake:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$sysbin" HOME="$tmp/home" bash "$repo/scripts/check.sh" quick HEAD >"$tmp/fb.out" 2>&1 || rc=$?
if [ "$rc" = 0 ] \
    && grep -q '退回 changed 檢查' "$tmp/fb.out" \
    && grep -q "test -race.* $m/internal/schemaguard" "$tmp/calls.log"; then
    ok "check.sh quick fallback: schemaguard falls back to changed"
else
    bad "check.sh quick fallback unexpected (rc=${rc}): $(cat "$tmp/fb.out") / $(cat "$tmp/calls.log")"
fi

stats="$tmp/home/.cache/agents-manager/check-stats.jsonl"
logged() {
    git -C "$repo" checkout -q -- godaemon
    printf '\n' >>"$(ls "$repo/godaemon/internal/$1"/*.go)"
    rm -f "$tmp/load.log" "$tmp/calls.log"
    rc=0
    env -u CHECK_STATS_NESTED PATH="$tmp/fake:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$sysbin" HOME="$tmp/home" CHECK_MAX_LOAD=16 "${@:2}" bash "$repo/scripts/check.sh" quick HEAD >"$tmp/s.out" 2>&1 || rc=$?
}
rm -f "$stats"
logged leaf
[ "$rc" = 0 ] && [ ! -e "$tmp/load.log" ] && grep -q '不等負載閘' "$tmp/s.out" &&
    ok "check.sh quick: a tiny change does not wait for load" || bad "tiny quick (rc=${rc}): $(cat "$tmp/s.out")"
grep -qx '==> go: go vet ./...' "$tmp/s.out" && grep -qE '^<== [0-9]+ 秒（[0-9:]+ 開始）：go \(quick\)' "$tmp/s.out" && grep -qE '^<== [0-9]+ 秒（[0-9:]+ 開始）：go: go vet' "$tmp/s.out" &&
    ok "check.sh: steps carry a start time and their seconds" || bad "step times: $(cat "$tmp/s.out")"
line="$(tail -1 "$tmp/s.out")"
grep -qE '^go: reused [1-9][0-9]* of [1-9][0-9]* package results$' "$tmp/s.out" &&
    grep -qE '^check-stats: \{"time":"[^"]+","mode":"quick","branch":"[0-9a-f]{8}","queue_s":[0-9]+,"load_s":[0-9]+,"run_s":[0-9]+,"packages":"[0-9]+","reused":[1-9][0-9]*,"results":[1-9][0-9]*,"reuse_off":false,"exit":0\}$' <<<"$line" &&
    [ "check-stats: $(cat "$stats")" = "$line" ] &&
    ok "check.sh: reused share, then one stats line, also in the file" || bad "stats: $(cat "$tmp/s.out") / $(cat "$stats" 2>&1)"
logged quota
[ "$rc" = 0 ] && [ -e "$tmp/load.log" ] &&
    ok "check.sh quick: a change that reaches cmd waits for load" || bad "cmd quick did not wait (rc=${rc}): $(cat "$tmp/s.out")"
logged schemaguard
[ -e "$tmp/load.log" ] && ok "check.sh quick: a fall-back waits for load" || bad "fall-back did not wait: $(cat "$tmp/s.out")"
logged leaf CHECK_GO_UNCACHED=1
grep -q '^go: reuse off: CHECK_GO_UNCACHED=1$' "$tmp/s.out" && tail -1 "$tmp/s.out" | grep -q '"reuse_off":true' &&
    ok "check.sh: says when reuse was off and why" || bad "reuse off: $(cat "$tmp/s.out")"
logged leaf AM_CHECK_STATS_FILE=/dev/null/no/stats
[ "$rc" = 0 ] && ok "check.sh: a stats file that cannot be written changes nothing" || bad "unwritable stats (rc=${rc}): $(cat "$tmp/s.out")"
eval "$(sed -n '/^quick_is_tiny()/,/^}/p' "$repo/scripts/check.sh")"
tiny() { quick_is_tiny "$(printf "$1")" "$(printf "$2")" && echo tiny || echo waits; }
[ "$(tiny 'RACE a\nRACE b\nRACE c' go) $(tiny 'RACE a\nRACE b\nRACE c\nRACE d' go) $(tiny CMD_ALL go) $(tiny 'CMD_RUN TestX' go) $(tiny 'RACE a' 'go\nops') $(tiny 'RACE a' 'go\nweb')" = "tiny waits waits waits waits waits" ] &&
    ok "quick_is_tiny: at most 3 packages, no cmd, no ops or web" || bad "quick_is_tiny table"
git -C "$repo" checkout -q -- godaemon

exit_of() {
    local got=0
    env PATH="$tmp/fake:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$sysbin" "$@" 2>/dev/null || got=$?
    echo "$got"
}
[ "$(exit_of HOME="$tmp/home" bash -c "bash '$repo/scripts/check.sh' no-such-mode >/dev/full") $(exit_of HOME="$tmp/home" bash -c "bash '$repo/scripts/check.sh' no-such-mode >&-") $(exit_of HOME=/dev/null/home bash -c "bash '$repo/scripts/check.sh' no-such-mode >/dev/null")" = "2 2 2" ] &&
    ok "check.sh: a full or closed stdout and an unwritable home keep the exit code" || bad "exit code changed by logging"
rc=0
bash -c 'set -euo pipefail
    eval "$(sed -n "/^step_end() {/,/^}/p;/^on_exit() {/,/^}/p" "$1")"
    CANARY_DIR="" DISK_LOW_KB=0 ROOT=/ STEP_NAME=x STEP_AT=0 STEP_CLOCK=0
    go_cache_finish() { : >"$marker"; }
    stats_finish() { printf "line\n"; }
    marker="$2"
    trap on_exit EXIT
    exit 3' _ "$repo/scripts/check.sh" "$tmp/cleaned" >/dev/full 2>&1 || rc=$?
[ "$rc" = 3 ] && [ -e "$tmp/cleaned" ] &&
    ok "check.sh on_exit: cleans up and keeps the exit code when printing fails" || bad "on_exit with a full log: rc=$rc cleaned=$([ -e "$tmp/cleaned" ] && echo yes || echo no)"
[ "$(env PATH="$tmp/fake:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$sysbin" HOME="$tmp/home" bash -c 'bash -c "sleep 1; exec bash \"\$0\" no-such-mode" "$1" 2>/dev/null | true; echo "${PIPESTATUS[0]}"' _ "$repo/scripts/check.sh")" = 2 ] &&
    ok "check.sh: a reader that went away keeps the exit code" || bad "closed pipe changed the exit code"
mkdir -p "$tmp/notime/step.time"
rc=0
bash -c 'set -euo pipefail
    eval "$(sed -n "/^go_logged() {/,/^}/p" "$1")"
    go_logged "$2" true
    [ "$(cat "$2.rc")" = 0 ]' _ "$repo/scripts/check.sh" "$tmp/notime/step" >/dev/null 2>&1 || rc=$?
[ "$rc" = 0 ] && ok "check.sh go_logged: an unwritable time file keeps a passing command green" || bad "go_logged turned red: rc=$rc"
mkdir -p "$tmp/wl"
env -u CHECK_STATS_NESTED HOME="$tmp/wl" bash "$ROOT/scripts/wait-load_test.sh" >"$tmp/wl.out" 2>&1
[ ! -e "$tmp/wl/.cache/agents-manager/check-stats.jsonl" ] &&
    ok "wait-load_test.sh writes no stats line" || bad "wait-load_test.sh wrote: $(cat "$tmp/wl/.cache/agents-manager/check-stats.jsonl")"

parser="$tmp/watch-parser.py"
sed -n "/^FAILURES=\$(python3 -c '$/,/^' \"\$WORK\/failed.log\")/p" "$ROOT/scripts/ops/ci-watch-kick.sh" | sed '1d;$d' >"$parser"
(
    eval "$(sed -n '/^step_end() {/,/^}/p;/^step() {/,/^}/p' "$ROOT/scripts/check.sh")"
    STEP_NAME=""
    step "ops: scripts/a_test.sh"
    echo "FAIL - same"
    step "ops: scripts/b_test.sh"
    echo "FAIL - same"
    step_end
) >"$tmp/watch.log"
[ "$(env PATH="${AM_CANARY_DIR:+$AM_CANARY_DIR:}$PATH" python3 -B "$parser" "$tmp/watch.log")" = '["a_test.sh: same", "b_test.sh: same"]' ] &&
    ok "check.sh step lines: the CI watcher still names the failing file" || bad "watcher parse: $(env PATH="${AM_CANARY_DIR:+$AM_CANARY_DIR:}$PATH" python3 -B "$parser" "$tmp/watch.log" 2>&1)"

plan_repo="$tmp/plan"
mod=github.com/Eden-Sun/agents-manager/godaemon
git -C "$ROOT" archive --prefix=plan/ HEAD godaemon | tar -x -C "$tmp"
mkdir -p "$plan_repo/scripts"
cp "$ROOT/scripts/check-go-ci-plan.sh" "$ROOT/scripts/check-go-quick.sh" "$ROOT/scripts/ci-go-guards.txt" \
   "$ROOT/scripts/ci-changed-parts.sh" "$ROOT/scripts/ci-rules.tsv" \
   "$ROOT/scripts/check-go-affected.sh" "$ROOT/scripts/go-cross-reads.tsv" "$plan_repo/scripts/"
pgit() { git -C "$plan_repo" -c user.email=t@example.com -c user.name=t "$@"; }
pgit init -q
pgit add -A
pgit commit -q -m base
base="$(pgit rev-parse HEAD)"
ci_plan() { bash "$plan_repo/scripts/check-go-ci-plan.sh" "$base" HEAD; }
has_guards() {
    local g
    while IFS= read -r g; do
        case "$g" in
            *.go) grep -q "^CMD_RUN .*$(sed -nE 's/^func (Test[A-Za-z0-9_]*)\(.*/\1/p' "$plan_repo/godaemon/$g" | head -1)" <<<"$1" || return 1 ;;
            *) grep -qx "RACE $mod/$g" <<<"$1" || return 1 ;;
        esac
    done <"$plan_repo/scripts/ci-go-guards.txt"
}
printf '\n' >>"$plan_repo/godaemon/internal/quota/store.go"
pgit commit -qam one
printf '\n' >>"$plan_repo/godaemon/internal/fsbound/fsbound.go"
pgit commit -qam two
out="$(ci_plan)"
if has_guards "$out" && grep -qx "RACE $mod/internal/quota" <<<"$out" && grep -qx "RACE $mod/internal/fsbound" <<<"$out" &&
    [ -z "$(sort <<<"$out" | uniq -d)" ]; then
    ok "ci plan: every commit since the base, plus every guard, no duplicates"
else
    bad "ci plan unexpected: ${out}"
fi
pgit reset -q --hard "$base"
mkdir -p "$plan_repo/docs"
echo x >"$plan_repo/docs/x.md"
pgit add -A
pgit commit -q -m docs
out="$(ci_plan)"
if has_guards "$out" && [ "$(grep -c '^RACE ' <<<"$out")" = "$(grep -vc '\.go$' "$plan_repo/scripts/ci-go-guards.txt")" ]; then
    ok "ci plan: no Go change runs only the guards"
else
    bad "ci plan without Go change unexpected: ${out}"
fi
printf '\n' >>"$plan_repo/godaemon/cmd/agents-managerd-go/main.go"
pgit commit -qam main
out="$(ci_plan)"
if grep -qx CMD_ALL <<<"$out" && ! grep -q '^CMD_RUN' <<<"$out"; then ok "ci plan: CMD_ALL stays"; else bad "ci plan main.go: ${out}"; fi
printf '\n' >>"$plan_repo/godaemon/go.mod"
pgit commit -qam mod
[ "$(ci_plan)" = "FALLBACK go.mod" ] && ok "ci plan: go.mod falls back" || bad "ci plan go.mod: $(ci_plan)"
pgit reset -q --hard "$base"
[ "$(bash "$plan_repo/scripts/check-go-ci-plan.sh" 0000000000000000000000000000000000000000 HEAD)" = "FALLBACK diff_failed" ] &&
    ok "ci plan: unknown base falls back" || bad "ci plan: unknown base"
echo internal/nowhere >>"$plan_repo/scripts/ci-go-guards.txt"
out="$(ci_plan)"
[ "$out" = "FALLBACK guard_missing (internal/nowhere)" ] && ok "ci plan: a missing guard falls back" || bad "ci plan missing guard: ${out}"

pgit reset -q --hard "$base"
add_guards() { bash "$plan_repo/scripts/check-go-ci-plan.sh" --add-guards </dev/null; }
mkdir -p "$plan_repo/godaemon/internal/emptydir"
for entry in internal/voicecall/voicecall_test.go cmd/agents-managerd-go/main.go go.mod internal/emptydir; do
    cp "$ROOT/scripts/ci-go-guards.txt" "$plan_repo/scripts/ci-go-guards.txt"
    echo "$entry" >>"$plan_repo/scripts/ci-go-guards.txt"
    out="$(add_guards)"
    [ "$out" = "FALLBACK guard_kind ($entry)" ] && ok "ci plan: ${entry} is refused" || bad "ci plan ${entry}: ${out}"
done
cp "$ROOT/scripts/ci-go-guards.txt" "$plan_repo/scripts/ci-go-guards.txt"
mkdir -p "$tmp/badcat"
printf '#!/bin/sh\n[ "$#" = 0 ] && exec %s\nprintf "internal/auth\\ninternal/db\\n"\nexit 1\n' "$(command -v cat)" >"$tmp/badcat/cat"
chmod +x "$tmp/badcat/cat"
out="$(PATH="$tmp/badcat:$PATH" bash "$plan_repo/scripts/check-go-ci-plan.sh" --add-guards <<<'')"
[ "$out" = "FALLBACK no_guard_list" ] && ok "ci plan: a read that fails after two entries is refused" || bad "ci plan failing read: ${out}"

run_plan() {
    rm -f "$tmp/calls.log"
    rc=0
    env PATH="$tmp/fake:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$sysbin" HOME="$tmp/home" bash "$repo/scripts/check.sh" go-plan "$1" >"$tmp/plan.out" 2>&1 || rc=$?
}
printf 'RACE example.com/m/internal/quota\nCMD_RUN TestA|TestB\n' >"$tmp/plan.txt"
run_plan "$tmp/plan.txt"
if [ "$rc" = 0 ] && grep -qx 'go GOMAXPROCS= vet ./...' "$tmp/calls.log" && grep -qx 'reuse sandbox' "$tmp/calls.log" && grep -q '^staticcheck ./...' "$tmp/calls.log" &&
    grep -q '^exhaustive ./...' "$tmp/calls.log" && grep -q 'test -race.* example.com/m/internal/quota$' "$tmp/calls.log" &&
    [ "$(grep -o -- '-run ^([A-Za-z|]*)\$ ./cmd/agents-managerd-go/' "$tmp/calls.log" | tr -c 'A-Za-z' '\n' | grep '^Test' | sort | tr '\n' ' ')" = "TestA TestB " ]; then
    ok "check.sh go-plan: whole-tree static checks, only the planned tests"
else
    bad "check.sh go-plan unexpected (rc=${rc}): $(cat "$tmp/calls.log") / $(cat "$tmp/plan.out")"
fi
printf 'RACE example.com/m/internal/quota\nCMD_ALL\n' >"$tmp/plan.txt"
run_plan "$tmp/plan.txt"
if [ "$rc" = 0 ] && [ "$(grep -o -- 'test -timeout.*-run ^([A-Za-z|]*)' "$tmp/calls.log" | grep -c Test)" = 5 ]; then
    ok "check.sh go-plan: CMD_ALL runs every listed cmd test in shards"
else
    bad "check.sh go-plan CMD_ALL (rc=${rc}): $(cat "$tmp/calls.log")"
fi
for plan in '' 'FALLBACK db' 'RACE a' $'RACE a\nCMD_ALL\n???'; do
    printf '%s\n' "$plan" >"$tmp/plan.txt"
    run_plan "$tmp/plan.txt"
    if [ "$rc" = 0 ] && [ "$(grep -c -- 'test -race.*-run ' "$tmp/calls.log")" = 5 ]; then
        ok "check.sh go-plan: '${plan//$'\n'/ }' runs every package"
    else
        bad "check.sh go-plan '${plan//$'\n'/ }' (rc=${rc}): $(cat "$tmp/calls.log")"
    fi
done
cp "$tmp/fake/go" "$tmp/fake/go.green"
printf '%s\n' 'case "$*" in *"test -race"*) exit 1 ;; esac' >>"$tmp/fake/go"
printf 'RACE example.com/m/internal/quota\nCMD_RUN TestA\n' >"$tmp/plan.txt"
run_plan "$tmp/plan.txt"
[ "$rc" != 0 ] && ok "check.sh go-plan: a red package is red" || bad "check.sh go-plan swallowed a red package"
cp "$tmp/fake/go.green" "$tmp/fake/go"
printf '%s\n' 'case "$*" in *"-run ^(TestA)"*) exit 1 ;; esac' >>"$tmp/fake/go"
run_plan "$tmp/plan.txt"
[ "$rc" != 0 ] && ok "check.sh go-plan: a red cmd test is red" || bad "check.sh go-plan swallowed a red cmd test"

sel="$tmp/sel"
mkdir -p "$sel/scripts" "$sel/godaemon/lib/testdata" "$sel/godaemon/mid" "$sel/godaemon/top" "$sel/godaemon/helper" "$sel/godaemon/usehelper" \
    "$sel/godaemon/afterusehelper" "$sel/godaemon/reader" "$sel/godaemon/asset" "$sel/godaemon/lone" "$sel/godaemon/cmd/agents-managerd-go/testdata"
cp "$ROOT/scripts/check-go-affected.sh" "$ROOT/scripts/check-go-quick.sh" "$ROOT/scripts/ci-changed-parts.sh" "$ROOT/scripts/ci-rules.tsv" "$sel/scripts/"
printf 'lib/testdata/shared.txt|reader|test\n' >"$sel/scripts/go-cross-reads.tsv"
sfile() { printf '%b' "$2" >"$sel/godaemon/$1"; }
sfile go.mod 'module m\n\ngo 1.22\n'
sfile lib/lib.go 'package lib\n\nconst V = 1\n'
sfile lib/lib_test.go 'package lib\n'
sfile lib/os_windows.go 'package lib\n'
sfile lib/testdata/shared.txt 'x\n'
sfile mid/mid.go 'package mid\n\nimport "m/lib"\n\nconst V = lib.V\n'
sfile top/top.go 'package top\n\nimport "m/mid"\n\nconst V = mid.V\n'
sfile helper/helper.go 'package helper\n\nconst V = 1\n'
sfile usehelper/u.go 'package usehelper\n'
sfile usehelper/u_test.go 'package usehelper_test\n\nimport _ "m/helper"\n'
sfile afterusehelper/a.go 'package afterusehelper\n\nimport _ "m/usehelper"\n'
sfile reader/r.go 'package reader\n'
sfile asset/a.go 'package asset\n\nimport _ "embed"\n\n//go:embed data.txt\nvar D string\n'
sfile asset/data.txt 'x\n'
sfile asset/notes.txt 'x\n'
sfile lone/winonly.go '//go:build windows\n\npackage lone\n\nimport _ "m/helper"\n'
sfile cmd/agents-managerd-go/main.go 'package main\n\nfunc main() {}\n'
sfile cmd/agents-managerd-go/testdata/c.json '{}\n'
selected() { printf 'godaemon/%s\n' "$@" | bash "$sel/scripts/check-go-affected.sh" | sed 's#^m/##' | tr '\n' ' '; }
want() {
    local name="$1" expect="$2" got
    shift 2
    got="$(selected "$@")"
    [ "$got" = "$expect" ] && ok "select: $name" || bad "select: $name: got '$got' want '$expect'"
}
want "a real change reaches every transitive importer" "lib mid top " lib/lib.go
want "a test-only dependency selects the tester, not its importers" "helper lone usehelper " helper/helper.go
want "a test file selects its own package only" "lib " lib/lib_test.go
want "a file built only on another OS is still in the graph" "lib mid top " lib/os_windows.go
want "a deleted file in a living package seeds that package" "lib mid top " lib/gone.go
want "an embedded file selects the embedder" "asset " asset/data.txt
want "a shared testdata file selects owner and outside reader" "lib reader " lib/testdata/shared.txt
want "cmd testdata maps to cmd" "cmd/agents-managerd-go " cmd/agents-managerd-go/testdata/c.json
want "a non-embedded data file selects everything" "./... " asset/notes.txt
want "a vanished package selects everything" "./... " gone/g.go
want "testdata of no package selects everything" "./... " testdata/x.json
quick_plan="$(printf 'godaemon/cmd/agents-managerd-go/testdata/c.json\n' | bash "$sel/scripts/check-go-quick.sh")"
[ "$quick_plan" = CMD_ALL ] && ok "select: quick runs all cmd tests for cmd testdata" || bad "select: quick cmd testdata: $quick_plan"
sfile lib/link.go 'package lib\n\nimport _ "unsafe"\n\n//go:linkname x runtime.nanotime\nfunc x() int64\n'
want "go:linkname selects everything" "./... " lib/lib.go
rm "$sel/godaemon/lib/link.go"
realgo="$(command -v go || true)"
[ -n "$realgo" ] || realgo="$HOME/.local/go/bin/go"
got="$(printf 'godaemon/lib/lib.go\n' | env PATH="${AM_CANARY_DIR:+$AM_CANARY_DIR:}$sysbin" HOME="$tmp/home" bash "$sel/scripts/check-go-affected.sh" 2>"$tmp/nogo.err")"
[ "$got" = ./... ] && grep -q '找不到 go' "$tmp/nogo.err" && ok "select: no go anywhere selects everything and says so" || bad "select: no go: $got $(cat "$tmp/nogo.err")"
mkdir -p "$tmp/partial"
broken_list() {
    printf '#!/usr/bin/env bash\nif [ "$1" = list ]; then %s; fi\nexec "%s" "$@"\n' "$1" "$realgo" >"$tmp/partial/go"
    chmod +x "$tmp/partial/go"
}
broken_list "\"$realgo\" \"\$@\" | jq 'select(.ImportPath != \"m/top\")'; exit 0"
got="$(PATH="$tmp/partial:$PATH" selected lib/lib.go)"
[ "$got" = "./... " ] && ok "select: a partial package graph selects everything" || bad "select: partial graph: $got"
broken_list '[ "$GOOS" != windows ] || exit 0'
got="$(PATH="$tmp/partial:$PATH" selected lib/lib.go)"
[ "$got" = "./... " ] && ok "select: an empty listing selects everything" || bad "select: empty listing: $got"
mkdir -p "$sel/godaemon/mp"
sfile mp/mp.go 'package mp\n'
sfile mp/mp_linux_test.go 'package mp\n\nimport _ "m/lib"\n'
broken_list '[ "$GOOS" != linux ] || { "'"$realgo"'" "$@" | jq '"'"'select(.ImportPath != "m/mp")'"'"'; exit 0; }'
got="$(PATH="$tmp/partial:$PATH" selected lib/lib.go)"
[ "$got" = "./... " ] && ok "select: a package missing from one listing selects everything" || bad "select: missing from linux listings: $got"
header_case() {
    local label="$1" file="$2" body="$3"
    rm -rf "$sel/godaemon/mp"
    mkdir -p "$sel/godaemon/mp"
    sfile mp/mp_windows.go 'package mp\n'
    sfile "mp/$file" "$body"
    got="$(PATH="$tmp/partial:$PATH" selected lib/lib.go)"
    [ "$got" = "./... " ] && ok "select: $label" || bad "select: $label: $got"
}
header_case "a file name is cut at its first dot" x.y_windows_test.go '//go:build linux\n\npackage mp\n'
header_case "a block comment before the build line is in doubt" c_test.go '/* c */\n//go:build windows\n\npackage mp\n'
header_case "a build line after the package line does not count" c_test.go 'package\tmp\n\n//go:build windows\n'
rm -rf "$sel/godaemon/mp"
c=cmd/agents-managerd-go
sfile $c/helper_test.go 'package main\n\nimport "testing"\n\nfunc sharedBox() int { return 1 }\n\nfunc TestHelperFile(t *testing.T) {}\n'
sfile $c/user_test.go 'package main\n\nimport "testing"\n\nfunc TestUser(t *testing.T) { _ = sharedBox() }\n'
sfile $c/own_test.go 'package main\n\nimport "testing"\n\ntype ownFake struct{}\n\nfunc (ownFake) Close() {}\n\nvar (\n\townA, ownB = 1, 2\n)\n\nfunc TestOwn(t *testing.T) { _, _, _ = ownFake{}, ownA, ownB }\n'
sfile $c/method_test.go 'package main\n\nimport "testing"\n\nfunc (otherType) Flush() {}\n\nfunc TestMethod(t *testing.T) {}\n'
sfile $c/block_test.go 'package main\n\nimport "testing"\n\nconst (\n\tsharedName = "x"\n)\n\nfunc TestBlock(t *testing.T) {}\n'
sfile $c/reader_test.go 'package main\n\nimport "testing"\n\nfunc TestReader(t *testing.T) { _ = sharedName }\n'
cmd_plan() { printf 'godaemon/%s/%s\n' "$c" "$1" | bash "$sel/scripts/check-go-quick.sh"; }
for case in "helper_test.go=CMD_ALL" "method_test.go=CMD_ALL" "block_test.go=CMD_ALL" "gone_test.go=CMD_ALL" \
    "own_test.go=CMD_RUN TestOwn" "user_test.go=CMD_RUN TestUser"; do
    got="$(cmd_plan "${case%%=*}")"
    [ "$got" = "${case#*=}" ] && ok "select: quick cmd ${case%%=*} -> ${got}" || bad "select: quick cmd ${case%%=*}: got '$got' want '${case#*=}'"
done
rm "$sel/scripts/go-cross-reads.tsv"
want "a missing cross-read table selects everything" "./... " lib/lib.go

exit "$fail"
