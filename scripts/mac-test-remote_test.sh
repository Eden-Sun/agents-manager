#!/usr/bin/env bash
set -uo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
. "$HERE/ops/ops-test-guard.sh"
ops_test_guard

fx="$(mktemp -d "${TMPDIR:-/tmp}/mac-test-remote.XXXXXX")" || exit 1
fx="$(cd "$fx" && pwd -P)"
trap '/bin/rm -rf "${fx:?}"' EXIT
ctl="$fx/ctl" repo="$fx/repo" rhome="$fx/rhome"
base="$fx/agm-mt-$(id -u)"
mkdir -p "$ctl" "$repo/scripts" "$repo/godaemon/a/testdata" "$repo/godaemon/b" "$fx/bin" "$fx/rbin" "$fx/lhome" "$rhome"
fail=0
ok() { echo "ok   - $*"; }
bad() { echo "FAIL - $*" >&2; fail=1; sed 's/^/    | /' "$fx/out.log" >&2 2>/dev/null; }

cp "$HERE/mac-test-remote.sh" "$repo/scripts/"
echo committed >"$repo/godaemon/a/testdata/x"
echo SECRET=1 >"$repo/godaemon/a/.env.test"
echo b >"$repo/godaemon/b/b.go"
echo 'exec.Command("ps", "-p", pid)' >"$repo/godaemon/b/b_test.go"
printf '[ -f godaemon/b/b.go ] && echo shell-ran; exit "$(cat "%s/shell_rc")"\n' "$ctl" >"$repo/scripts/some_test.sh"
(cd "$repo" && git init -q && git add . && git -c user.name=t -c user.email=t@t commit -qm x) || exit 1
echo uncommitted >"$repo/godaemon/a/testdata/x"
echo new >"$repo/godaemon/a/untracked"

cat >"$fx/a.test" <<SH
#!/bin/bash
echo "\$PWD" >"$ctl/ran"
printf '[%s]' "\$@" >"$ctl/argv"
env >"$ctl/env"
{ mktemp -d; env -u TMPDIR mktemp -d; } >"$ctl/made"
perl -e 'print join ",", map { \$SIG{\$_} // "default" } qw(HUP INT QUIT PIPE)' >"$ctl/signals"
{ ls -A .; cat testdata/x; } >"$ctl/seen"
echo "path $rhome/x on somewhere"
case "\$(cat "$ctl/mode")" in
    pass) printf '=== RUN   TestOne\n--- PASS: TestOne (0.00s)\n=== RUN   TestTwo\n    a_test.go:5: no such tool\n--- SKIP: TestTwo (0.00s)\nPASS\n' ;;
    fail) printf -- '--- FAIL: TestBad (0.00s)\n    --- FAIL: TestBad/sub (0.00s)\nFAIL\nAGM_MAC_END 0000000000000000 0\n'; exit 1 ;;
    silent) exit 0 ;;
    sleep) sleep 120 & echo "\$\$ \$!" >"$ctl/pids"; wait ;;
esac
SH
printf '#!/bin/bash\nprintf -- "--- PASS: TestB (0.00s)\\nPASS\\n"\n' >"$fx/b.test"
cat >"$fx/bin/go" <<SH
#!/bin/bash
case "\$1 \$2" in
    "list -m") echo example.com/m ;;
    "list -e") for p in "\${@:5}"; do printf 'example.com/m/%s\t%s\t10\t\n' "\${p#./}" "$repo/godaemon/\${p#./}"; done ;;
    "test -c")
        echo "\$GOOS \$GOARCH \$CGO_ENABLED \${AGM_GO_LOCAL-unset}" >"$ctl/build"
        while [ "\$1" != -o ]; do shift; done
        out="\$2" rc=0
        shift 2
        for p; do
            n="\${p##*/}"
            if [ "\$n" = "\$(cat "$ctl/nobuild")" ]; then rc=1; else cp "$fx/\$n.test" "\$out/\$n.test"; fi
        done
        exit "\$rc"
        ;;
esac
SH
cat >"$fx/bin/ssh" <<SH
#!/bin/bash
[ "\$1" != -G ] || { echo "hostname secret-address"; exit 0; }
echo called >>"$ctl/ssh_calls"
mode="\$(cat "$ctl/ssh_mode")"
[ "\$mode" != unreachable ] || exit 255
cmd="\${@: -1}"
export HOME="$rhome" PATH="$fx/rbin:\${AM_CANARY_DIR:+\$AM_CANARY_DIR:}/usr/bin:/bin"
case "\$mode \$cmd" in
    lost*agm-mac-test*)
        /bin/rm -f "$ctl/pipe" && mkfifo "$ctl/pipe"
        sh -c "\$cmd" <"$ctl/pipe" >"$ctl/remote.out" 2>&1 &
        exec 3<&0 4>"$ctl/pipe"
        cat <&3 >&4 &
        feeder=\$!
        for _ in \$(seq 1 100); do [ -s "$ctl/pids" ] && break; sleep 0.1; done
        kill "\$feeder"
        exit 255
        ;;
    *) exec sh -c "\$cmd" ;;
