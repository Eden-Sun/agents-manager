#!/usr/bin/env bash
set -euo pipefail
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
assert_fallback "godaemon/internal/quota/testdata/sample.json" "internal/quota/testdata/sample.json"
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

repo="$tmp/repo"
mkdir -p "$repo/godaemon/internal/quota" "$repo/godaemon/internal/schemaguard" "$repo/scripts"
git -C "$repo" init -q
git -C "$repo" config user.email test@example.com
git -C "$repo" config user.name test
cp "$ROOT/scripts/check.sh" "$ROOT/scripts/race-shards.sh" "$ROOT/scripts/check-go-affected.sh" \
   "$ROOT/scripts/check-go-quick.sh" "$ROOT/scripts/ci-changed-parts.sh" "$ROOT/scripts/ci-rules.tsv" \
   "$repo/scripts/"
ln -s "$ROOT/godaemon/go.mod" "$repo/godaemon/go.mod"
ln -s "$ROOT/godaemon/cmd" "$repo/godaemon/cmd"
printf 'package quota\n' >"$repo/godaemon/internal/quota/q.go"
printf 'package schemaguard\n' >"$repo/godaemon/internal/schemaguard/s.go"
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
cat >"$tmp/fake/go" <<EOF
#!/bin/sh
echo "go GOMAXPROCS=\${GOMAXPROCS:-} \$*" >> "$tmp/calls.log"
if [ "\$1" = list ] && [ "\$2" = -json ]; then
    printf '{"ImportPath":"example.com/m/internal/quota","Dir":"%s/godaemon/internal/quota","Imports":[]}\n' "$repo"
    printf '{"ImportPath":"example.com/m/internal/direct","Dir":"%s/godaemon/internal/direct","Imports":["example.com/m/internal/quota"]}\n' "$repo"
    printf '{"ImportPath":"example.com/m/internal/twohop","Dir":"%s/godaemon/internal/twohop","Imports":["example.com/m/internal/direct"]}\n' "$repo"
    printf '{"ImportPath":"example.com/m/cmd/agents-managerd-go","Dir":"%s/godaemon/cmd/agents-managerd-go","Imports":["example.com/m/internal/quota"]}\n' "$repo"
    exit 0
fi
if [ "\$1" = list ]; then
    printf 'example.com/m/internal/quota\nexample.com/m/internal/direct\nexample.com/m/internal/twohop\nexample.com/m/cmd/agents-managerd-go\n'
    exit 0
fi
case "\$*" in *"test -list"*) printf 'TestA\nTestB\nTestC\nTestD\nTestE\n' ;; esac
EOF
chmod +x "$tmp/fake/go"

printf '\n' >>"$repo/godaemon/internal/quota/q.go"
rc=0
env PATH="$tmp/fake:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$sysbin" HOME="$tmp/home" bash "$repo/scripts/check.sh" quick HEAD >"$tmp/quick.out" 2>&1 || rc=$?
if [ "$rc" = 0 ] \
    && grep -q 'go GOMAXPROCS=4 test -race -count=1 -timeout 20m -p=4 -parallel=4 example.com/m/internal/direct example.com/m/internal/quota$' "$tmp/calls.log" \
    && ! grep -q 'example.com/m/internal/twohop' "$tmp/calls.log" \
    && grep -q 'go GOMAXPROCS=4 test -count=1 -timeout 20m -p=4 -parallel=4 -run ' "$tmp/calls.log" \
    && ! grep -q 'test -race.*agents-managerd-go' "$tmp/calls.log"; then
    ok "check.sh quick: runs direct+self with -race (4 cores), skips 2-hop, runs cmd without -race"
else
    bad "check.sh quick calls unexpected (rc=${rc}): $(cat "$tmp/calls.log") / $(cat "$tmp/quick.out")"
fi

git -C "$repo" checkout -q -- godaemon/internal/quota/q.go
printf '\n' >>"$repo/godaemon/internal/schemaguard/s.go"
rm -f "$tmp/calls.log"
rc=0
env PATH="$tmp/fake:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$sysbin" HOME="$tmp/home" bash "$repo/scripts/check.sh" quick HEAD >"$tmp/fb.out" 2>&1 || rc=$?
if [ "$rc" = 0 ] \
    && grep -q '退回 changed 檢查' "$tmp/fb.out" \
    && [ "$(grep -c -- 'test -race.*-run ' "$tmp/calls.log")" = 5 ]; then
    ok "check.sh quick fallback: schemaguard falls back to full changed (5 race shards)"
else
    bad "check.sh quick fallback unexpected (rc=${rc}): $(cat "$tmp/fb.out") / $(cat "$tmp/calls.log")"
fi

plan_repo="$tmp/plan"
mod=github.com/Eden-Sun/agents-manager/godaemon
git -C "$ROOT" archive --prefix=plan/ HEAD godaemon | tar -x -C "$tmp"
mkdir -p "$plan_repo/scripts"
cp "$ROOT/scripts/check-go-ci-plan.sh" "$ROOT/scripts/check-go-quick.sh" "$ROOT/scripts/ci-go-guards.txt" \
   "$ROOT/scripts/ci-changed-parts.sh" "$ROOT/scripts/ci-rules.tsv" "$plan_repo/scripts/"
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

run_plan() {
    rm -f "$tmp/calls.log"
    rc=0
    env PATH="$tmp/fake:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$sysbin" HOME="$tmp/home" bash "$repo/scripts/check.sh" go-plan "$1" >"$tmp/plan.out" 2>&1 || rc=$?
}
printf 'RACE example.com/m/internal/quota\nCMD_RUN TestA|TestB\n' >"$tmp/plan.txt"
run_plan "$tmp/plan.txt"
if [ "$rc" = 0 ] && grep -qx 'go GOMAXPROCS= vet ./...' "$tmp/calls.log" && grep -q '^staticcheck ./...' "$tmp/calls.log" &&
    grep -q '^exhaustive ./...' "$tmp/calls.log" && grep -q 'test -race.* example.com/m/internal/quota$' "$tmp/calls.log" &&
    [ "$(grep -o -- '-run ^([A-Za-z|]*)\$ ./cmd/agents-managerd-go/' "$tmp/calls.log" | tr -c 'A-Za-z' '\n' | grep '^Test' | sort | tr '\n' ' ')" = "TestA TestB " ]; then
    ok "check.sh go-plan: whole-tree static checks, only the planned tests"
else
    bad "check.sh go-plan unexpected (rc=${rc}): $(cat "$tmp/calls.log") / $(cat "$tmp/plan.out")"
fi
printf 'RACE example.com/m/internal/quota\nCMD_ALL\n' >"$tmp/plan.txt"
run_plan "$tmp/plan.txt"
if [ "$rc" = 0 ] && [ "$(grep -o -- 'test -count.*-run ^([A-Za-z|]*)' "$tmp/calls.log" | grep -c Test)" = 5 ]; then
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

exit "$fail"
