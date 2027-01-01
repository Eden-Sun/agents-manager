#!/usr/bin/env bash
set -euo pipefail
repo="$(cd "$(dirname "$0")/.." && pwd)"
tmp=$(mktemp -d)
trap '/bin/rm -rf "$tmp"' EXIT
mkdir -p "$tmp/scripts" "$tmp/bin"
cp "$repo/scripts/ci-changed-parts.sh" "$tmp/scripts/"
cp "$repo/scripts/ci-rules.tsv" "$tmp/scripts/"
cat > "$tmp/bin/git" <<'SH'
#!/bin/bash
case "$1" in
 merge-base) exit "${CI_TEST_ANCESTOR_RC:-0}" ;;
 -c)
   # diff <full> <tip>: the main-tip side and the PR-head side are scripted separately.
   if [ "${*: -1}" = "$CI_BASE" ]; then
     [ -z "${CI_TEST_DIFF_FAIL_BASE:-}" ] || exit 1
     printf '%s\n' "${CI_TEST_PATHS_BASE:-}"
   else
     printf '%s\n' "$CI_TEST_PATHS"
   fi ;;
 *) exit 90 ;;
esac
SH
chmod +x "$tmp/bin/git"
export CI_BASE=1111111111111111111111111111111111111111 CI_HEAD=2222222222222222222222222222222222222222
export CI_EVENT=pull_request CI_BASE_STATUS="$tmp/status.json"
printf '{"sha":"%s","statuses":[{"context":"ubuntu-ci","state":"success","description":"ob+ops+web+daemon+go 全綠"}]}' "$CI_BASE" > "$CI_BASE_STATUS"
all=$'ob=true\nops=true\nweb=true\ndaemon=true\nlint=true'
run() { (cd "$tmp" && PATH="${AM_CANARY_DIR:+$AM_CANARY_DIR:}$tmp/bin:$PATH" python3 -B "$repo/scripts/ci-pr-parts.py"); }
baseline_ref() { PATH="${AM_CANARY_DIR:+$AM_CANARY_DIR:}$PATH" python3 -B "$repo/scripts/ci-pr-parts.py" --baseline-ref "$CI_BASE_STATUS"; }
check() { local want="$1" actual; want="$want"$'\nops_base='"${3:-}"; export CI_TEST_PATHS="$2"; actual=$(run); [ "$actual" = "$want" ] || { echo "FAIL: $2 → $actual"; exit 1; }; }
check $'ob=false\nops=false\nweb=false\ndaemon=false\nlint=false' docs/readme.md
check $'ob=false\nops=false\nweb=true\ndaemon=false\nlint=false' web/src/x.ts
check "$all" scripts/check.sh "$CI_BASE"
check $'ob=false\nops=false\nweb=false\ndaemon=true\nlint=true' godaemon/internal/db/db.go
check "$all" crates/am-share/src/share/store.rs
check $'ob=false\nops=true\nweb=false\ndaemon=false\nlint=false' scripts/ops/outbox-gc.sh "$CI_BASE"
check $'ob=true\nops=true\nweb=false\ndaemon=false\nlint=false' scripts/chatgpt-consult.sh "$CI_BASE"
check "$all" $'web/src/x.ts\ncrates/am-share/src/share/store.rs'
check "$all" unknown-input
CI_EVENT=schedule check "$all" scripts/ops/outbox-gc.sh
CI_EVENT=workflow_dispatch check "$all" scripts/ops/outbox-gc.sh
CI_TEST_ANCESTOR_RC=1 check "$all" docs/readme.md
CI_BASE=invalid check "$all" docs/readme.md
printf '{"sha":"%s","statuses":[{"context":"ubuntu-ci","state":"failure"}]}' "$CI_BASE" > "$CI_BASE_STATUS"
check "$all" docs/readme.md
printf '{}' > "$CI_BASE_STATUS"
check "$all" docs/readme.md
printf 'invalid' > "$CI_BASE_STATUS"
check "$all" docs/readme.md
printf '{"sha":"%s","statuses":[{"context":"ubuntu-ci","state":"success","description":"docs-only skip（沿用完整成功基準 33333333）"}]}' "$CI_BASE" > "$CI_BASE_STATUS"
[ "$(baseline_ref)" = 33333333 ]
check "$all" docs/readme.md
printf '{"sha":"3333333333333333333333333333333333333333","statuses":[{"context":"ubuntu-ci","state":"success","description":"ob+ops+web+daemon+go 全綠"}]}' > "$CI_BASE_STATUS"
check $'ob=false\nops=false\nweb=false\ndaemon=false\nlint=false' docs/readme.md
check $'ob=false\nops=true\nweb=false\ndaemon=false\nlint=false' scripts/ops/outbox-gc.sh 3333333333333333333333333333333333333333
check $'ob=false\nops=false\nweb=false\ndaemon=false\nlint=false' docs/readme.md
CI_TEST_PATHS_BASE=docs/other.md check $'ob=false\nops=false\nweb=false\ndaemon=false\nlint=false' docs/readme.md
CI_TEST_PATHS_BASE=daemon/src/x.rs check "$all" docs/readme.md
CI_TEST_PATHS_BASE=web/src/x.ts check $'ob=false\nops=true\nweb=true\ndaemon=false\nlint=false' scripts/ops/outbox-gc.sh 3333333333333333333333333333333333333333
CI_TEST_PATHS_BASE=unknown-input check "$all" docs/readme.md
CI_TEST_DIFF_FAIL_BASE=1 check "$all" docs/readme.md
CI_TEST_ANCESTOR_RC=1 CI_TEST_PATHS_BASE=docs/other.md check "$all" docs/readme.md
printf '{"sha":"%s","statuses":[{"context":"ubuntu-ci","state":"success","description":"scoped web+daemon（沿用完整成功基準 33333333）"}]}' "$CI_BASE" > "$CI_BASE_STATUS"
check "$all" docs/readme.md
[ "$(baseline_ref)" = 33333333 ]
printf '{"sha":"%s","statuses":[{"context":"ubuntu-ci","state":"success","description":"scoped ops（沿用完整成功基準 44444444）；go 快取停用"}]}' "$CI_BASE" > "$CI_BASE_STATUS"
[ "$(baseline_ref)" = 44444444 ]
for bad in 'web+daemon（沿用完整成功基準 33333333）' 'scoped foo+bar（沿用完整成功基準 33333333）' 'scoped none+web（沿用完整成功基準 33333333）' 'scoped（沿用完整成功基準 33333333）' 'scoped web+daemon（沿用完整成功基準 3333）' 'foo+bar（沿用完整成功基準 33333333）' 'web+（沿用完整成功基準 33333333）' 'web（沿用完整成功基準 3333）'; do
    printf '{"sha":"%s","statuses":[{"context":"ubuntu-ci","state":"success","description":"%s"}]}' "$CI_BASE" "$bad" > "$CI_BASE_STATUS"
    [ -z "$(baseline_ref)" ] || { echo "FAIL: baseline from $bad"; exit 1; }
