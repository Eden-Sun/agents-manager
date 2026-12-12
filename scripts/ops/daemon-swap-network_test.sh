#!/bin/bash
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
. "$HERE/ops-test-guard.sh"
ops_test_guard
TEST_HOME="$(mktemp -d "${TMPDIR:-/tmp}/daemon-swap-network-test.XXXXXX")"
trap '/bin/rm -rf "$TEST_HOME"' EXIT
PATH="${AM_CANARY_DIR:+$AM_CANARY_DIR:}$PATH" HOME="$TEST_HOME" PYTHONDONTWRITEBYTECODE=1 python3 -B "$HERE/daemon-swap-network_test.py"
