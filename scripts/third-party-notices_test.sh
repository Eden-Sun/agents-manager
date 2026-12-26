#!/usr/bin/env bash
set -euo pipefail
root="$(cd "$(dirname "$0")/.." && pwd)"
PATH="${AM_CANARY_DIR:+$AM_CANARY_DIR:}$PATH" python3 -B - "$root/scripts/third-party-notices.py" <<'PY'
import importlib.util, sys
spec = importlib.util.spec_from_file_location("notices", sys.argv[1])
n = importlib.util.module_from_spec(spec)
spec.loader.exec_module(n)
doc = "### a 1\n\n~~~~\n### hidden 1\n~~~~\n\n### b 2\n"
assert n.missing(doc, {"a 1", "b 2"}) == []
assert n.missing(doc, {"a 2", "hidden 1", "b 2"}) == ["a 2", "hidden 1"]
PY
echo "third-party-notices: ok"
