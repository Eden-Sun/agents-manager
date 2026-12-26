#!/usr/bin/env bash
set -uo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
. "$HERE/ops/ops-test-guard.sh"
ops_test_guard

fx="$(mktemp -d "${TMPDIR:-/tmp}/web-check-remote.XXXXXX")" || exit 1
trap '/bin/rm -rf "${fx:?}"' EXIT
ctl="$fx/ctl" repo="$fx/repo" rhome="$fx/rhome"
base="$rhome/.cache/agents-manager/web-check"
mkdir -p "$ctl" "$repo/scripts" "$repo/web/src" "$fx/bin" "$fx/rbin"
fail=0
ok() { echo "ok   - $*"; }
bad() { echo "FAIL - $*" >&2; fail=1; sed 's/^/    | /' "$fx/out.log" >&2 2>/dev/null; }

cp "$HERE/web-check-remote.sh" "$repo/scripts/"
: >"$repo/scripts/web-test-shards.sh"
echo '{}' >"$repo/web/package.json"
echo lock >"$repo/web/bun.lock"
echo committed >"$repo/web/src/a.ts"
cat >"$repo/scripts/check.sh" <<SH
#!/bin/bash
ls -A web web/src >"$ctl/seen"
cat web/src/a.ts >>"$ctl/seen"
env >"$ctl/env"
case "\$(cat "$ctl/mode")" in
    pass) echo tests-passed ;;
    fail) echo "(fail) a test"; echo "AGM_WEB_END 0000000000000000 0"; exit 1 ;;
    killed) exit 137 ;;
    sleep) sleep 120 & echo "\$\$ \$!" >"$ctl/pids"; wait ;;
esac
SH
(cd "$repo" && git init -q && git add . && git -c user.name=t -c user.email=t@t commit -qm x) || exit 1
echo uncommitted >"$repo/web/src/a.ts"
echo new >"$repo/web/src/untracked.ts"
echo SECRET=1 >"$repo/web/.env"

printf '#!/bin/sh\necho 9.9.9\n' >"$fx/bin/bun"
cat >"$fx/bin/ssh" <<SH
#!/bin/bash
echo called >>"$ctl/ssh_calls"
mode="\$(cat "$ctl/ssh_mode")"
[ "\$mode" != unreachable ] || exit 255
cmd="\${@: -1}"
export HOME="$rhome" PATH="$fx/rbin:\${AM_CANARY_DIR:+\$AM_CANARY_DIR:}/usr/bin:/bin"
case "\$mode" in
    ok) exec sh -c "\$cmd" ;;
    lost | stall)
        /bin/rm -f "$ctl/pipe" && mkfifo "$ctl/pipe"
        sh -c "\$cmd" <"$ctl/pipe" >"$ctl/remote.out" 2>&1 &
        exec 3<&0 4>"$ctl/pipe"
        cat <&3 >&4 &
        feeder=\$!
        for _ in \$(seq 1 100); do [ -s "$ctl/pids" ] && break; sleep 0.1; done
        kill "\$feeder"
        [ "\$mode" = stall ] && sleep 8
        exit 255
        ;;
esac
SH
printf '#!/bin/sh\ncase "$1" in -s) echo Darwin ;; -m) echo arm64 ;; esac\n' >"$fx/rbin/uname"
printf '#!/bin/sh\necho "{ $(cat "%s/load") 1.0 1.0 }"\n' "$ctl" >"$fx/rbin/sysctl"
cat >"$fx/rbin/vm_stat" <<SH
#!/bin/sh
echo "Mach Virtual Memory Statistics: (page size of 16384 bytes)"
echo "Pages free: 1000."
echo "Pages inactive: \$(cat "$ctl/pages")."
SH
chmod +x "$fx/bin/"* "$fx/rbin/"*

case "$(uname -m)" in arm64 | aarch64) arch=aarch64 ;; *) arch=x64 ;; esac
os=linux
[ "$(uname -s)" = Darwin ] && os=darwin
pkg="bun-$os-$arch"
key="$( (cat "$repo/web/bun.lock"; echo "9.9.9 $pkg") | shasum -a 256 | cut -c1-24)"
mkdir -p "$base/cache/bun-9.9.9-$pkg" "$base/cache/modules-$key/node_modules"
cp "$fx/bin/bun" "$base/cache/bun-9.9.9-$pkg/bun"
: >"$base/cache/modules-$key/ok"

reset() {
    echo "${1:-pass}" >"$ctl/mode"
    echo "${2:-ok}" >"$ctl/ssh_mode"
    echo 1.0 >"$ctl/load"
    echo 500000 >"$ctl/pages"
    /bin/rm -f "$ctl/seen" "$ctl/env" "$ctl/pids" "$ctl/ssh_calls" "$ctl/remote.out"
}
launch() {
    export PATH="${AM_CANARY_DIR:+$AM_CANARY_DIR:}$fx/bin:$PATH" AGM_WEB_CHECK_SSH="${TARGET-somewhere}" \
        AGM_WEB_CHECK_CONF="$fx/no-conf" AGM_CI_ROOT="${CI_ROOT:-$fx/no-ci}" AGM_WEB_CHECK_LOCAL=
    exec bash "$repo/scripts/web-check-remote.sh" >"$fx/out.log" 2>&1
}
run() { (launch); }
expect() {
    local want="$1" text="$2" name="$3" rc=0
    run || rc=$?
    if [ "$rc" = "$want" ] && grep -qF -- "$text" "$fx/out.log"; then ok "$name"; else bad "$name (exit $rc, want $want)"; fi
}
gone() {
    local p
    for _ in $(seq 1 60); do
        local alive=0
        for p in $(cat "$ctl/pids"); do kill -0 "$p" 2>/dev/null && alive=1; done
        [ "$alive" = 0 ] && [ ! -e "$base/lock" ] && [ -z "$(ls -d "$base"/run-* 2>/dev/null)" ] && return 0
        sleep 0.2
    done
    return 1
}

