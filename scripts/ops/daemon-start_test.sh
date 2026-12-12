#!/usr/bin/env bash
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
. "$HERE/ops-test-guard.sh"
ops_test_guard
PATH="${AM_CANARY_DIR:+$AM_CANARY_DIR:}/usr/bin:/bin" PYTHONDONTWRITEBYTECODE=1 python3 -B "$HERE/daemon-start_test.py"
