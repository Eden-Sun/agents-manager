#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

fail=0
check() {
    local want="$1" got
    shift
    got="$(printf '%s\n' "$@" | bash scripts/ci-changed-parts.sh | tr '\n' ' ' | sed 's/ $//')"
    if [ "$got" != "$want" ]; then
        printf 'FAIL: %s → got [%s] want [%s]\n' "$*" "$got" "$want" >&2
        fail=1
    fi
}

check "" "docs/FRONTEND.md" "README.md"
check "" "docs/API.md"
check "go" "godaemon/go.mod"
check "full" "crates/am-base/src/db.rs"
check "full" "crates/am-base/src/db/schema_guard.rs"
check "full" "daemon/src/bot_scope_matrix.rs"
check "go" "godaemon/contract/fixtures/scope_matrix.json"
check "full" "crates/am-base/src/quota.rs"
check "full" "crates/am-base/src/quota_grok.rs"
check "go" "godaemon/cmd/agents-managerd-go/main.go"
check "go" "godaemon/internal/webui/dist/.gitkeep"
check "" "godaemon/README.md"
check "web go" "godaemon/internal/server/server.go" "web/src/a.ts"
check "full" "godaemon/go.sum" "daemon/src/api.rs"
check "web" "web/src/store/store.ts"
check "full" "crates/am-supervisor/src/supervisor/store.rs"
check "full" "daemon/src/main.rs"
check "full" "daemon/src/api.rs"
check "full" "Cargo.lock"
check "full" "Cargo.toml"
check "ops" "scripts/ops/daemon-swap.sh"
check "ops go" "scripts/agm.py"
check "ob" "scripts/ob.py"
check "ops" ".claude/skills/verify/SKILL.md"
check "web ops ob go" "web/src/a.ts" "scripts/check.sh"
check "full" "web/src/a.ts" "somewhere/unknown.txt"
check "full" "xtask/src/main.rs"
check "" ""
check "go" "docs/goals/agm-supervisor-persona.md"
check "go" "docs/goals/agm-responder-persona.md"
check "" "daemon/src/release_triage/fixtures/claude_2.1.276-278.md"
check "" "crates/am-base/src/release_triage/fixtures/claude_2.1.276-278.md"
check "" "docs/goals/other-goal.md"
check "go" "docs/openapi/core.json"
check "ops ob" "scripts/chatgpt-consult.sh"
check "ob" "scripts/chatgpt-consult.mjs"

check "web ops ob go" "scripts/check.sh"
check "web ops ob go" "scripts/race-shards.sh"
check "ops" "scripts/ops/lint-shell-vars.sh"
check "ops" "scripts/ops/codex-release-task.md"
check "ops go" "scripts/ops/release-triage-task.md"
check "full" "crates/am-base/src/host_baseline/apply.rs"
check "full" "crates/am-base/src/herdr_shim.rs"
check "full" "crates/am-base/src/shim_refresh.rs"
check "ops go" "scripts/ops/fixtures/patrol-runtime.json"
check "ops" "scripts/ops/README.md"
check "ops" "scripts/ops/browser-gc-task.md"
check "full" "crates/am-lifecycle/src/lifecycle/fixtures/codex-0.155-draft.ansi"
check "full" "crates/am-supervisor/src/supervisor/roles.rs"
check "full" "crates/am-supervisor/src/mission/store.rs"
check "ops go" "ops/host-baseline/baseline.toml"
check "ops go" "scripts/ops/host-baseline-sync-mac-verify.sh"
check "web" "web/src/lib/outboxList.ts"
check "web go" "web/src/lib/__fixtures__/codex-async-screen-cases.json"
check "web go" "web/src/lib/__fixtures__/codex-async-ordinary-menu.txt"
check "web go" "web/src/lib/__fixtures__/other.json"

check "" "docs/SPEC.md"
check "full" "docs/SPEC.md" "daemon/src/main.rs"
check "ops" "docs/SPEC.md" "scripts/ops/README.md"
check "ops" "AGENTS.md"
check "ops" "AGENTS.md" "docs/SPEC.md"
check "" "README.md"

for f in web/vite.config.ts web/tsconfig.app.json web/tsconfig.json web/tsconfig.node.json web/package.json web/bun.lock web/bunfig.toml web/test/node-test-shim.ts web/index.html web/public/x.svg; do
    check "web" "$f"
done

if [ "$fail" = 0 ]; then echo "ci-changed-parts: OK"; fi
exit "$fail"
