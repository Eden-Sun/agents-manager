#!/usr/bin/env bash
set -u
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
PASS=0
FAIL=0
ok() { echo "ok   - $1"; PASS=$((PASS + 1)); }
bad() { echo "FAIL - $1"; FAIL=$((FAIL + 1)); }

if grep -q '`cargo clippy' "$ROOT/AGENTS.md"; then
  bad "AGENTS.md 還叫人跑 cargo clippy（Rust 已凍結，不應再有這條指令）"
else
  ok "AGENTS.md 不再要求跑 cargo clippy（Rust 凍結）"
fi

if grep -Eq '^ *cargo (clippy|fmt)' "$ROOT/scripts/check.sh"; then
  bad "check.sh 又出現 Rust lint 模式（fmt／clippy 已移除）"
else
  ok "check.sh 沒有 Rust lint 模式"
fi

echo "lint_scope: ${PASS} passed, ${FAIL} failed"
[ "$FAIL" -eq 0 ]
