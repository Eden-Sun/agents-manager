#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
DIR="${WORKFLOW_DIR:-.github/workflows}"

python3 - "$DIR" <<'PY'
import re
import sys
from pathlib import Path

failures = []
seen = 0


def block(lines, start, indent):
    out = []
    for line in lines[start + 1:]:
        if line.strip() and len(line) - len(line.lstrip(" ")) <= indent:
            break
        out.append(line)
    return out


def jobs_of(lines):
    start = next((i for i, line in enumerate(lines) if line.rstrip() == "jobs:"), None)
    if start is None:
        return {}
    body = block(lines, start, 0)
    jobs = {}
    for i, line in enumerate(body):
        match = re.fullmatch(r"  ([A-Za-z0-9_-]+):\s*", line)
        if match:
            jobs[match.group(1)] = block(body, i, 2)
    return jobs


def permissions(lines, indent):
    for i, line in enumerate(lines):
        if re.fullmatch(" " * indent + r"permissions:\s*(.*)", line):
            inline = line.split(":", 1)[1].strip()
            return [inline] if inline else [entry.strip() for entry in block(lines, i, indent) if entry.strip()]
    return None


def grants_write(entries):
    return any(re.search(r"\bwrite\b|write-all", entry) for entry in entries or [])


for path in sorted(Path(sys.argv[1]).glob("*.y*ml")):
    seen += 1
    lines = path.read_text(encoding="utf-8").splitlines()
    top = permissions(lines, 0)
    if top is None:
        failures.append(f"{path.name}: no workflow-level permissions block, so every job gets the repository default")
    elif grants_write(top):
        failures.append(f"{path.name}: workflow-level permissions grant write to every job: {top}")
    jobs = jobs_of(lines)
    writers = [name for name, body in jobs.items() if grants_write(permissions(body, 4))]
    for name in writers:
        text = "\n".join(jobs[name])
        for needle in ("go-daemon-build", "setup-bun", "setup-go", "bun install", "bun run", "go build", "go test"):
            if needle in text:
                failures.append(f"{path.name}: job {name} holds a write token and also runs {needle}")
    if writers or grants_write(top):
        for i, line in enumerate(lines):
            if re.search(r"uses:\s*actions/checkout@", line):
                indent = len(line) - len(line.lstrip(" "))
                step = [line] + block(lines, i, indent - 2 if line.lstrip().startswith("- ") else indent)
                stop = next((n for n, entry in enumerate(step[1:], 1) if entry.lstrip().startswith("- ")), len(step))
                if not any(re.fullmatch(r"\s*persist-credentials:\s*false\s*", entry) for entry in step[:stop]):
                    failures.append(f"{path.name}:{i + 1}: checkout keeps the token in .git/config in a workflow that has a write token")

if seen == 0:
    failures.append(f"no workflow files under {sys.argv[1]}")
for failure in failures:
    print(f"FAIL - {failure}")
if failures:
    sys.exit(1)
print(f"workflow-permissions_test: ok（{seen} 個 workflow）")
PY