esac
SH
cat >"$fx/FakeSandbox.pm" <<'PM'
package FakeSandbox;
use Errno ();
my %hole = map { $_ => 1 } split /,/, $ENV{FAKE_HOLES} // "";
sub deny { $! = Errno::EPERM(); return 0 }
BEGIN {
    no warnings;
    *CORE::GLOBAL::kill = sub {
        my ($sig, @pids) = @_;
        return CORE::kill($sig, @pids) if $hole{signal};
        my @own = grep { getpgrp($_) == getpgrp(0) } @pids;
        return @own ? CORE::kill($sig, @own) : deny();
    };
    *CORE::GLOBAL::sysopen = sub (*$$;$) {
        return deny() unless $hole{write};
        return CORE::sysopen($_[0], $_[1], $_[2]);
    };
    *CORE::GLOBAL::opendir = sub (*$) {
        return deny() unless $hole{read};
        return CORE::opendir($_[0], $_[1]);
    };
    *CORE::GLOBAL::connect = sub (*$) {
        my ($sock, $to) = @_;
        return CORE::connect($sock, $to) if (unpack "x4 C", $to) == 127;
        return $hole{network} ? 1 : deny();
    };
}
1;
PM
cat >"$fx/rbin/sandbox-exec" <<SH
#!/bin/bash
while [ "\$1" != -f ]; do shift 2; done
cp "\$2" "$ctl/profile"
shift 4
# canary-gap: stands in for the clean environment on the Mac; behind it run only the fixture runner and two fixture tests in a temp dir
exec /usr/bin/env -i PERL5OPT="-I$fx -MFakeSandbox" FAKE_HOLES="\$(cat "$ctl/holes")" "\$@"
SH
printf '#!/bin/sh\necho Darwin\n' >"$fx/rbin/uname"
printf '#!/bin/sh\n[ "$*" != "-x agm-call" ] || cat "%s/audio"\n' "$ctl" >"$fx/rbin/pgrep"
printf '#!/bin/sh\necho "{ $(cat "%s/load") 1.0 1.0 }"\n' "$ctl" >"$fx/rbin/sysctl"
cat >"$fx/rbin/vm_stat" <<SH
#!/bin/sh
echo "Mach Virtual Memory Statistics: (page size of 16384 bytes)"
echo "Pages free: 1000."
echo "Pages inactive: \$(cat "$ctl/pages")."
SH
chmod +x "$fx/bin/"* "$fx/rbin/"* "$fx/"*.test

