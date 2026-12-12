#!/usr/bin/env bash
set -u
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
PASS=0
FAIL=0
ok() { echo "ok   - $1"; PASS=$((PASS + 1)); }
bad() { echo "FAIL - $1"; FAIL=$((FAIL + 1)); }

check_sh=$(grep -h '^ *cargo clippy' "$ROOT/scripts/check.sh" | head -1)
case "$check_sh" in
  *"--workspace --exclude agents-manager-desktop"*) ok "check.sh clippy 涵蓋 workspace（不含 desktop）" ;;
  *) bad "check.sh clippy 範圍不是 workspace：$check_sh" ;;
esac

fmt_sh=$(grep -h '^ *cargo fmt' "$ROOT/scripts/check.sh" | head -1)
case "$fmt_sh" in
  *"fmt --all"*) ok "check.sh fmt 涵蓋 workspace" ;;
  *) bad "check.sh fmt 範圍不是 workspace：$fmt_sh" ;;
esac

if grep -q '`cargo clippy' "$ROOT/AGENTS.md"; then
  bad "AGENTS.md 還叫人跑 cargo clippy（Rust 已凍結，不應再有這條指令）"
else
  ok "AGENTS.md 不再要求跑 cargo clippy（Rust 凍結）"
fi

echo "lint_scope: ${PASS} passed, ${FAIL} failed"
[ "$FAIL" -eq 0 ]