reset pass
expect 0 tests-passed "reachable: green with the end marker"
if grep -q uncommitted "$ctl/seen" && grep -q untracked.ts "$ctl/seen" && ! grep -q '^\.env' "$ctl/seen"; then
    ok "sends uncommitted and untracked files, not .env"
else
    bad "wrong tree: $(cat "$ctl/seen")"
fi
if grep -q "^HOME=$base/run-" "$ctl/env" && ! grep -qE '^(AM_|HERDR_|CLAUDE)' "$ctl/env" && grep -q '^CHECK_WEB_SHARDS=5' "$ctl/env"; then
    ok "clean environment over there"
else
    bad "environment: $(cat "$ctl/env")"
fi
[ -z "$(ls -d "$base"/run-* "$base/lock" 2>/dev/null)" ] && ok "run dir and lock removed" || bad "leftovers"

reset fail
expect 1 "(fail) a test" "failing test is a failure, a forged marker is ignored"
reset killed
expect 75 "exit 137" "killed check counts as not run"

reset pass
echo 6.5 >"$ctl/load"
expect 75 "load 6.5 is above 6" "busy load refused"
reset pass
echo 1000 >"$ctl/pages"
expect 75 "under 3 GB" "low memory refused"
[ ! -e "$ctl/seen" ] && ok "nothing ran when refused" || bad "ran while refused"

reset pass
mkdir -p "$base/lock" && echo "$$ $(date +%s)" >"$base/lock/owner"
expect 75 "another run holds the lock" "live lock refused"
[ -f "$base/lock/owner" ] && ok "the other run's lock is left alone" || bad "lock removed"
echo "999999999 $(date +%s)" >"$base/lock/owner"
expect 0 tests-passed "stale lock is taken over"

reset pass unreachable
expect 75 "no end marker" "unreachable"

reset sleep lost
expect 75 "no end marker" "connection lost in the middle"
gone && ok "lost connection: processes, run dir and lock gone" || bad "lost: leftovers"
grep -q AGM_WEB_END "$ctl/remote.out" && bad "lost run printed an end marker" || ok "lost run printed no end marker"

reset sleep stall
AGM_WEB_CHECK_BEAT_LIMIT=3 expect 75 "no end marker" "silent connection"
gone && grep -q "caller went away" "$ctl/remote.out" && ok "silent connection: heartbeat limit ends it" || bad "stall: leftovers"

reset sleep
AGM_WEB_CHECK_LIMIT=3 expect 75 "time limit of 3s" "time limit"
gone && ok "time limit: processes gone" || bad "limit: leftovers"

reset sleep
launch &
caller=$!
for _ in $(seq 1 100); do [ -s "$ctl/pids" ] && break; sleep 0.1; done
kill -KILL "$caller"
wait "$caller" 2>/dev/null
[ -s "$ctl/pids" ] && gone && ok "caller killed: processes, run dir and lock gone" || bad "caller killed: leftovers"

reset pass
rc=0
TARGET='' run || rc=$?
[ "$rc" = 75 ] && ok "not configured" || bad "not configured (exit $rc)"
rc=0
CI_ROOT="$fx" run || rc=$?
[ "$rc" = 75 ] && ok "CI checkout stays local" || bad "CI checkout (exit $rc)"
[ ! -e "$ctl/ssh_calls" ] && ok "no ssh in either case" || bad "ssh was called"

mkdir -p "$fx/gate/scripts" "$fx/gate/web"
cp "$HERE/check.sh" "$fx/gate/scripts/"
mkdir -p "$fx/gatebin"
printf '#!/bin/sh\necho "$*" >>"%s/local_bun"\n' "$ctl" >"$fx/gatebin/bun"
cp "$fx/gatebin/bun" "$fx/gatebin/bunx"
chmod +x "$fx/gatebin/"*
: >"$fx/gate/scripts/web-test-shards.sh"
for case in "0 0 no" "1 1 no" "75 0 yes"; do
    read -r remote_rc want local <<<"$case"
    printf 'exit %s\n' "$remote_rc" >"$fx/gate/scripts/web-check-remote.sh"
    /bin/rm -f "$ctl/local_bun"
    rc=0
    PATH="${AM_CANARY_DIR:+$AM_CANARY_DIR:}$fx/gatebin:$PATH" bash "$fx/gate/scripts/check.sh" web >"$fx/out.log" 2>&1 || rc=$?
    ran=no
    [ -s "$ctl/local_bun" ] && ran=yes
    if [ "$rc" = "$want" ] && [ "$ran" = "$local" ]; then ok "check.sh: remote exit $remote_rc"; else bad "check.sh: remote exit $remote_rc gave $rc, local=$ran"; fi
done

exit "$fail"
