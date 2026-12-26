#!/usr/bin/env bash
set -uo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
. "$HERE/ops/ops-test-guard.sh"
ops_test_guard
unset AGM_BUN_CAPPED AGM_BUN_SCOPED AGM_BUN_CAP_MARK WEB_TEST_MEM_CAP_MB

fx="$(mktemp -d "${TMPDIR:-/tmp}/bun-cap.XXXXXX")" || exit 1
trap '/bin/rm -rf "${fx:?}"' EXIT
mkdir -p "$fx/bots/b1/bin" "$fx/fake" "$fx/pkg/sub"
shim="$HERE/../godaemon/internal/herdrshim/assets/bun.sh"
cp "$shim" "$fx/bots/b1/bin/bun"
cp "$shim" "$fx/bots/b1/bin/bunx"
chmod +x "$fx/bots/b1/bin/"*
for n in bun bunx; do
    cat >"$fx/fake/$n" <<'SH'
#!/bin/bash
if [ "$1" = -e ] && [ -n "${AGM_SCRIPT:-}" ]; then
    case "$AGM_SCRIPT" in t) echo "FOO=1 bun test src" ;; build) echo "vite build && echo bun testing" ;; esac
    exit 0
fi
echo "args:$* capped:${AGM_BUN_CAPPED:-0} pid:$$"
case "$*" in *stdin*) cat ;; *exit7*) exit 7 ;; *hang*) exec sleep 20 ;; esac
SH
    chmod +x "$fx/fake/$n"
done
echo '{"scripts":{}}' >"$fx/pkg/package.json"

fail=0
ok() { echo "ok   - $*"; }
bad() { echo "FAIL - $*" >&2; fail=1; sed 's/^/    | /' "$fx/out.log" >&2; }
shimmed() { (cd "$fx/pkg/sub" && PATH="$fx/bots/b1/bin:$fx/fake:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$PATH" "$@") >"$fx/out.log" 2>&1; }
capped_is() {
    local want="$1" rc=0
    shift
    shimmed "$@" || rc=$?
    if grep -q "capped:$want " "$fx/out.log"; then ok "capped=$want: $*"; else bad "capped=$want: $* (exit $rc)"; fi
}

capped_is 1 bun test
capped_is 1 bun --smol test some-file
capped_is 1 bun --cwd .. run t
capped_is 1 bun run t
capped_is 1 bun t
capped_is 1 bunx bun test
capped_is 1 bun x bun test
capped_is 0 bun run build
capped_is 0 bun run dev
capped_is 0 bun install
capped_is 0 bun build test
capped_is 0 bun -e test
capped_is 0 bun vite test
capped_is 0 bunx vite test

mkdir -p "$fx/earlier" "$fx/home/.bun/bin"
printf '#!/bin/sh\necho earlier\n' >"$fx/earlier/bun"
printf '#!/bin/sh\necho from-home\n' >"$fx/home/.bun/bin/bun"
chmod +x "$fx/earlier/bun" "$fx/home/.bun/bin/bun"
PATH="$fx/earlier:$fx/bots/b1/bin:$fx/fake:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$PATH" "$fx/bots/b1/bin/bun" install >"$fx/out.log" 2>&1
grep -q '^args:install' "$fx/out.log" && ok "by its path, runs the bun behind it on PATH" || bad "picked a bun ahead of itself"
HOME="$fx/home" PATH="$fx/earlier:${AM_CANARY_DIR:+$AM_CANARY_DIR:}/usr/bin:/bin" "$fx/bots/b1/bin/bun" install >"$fx/out.log" 2>&1
grep -qx from-home "$fx/out.log" && ok "off PATH, runs the installed bun" || bad "picked the PATH bun while off PATH"

rc=0
shimmed bun test exit7 || rc=$?
[ "$rc" = 7 ] && ok "exit code passes through" || bad "exit $rc, want 7"
echo from-stdin | shimmed bun test stdin
grep -qx from-stdin "$fx/out.log" && ok "stdin passes through" || bad "stdin"

(cd "$fx/pkg" && PATH="$fx/bots/b1/bin:$fx/fake:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$PATH" exec bun test hang) >"$fx/out.log" 2>&1 &
caller=$!
for _ in $(seq 1 50); do grep -q pid: "$fx/out.log" 2>/dev/null && break; sleep 0.1; done
if grep -q "pid:$caller\$" "$fx/out.log"; then ok "bun keeps the caller's pid"; else bad "pid differs from $caller"; fi
kill -TERM "$caller"
rc=0
wait "$caller" || rc=$?
[ "$rc" = 143 ] && ok "a signal reaches bun" || bad "exit $rc after TERM"

real="$(command -v bun || true)"
if [ -z "$real" ]; then
    echo "skip - no real bun here"
    exit "$fail"
fi
mkdir -p "$fx/t"
cat >"$fx/t/pass.test.ts" <<'TS'
import { test } from 'bun:test'
test('passes', () => {})
TS
cat >"$fx/t/red.test.ts" <<'TS'
import { expect, test } from 'bun:test'
test('red', () => expect(1).toBe(2))
TS
cat >"$fx/t/big.test.ts" <<'TS'
import { test } from 'bun:test'
const held: Uint8Array[] = []
test('grows to 300 MB', async () => {
  for (let i = 0; i < 30; i++) held.push(new Uint8Array(10 * 1024 * 1024).fill(1))
  await new Promise((resolve) => setTimeout(resolve, 8000))
}, 20000)
TS
real_run() {
    local cap="$1" file="$2" start=$SECONDS
    rc=0
    (cd "$fx/t" && PATH="$fx/bots/b1/bin:${AM_CANARY_DIR:+$AM_CANARY_DIR:}$PATH" WEB_TEST_MEM_CAP_MB="$cap" timeout 40 bun test "./$file") >"$fx/out.log" 2>&1 || rc=$?
    took=$((SECONDS - start))
}
real_run 150 big.test.ts
if [ "$rc" != 0 ] && [ "$rc" != 124 ] && [ "$took" -lt 7 ] && [ "$(grep -c 'bun test used more than 150 MB and was killed; a failing assert on a DOM node' "$fx/out.log")" = 1 ]; then
    ok "a real test past the cap is stopped with the message (exit $rc)"
else
    bad "over the cap: exit $rc after ${took}s"
fi
real_run 600 pass.test.ts
[ "$rc" = 0 ] && ! grep -q 'used more than' "$fx/out.log" && ok "a passing test exits 0" || bad "passing test: exit $rc"
real_run 600 red.test.ts
[ "$rc" = 1 ] && ! grep -q 'used more than' "$fx/out.log" && ok "a failing test keeps exit 1" || bad "red test: exit $rc"

exit "$fail"