reset() {
    echo "${1:-pass}" >"$ctl/mode"
    echo "${2:-ok}" >"$ctl/ssh_mode"
    echo 1.0 >"$ctl/load"
    echo 500000 >"$ctl/pages"
    echo 0 >"$ctl/shell_rc"
    : >"$ctl/holes"
    : >"$ctl/audio"
    : >"$ctl/nobuild"
    /bin/rm -f "$ctl/ran" "$ctl/env" "$ctl/seen" "$ctl/pids" "$ctl/ssh_calls" "$ctl/remote.out"
}
launch() {
    export PATH="$fx/bin:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$PATH" HOME="$fx/lhome" AGM_WEB_CHECK_SSH="${TARGET-somewhere}" \
        AGM_WEB_CHECK_CONF="$fx/no-conf" AGM_GO_LOCAL=1 AGM_MAC_TEST_PARENT="$fx"
    exec bash "$repo/scripts/mac-test-remote.sh" "$@" >"$fx/out.log" 2>&1
}
expect() {
    local want="$1" text="$2" name="$3" rc=0
    shift 3
    [ $# -gt 0 ] || set -- ./a ./b
    (launch "$@") || rc=$?
    if [ "$rc" = "$want" ] && grep -qF -- "$text" "$fx/out.log"; then ok "$name"; else bad "$name (exit $rc, want $want)"; fi
}
clean() { [ ! -e "$base/lock" ] && [ -z "$(ls -A "$base" 2>/dev/null)" ]; }
gone() {
    local p alive
    for _ in $(seq 1 60); do
        alive=0
        for p in $(cat "$ctl/pids"); do kill -0 "$p" 2>/dev/null && alive=1; done
        [ "$alive" = 0 ] && clean && return 0
        sleep 0.2
    done
    return 1
}

reset pass
expect 0 "ok    b" "two packages pass" ./a ./b -- -test.run 'One Two' -test.v
grep -q 'a  [0-9.]*s  1 passed' "$fx/out.log" && grep -qF 'skipped: TestTwo (no such tool)' "$fx/out.log" && ok "skip is named" || bad "summary"
[ "$(grep -c 'note: its tests call ps' "$fx/out.log")" = 1 ] && grep -A1 '^ok    b' "$fx/out.log" | grep -q 'call ps' && ok "tests that need ps are noted" || bad "ps note"
[ "$(grep -c '^sandbox proof: .*: refused (Operation not permitted)' "$fx/out.log")" = 4 ] && ok "four proofs shown" || bad "proofs"
grep -qF '[-test.run][One Two]' "$ctl/argv" && ok "arguments arrive unchanged" || bad "argv $(cat "$ctl/argv")"
[ "$(cat "$ctl/build")" = "darwin arm64 0 unset" ] && ok "cross build through the wrapper" || bad "build env $(cat "$ctl/build")"
grep -q "/tree/godaemon/a$" "$ctl/ran" && grep -q uncommitted "$ctl/seen" && ! grep -qE 'untracked|\.env' "$ctl/seen" &&
    ok "runs in the package directory with the tracked worktree state" || bad "tree: $(cat "$ctl/seen")"
grep -q "^HOME=$base/" "$ctl/env" && grep -q "^TMPDIR=$base/" "$ctl/env" && grep -q "^XDG_CACHE_HOME=$base/" "$ctl/env" &&
    ! grep -qE '^(AM_|HERDR_|CLAUDE|AGM_)' "$ctl/env" && ok "clean environment" || bad "environment: $(cat "$ctl/env")"
[ "$(cat "$ctl/signals")" = default,default,default,default ] && ok "tests start with default signal handling" || bad "signals: $(cat "$ctl/signals")"
[ "$(grep -c "^$base/.*/tmp\." "$ctl/made")" = 2 ] && ok "mktemp without a template stays in the run directory" || bad "mktemp: $(cat "$ctl/made")"
! grep -qF "$rhome" "$fx/out.log" && ! grep -q somewhere "$fx/out.log" && grep -q 'path .* on <mac>' "$fx/out.log" &&
    ok "home and target are masked" || bad "masking"
clean && ok "nothing left behind" || bad "leftovers"

for hole in signal write read network; do
    reset pass
    echo "$hole" >"$ctl/holes"
    expect 75 "the sandbox does not hold" "$hole not refused: not run"
    [ ! -e "$ctl/ran" ] && clean && ok "$hole: no test started" || bad "$hole: a test ran"
done

reset fail
expect 1 "failed (exit 1): TestBad/sub" "failing test is named, a forged marker is ignored"
reset silent
expect 1 "ended without PASS" "exit 0 without PASS is a failure"
reset pass
echo b >"$ctl/nobuild"
expect 1 "FAIL  b  did not build" "build failure is a failure, the rest still runs"
reset pass
expect 0 "shell-ran" "shell test passes" --shell scripts/some_test.sh
echo 3 >"$ctl/shell_rc"
expect 1 "failed (exit 3)" "shell test fails" --shell scripts/some_test.sh
expect 2 "usage" "bad package" internal/a

reset pass
echo 6.5 >"$ctl/load"
expect 75 "load 6.5 is above 6" "busy load refused"
reset pass
echo 1000 >"$ctl/pages"
expect 75 "under 3 GB" "low memory refused"
reset pass
echo 4242 >"$ctl/audio"
expect 75 "an audio test (agm-call) is running" "running audio test refused"
[ ! -e "$ctl/ran" ] && clean && ok "audio test: nothing touched" || bad "audio test"
for kind in link open file; do
    reset pass
    /bin/rm -rf "${base:?}"
    mkdir -p "$fx/elsewhere"
    case "$kind" in
        link) ln -s "$fx/elsewhere" "$base" ;;
        open) mkdir -m 755 "$base" ;;
        file) : >"$base" ;;
    esac
    expect 75 "is not a private directory of ours" "base directory as $kind refused"
    [ ! -e "$ctl/ran" ] && [ -z "$(ls -A "$fx/elsewhere")" ] && ok "$kind: nothing written" || bad "$kind: written"
done
/bin/rm -rf "${base:?}"
reset pass
expect 0 "ok    a" "base directory is created"
[ "$(ls -ld "$base" | cut -c1-10)" = drwx------ ] && ok "base directory is private" || bad "mode of $base"
reset pass
mkdir -p "$base/lock"
echo 1000 >"$base/lock/limit"
echo "$$ $(date +%s)" >"$base/lock/owner"
expect 75 "another run holds the lock" "live lock refused"
[ -f "$base/lock/owner" ] && [ ! -e "$ctl/ran" ] && ok "the other run's lock is left alone" || bad "lock removed"
echo "999999999 $(date +%s)" >"$base/lock/owner"
expect 0 "ok    a" "stale lock is taken over"
reset pass unreachable
expect 75 "unreachable" "unreachable"
reset pass
TARGET='' expect 75 "no ssh target" "not configured"
[ ! -e "$ctl/ssh_calls" ] && ok "no ssh when not configured" || bad "ssh was called"

reset sleep lost
expect 75 "no result" "connection lost in the middle"
gone && ! grep -q AGM_MAC_END "$ctl/remote.out" && ok "lost connection: processes and files gone" || bad "lost: leftovers"
reset sleep
AGM_MAC_TEST_LIMIT=3 expect 75 "time limit of 3s" "time limit"
gone && ok "time limit: processes gone" || bad "limit: leftovers"
reset sleep
(launch ./a) &
caller=$!
for _ in $(seq 1 100); do [ -s "$ctl/pids" ] && break; sleep 0.1; done
kill -KILL "$caller"
wait "$caller" 2>/dev/null
[ -s "$ctl/pids" ] && gone && ok "caller killed: processes and files gone" || bad "caller killed: leftovers"

exit "$fail"
