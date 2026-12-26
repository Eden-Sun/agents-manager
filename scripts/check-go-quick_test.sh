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

exit "$fail"
