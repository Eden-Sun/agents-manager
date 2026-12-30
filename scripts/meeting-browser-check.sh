#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/../godaemon"
browsers="${AGENT_BROWSER_DIR:-$HOME/.agent-browser/browsers}"
[ -d "$browsers" ] || { echo "meeting-browser-check: no Chrome for Testing in $browsers (agent-browser install)" >&2; exit 76; }
bwrap --unshare-pid --unshare-net --ro-bind / / --proc /proc true 2>/dev/null || { echo "meeting-browser-check: bwrap cannot isolate here" >&2; exit 76; }
work="$(mktemp -d)"
trap 'rm -rf "${work:?}"' EXIT
nice -n 10 go test -c ${MEETING_TEST_RACE:+-race} -o "$work/joiner.test" ./internal/meeting/joiner
bwrap --die-with-parent --unshare-pid --unshare-net --unshare-ipc --ro-bind / / --dev /dev --proc /proc \
    --tmpfs /run --tmpfs /var/tmp --tmpfs /tmp --tmpfs "$HOME" \
    --ro-bind "$browsers" "$browsers" --ro-bind "$work" /tmp/bin --ro-bind "$PWD/internal/meeting/joiner" /tmp/pkg --chdir /tmp/pkg \
    env -i HOME="$HOME" LANG=C.UTF-8 PATH=/usr/bin:/bin MEETING_BROWSER_REQUIRED=1 AGM_MEETING_MEASURE="${AGM_MEETING_MEASURE:-}" AGM_MEETING_GAIN_MEASURE="${AGM_MEETING_GAIN_MEASURE:-}" \
    /tmp/bin/joiner.test -test.timeout "${MEETING_TEST_TIMEOUT:-10m}" "$@" </dev/null
