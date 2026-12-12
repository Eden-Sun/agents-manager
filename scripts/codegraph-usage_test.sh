#!/usr/bin/env bash
set -euo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# canary-gap: PATH 原樣繼承；只用 python 標準庫。
python3 -B - "$HERE/codegraph-usage.py" <<'PY'
import datetime as dt, importlib.util, json, sys, tempfile
from pathlib import Path
spec = importlib.util.spec_from_file_location('cgu', sys.argv[1])
m = importlib.util.module_from_spec(spec); spec.loader.exec_module(m)
cases = [
    ('mcp__codegraph__codegraph_explore', '{}', 'codegraph'),
    ('Bash', 'codegraph callers foo', 'codegraph'),
    ('Bash', 'cd x && rtk grep -n foo a.rs', 'grep'),
    ('exec', 'rg foo', 'grep'),
    ('Bash', 'sed -n 1,20p a.rs', 'read'),
    ('Read', '{}', 'read'),
    ('Bash', 'cargo build', None),
    ('Bash', 'codegraph sync', None),  # 維護索引不算查詢
    ('Edit', '{}', None),
]
bad = [(t, x, want, m.classify(t, x)) for t, x, want in cases if m.classify(t, x) != want]
bots = [('/home/ubuntu/project/agents-manager', 'main'),
        ('/home/ubuntu/project/agents-manager/.claude/worktrees/hkc0c-codegraph', 'hkc0c-codegraph'),
        ('/home/ubuntu/project/am-wt-dur', 'am-wt-dur'), ('', '?')]
bad += [(c, '', w, m.bot_of(c)) for c, w in bots if m.bot_of(c) != w]
with tempfile.TemporaryDirectory() as directory:
    root = Path(directory)
    project = root / "project"
    preserved = project / "session.preserved-01ARZ3NDEKTSV4RRFFQ69G5FAV" / "nested"
    preserved.mkdir(parents=True)
    ordinary = project / "session.preserved-81ARZ3NDEKTSV4RRFFQ69G5FAV"
    ordinary.mkdir()
    record = {"timestamp": dt.datetime.now(dt.timezone.utc).isoformat(),
              "message": {"content": [{"type": "tool_use", "name": "Read", "input": {"file_path": "fixture"}}]}}
    for path in (project / "live.jsonl", ordinary / "ordinary.jsonl", preserved / "nested.jsonl",
                 project / "session.jsonl.preserved-01ARZ3NDEKTSV4RRFFQ69G5FAV"):
        path.write_text(json.dumps(record) + "\n")
    m.CLAUDE_ROOTS = [str(root)]
    m.CODEX_ROOTS = []
    m.GROK_GLOB = str(root / "no-grok")
    m.AGY_HISTORY = str(root / "no-agy")
    assert sorted(call.session for call in m.collect(1)[0]) == ["live.jsonl", "ordinary.jsonl"]
for b in bad:
    print('FAIL: classify%r want %r got %r' % (b[:2], b[2], b[3]))
sys.exit(1 if bad else 0)
PY
echo "ok   - codegraph-usage classify"
