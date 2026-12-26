#!/usr/bin/env bash
set -uo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
. "$HERE/ops/ops-test-guard.sh"
ops_test_guard

fx="$(mktemp -d "${TMPDIR:-/tmp}/web-shards-test.XXXXXX")" || exit 1
trap '/bin/rm -rf "${fx:?}"' EXIT
mkdir -p "$fx/scripts" "$fx/web" "$fx/bin"
cp "$HERE/web-test-shards.sh" "$fx/scripts/"
cat >"$fx/bin/bun" <<SH
#!/bin/bash
shard=1
case "\$2" in --shard=*) shard="\${2#--shard=}"; shard="\${shard%/*}" ;; esac
echo "\$\$" >>"$fx/pids.\$shard"
case "\$(cat "$fx/mode.\$shard" 2>/dev/null)" in
    grow) exec perl -e 'my \$x = "a" x (200 * 1024 * 1024); sleep 30' ;;
    flaky) if [ "\$(wc -l <"$fx/pids.\$shard")" -lt 2 ]; then echo "(fail) once"; exit 1; fi ;;
esac
echo "Ran 1 tests across 1 files."
SH
chmod +x "$fx/bin/bun"

fail=0
ok() { echo "ok   - $*"; }
bad() { echo "FAIL - $*" >&2; fail=1; sed 's/^/    | /' "$fx/out.log" >&2; }
run() {
    /bin/rm -f "$fx"/pids.*
    rc=0
    start=$SECONDS
    PATH="$fx/bin:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$PATH" CHECK_WEB_SHARDS="$1" WEB_TEST_MEM_CAP_MB="$2" \
        WEB_FLAKE_LOG="$fx/flakes.tsv" bash "$fx/scripts/web-test-shards.sh" >"$fx/out.log" 2>&1 || rc=$?
    took=$((SECONDS - start))
}
runs() { wc -l <"$fx/pids.$1" | tr -d ' '; }
dead() {
    local p
    for p in $(cat "$fx"/pids.*); do
        kill -0 "$p" 2>/dev/null && return 1
    done
    return 0
}

echo grow >"$fx/mode.2"
run 3 100
if [ "$rc" != 0 ] && [ "$took" -lt 20 ] && grep -q '!! shard 2/3 killed: RSS [0-9]* MB is over the 100 MB cap' "$fx/out.log"; then
    ok "a shard over the cap is killed and named"
else
    bad "over the cap: exit $rc after ${took}s"
fi
[ "$(runs 2)" = 1 ] && ok "not retried" || bad "shard 2 ran $(runs 2) times"
[ "$(grep -c '^Ran ' "$fx/out.log")" = 2 ] && ok "the other shards finish" || bad "other shards"
dead && ok "no process left" || bad "a process is still alive"

run 1 100
echo grow >"$fx/mode.1"
run 1 100
if [ "$rc" != 0 ] && [ "$took" -lt 20 ] && grep -q '!! shard 1/1 killed' "$fx/out.log" && dead; then
    ok "single-process run is capped too"
else
    bad "single process: exit $rc after ${took}s"
fi

/bin/rm -f "$fx"/mode.*
echo flaky >"$fx/mode.1"
run 2 4096
if [ "$rc" = 0 ] && [ "$(runs 1)" = 2 ] && ! grep -q killed "$fx/out.log"; then
    ok "an ordinary red shard is still retried"
else
    bad "flaky: exit $rc"
fi
/bin/rm -f "$fx"/mode.*
run 1 4096
[ "$rc" = 0 ] && ok "single-process run under the cap passes" || bad "single under cap: exit $rc"

exit "$fail"
