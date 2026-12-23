#!/bin/bash
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
PASS=0
FAIL=0
. "$HERE/../test-assertions.sh"

CHECK="${TASK_CHECK_SCRIPT:-$ROOT/scripts/check.sh}"
TASK_DIR="${TASK_CHECK_DIR:-$HERE}"

MODES="$(awk '
    /^case "\$\{1:-default\}" in/ { on = 1; next }
    on && /^esac/ { on = 0 }
    on && /^    [a-z][a-z0-9-]*\)/ { sub(/\).*/, ""); gsub(/ /, ""); print }
' "$CHECK")"
equals "check.sh 的模式清單讀得到 changed" "yes" "$(grep -qx changed <<<"$MODES" && echo yes || echo no)"
equals "check.sh 的模式清單讀得到 go" "yes" "$(grep -qx go <<<"$MODES" && echo yes || echo no)"

tasks=0
for f in "$TASK_DIR"/*-task.md; do
    [ -f "$f" ] || continue
    tasks=$((tasks + 1))
    bad=""
    while IFS= read -r mode; do
        [ -n "$mode" ] || continue
        grep -qx -- "$mode" <<<"$MODES" || bad="${bad}${bad:+ }${mode}"
    done < <(grep -oE 'scripts/check\.sh +[a-z][a-z0-9-]*' "$f" | awk '{print $2}' | sort -u)
    equals "${f##*/} 只叫 check.sh 現有的模式" "$bad" ""
done
equals "至少掃到一份 task 文件" "yes" "$([ "$tasks" -gt 0 ] && echo yes || echo no)"

echo "${PASS} passed, ${FAIL} failed"
[ "${FAIL}" -eq 0 ]