done
printf '{"sha":"%s","statuses":[{"context":"ubuntu-ci","state":"failure","description":"scoped web+daemon（沿用完整成功基準 33333333）"}]}' "$CI_BASE" > "$CI_BASE_STATUS"
[ -z "$(baseline_ref)" ]
printf '{"sha":"3333333333333333333333333333333333333333","statuses":[{"context":"ubuntu-ci","state":"success","description":"ob+ops+web+daemon+go 全綠"}]}' > "$CI_BASE_STATUS"
full="$(sed -n 's/^ *desc="\(ob+[^"]*全綠\)"$/\1/p' "$repo/scripts/ops/ubuntu-ci.sh")"
note="$(sed -n 's/^ *reuse_note="\([^"]*\)"$/\1/p' "$repo/scripts/ops/ubuntu-ci.sh")"
[ -n "$full" ] && [ -n "$note" ]
for posted in "$full" "$full$note"; do
    printf '{"sha":"3333333333333333333333333333333333333333","statuses":[{"context":"ubuntu-ci","state":"success","description":"%s"}]}' "$posted" > "$CI_BASE_STATUS"
    [ "$(baseline_ref)" = 3333333333333333333333333333333333333333 ] || { echo "FAIL: no baseline from $posted"; exit 1; }
    check $'ob=false\nops=false\nweb=false\ndaemon=false\nlint=false' docs/readme.md
done
printf '#!/bin/bash\nexit 1\n' > "$tmp/scripts/ci-changed-parts.sh"
check "$all" docs/readme.md
python3 - "$repo/.github/workflows/ci.yml" <<'PY'
import sys
import re
from pathlib import Path
text = Path(sys.argv[1]).read_text()
def job(name):
    return re.split(r'\n  [a-z_]+:\n', text.split('\n  ' + name + ':\n', 1)[1], maxsplit=1)[0]
for name in ('web', 'daemon'):
    block = job(name)
    assert 'if: ${{ always() }}' in block
    assert "needs.parts.result != 'success'" in block
ob, ops = job('ob'), job('ops')
assert 'runs-on: macos-latest' in ob and 'scripts/check.sh ob' in ob and 'check.sh ops' not in ob
assert "if: ${{ needs.parts.outputs.ob == 'true' }}" in ob
assert 'runs-on: ubuntu-latest' in ops
assert "if: ${{ needs.parts.outputs.ops == 'true' }}" in ops
assert 'fetch-depth: 0' in ops
assert 'bun-version: 1.3.14' in ops
assert 'scripts/check.sh ops "$CI_OPS_BASE" "$CI_OPS_MAIN" "$CI_OPS_HEAD"' in ops
assert 'CI_OPS_BASE: ${{ needs.parts.outputs.ops_base }}' in ops
assert 'CI_OPS_MAIN: ${{ github.event.pull_request.base.sha }}' in ops
assert 'CI_OPS_HEAD: ${{ github.event.pull_request.head.sha }}' in ops
web, daemon = job('web'), job('daemon')
assert web.index('scripts/check.sh web-bundle') < web.index('scripts/check.sh web-verify')
assert 'needs: parts\n' in daemon and 'needs.web' not in daemon
assert 'web/dist/index.html' in daemon
assert 'go test -race' in daemon and 'go-daemon-build.sh' in daemon
release = Path(sys.argv[1]).with_name('release.yml').read_text()
for workflow in (text, release):
    assert 'actions/setup-go@' in workflow
    assert 'cargo ' not in workflow and 'rust-toolchain' not in workflow
assert 'go-daemon-build.sh' in release and 'go test' in release
for asset in ('linux-x86_64', 'linux-arm64', 'macos-arm64', 'windows-x64'):
    assert f'asset: {asset}' in release
assert text.count('scripts/check.sh web-bundle') == 1  # one bundle build per run
assert 'workflow_dispatch:' in text and 'schedule:' in text
PY
fx="$tmp/webfx"
mkdir -p "$fx/scripts" "$fx/web" "$fx/bin"
cp "$repo/scripts/check.sh" "$repo/scripts/race-shards.sh" "$fx/scripts/"
cp "$repo/scripts/web-test-shards.sh" "$fx/scripts/"
cat > "$fx/bin/bun" <<'SH'
#!/bin/bash
echo "bun $*" >> "$FX_LOG"
[ "$1" = test ] && [ -n "${FX_TEST_FAIL:-}" ] && exit 1
exit 0
SH
cat > "$fx/bin/bunx" <<'SH'
#!/bin/bash
echo "bunx $*" >> "$FX_LOG"
exit 0
SH
chmod +x "$fx/bin/bun" "$fx/bin/bunx"
export FX_LOG="$fx/log"
: > "$FX_LOG"
(cd "$fx" && PATH="$fx/bin:$PATH" bash scripts/check.sh web-bundle >/dev/null)
[ "$(cat "$FX_LOG")" = $'bun install --frozen-lockfile\nbunx vite build' ] || { echo 'FAIL: web-bundle'; cat "$FX_LOG"; exit 1; }
: > "$FX_LOG"
if (cd "$fx" && FX_TEST_FAIL=1 PATH="$fx/bin:$PATH" bash scripts/check.sh web-verify >/dev/null 2>&1); then echo 'FAIL: web-verify swallowed a red unit test'; exit 1; fi
grep -q '^bun test' "$FX_LOG"
if grep -q 'vite build\|install' "$FX_LOG"; then echo 'FAIL: web-verify rebuilt bundle'; exit 1; fi
echo 'ci-pr-parts: docs/scoped/full selection, diverged main, scoped baselines and web/daemon decoupling passed'
