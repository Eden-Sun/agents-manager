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
check "go" "godaemon/internal/db/db.go"
check "go" "godaemon/internal/schemaguard/migrate.go"
check "full" "somewhere/unknown.rs"
check "go" "godaemon/contract/fixtures/scope_matrix.json"
check "go" "godaemon/internal/quota/quota.go"
check "go" "godaemon/cmd/agents-managerd-go/main.go"
check "go" "godaemon/internal/webui/dist/.gitkeep"
check "go" "godaemon/README.md"
check "go" "godaemon/internal/lifecycle/setup/assets/child_agent_rules.md"
check "web go" "godaemon/internal/server/server.go" "web/src/a.ts"
check "go" "godaemon/go.sum"
check "web" "web/src/store/store.ts"
check "go" "godaemon/internal/supervisor/store/store.go"
check "ops" "scripts/ops/daemon-swap.sh"
check "ops go" "scripts/agm.py"
check "ob" "scripts/ob.py"
check "ops" ".claude/skills/verify/SKILL.md"
check "web ops ob go" "web/src/a.ts" "scripts/check.sh"
check "full" "web/src/a.ts" "somewhere/unknown.txt"
check "" ""
check "go" "docs/goals/agm-supervisor-persona.md"
check "go" "docs/goals/agm-responder-persona.md"
check "" "docs/goals/other-goal.md"
check "go" "docs/openapi/core.json"
check "ops ob" "scripts/chatgpt-consult.sh"
check "ob" "scripts/chatgpt-consult.mjs"

check "web ops ob go" "scripts/check.sh"
check "web ops ob go" "scripts/race-shards.sh"
check "ops" "scripts/ops/lint-shell-vars.sh"
check "ops" "scripts/ops/codex-release-task.md"
check "ops go" "scripts/ops/release-triage-task.md"
check "go" "godaemon/internal/hosts/baseline/baseline.go"
check "go" "godaemon/internal/herdrshim/assets/herdr.sh"
check "ops go" "scripts/ops/fixtures/patrol-runtime.json"
check "ops" "scripts/ops/README.md"
check "ops" "scripts/ops/browser-gc-task.md"
check "web go" "web/src/lib/__fixtures__/codex-0.155-draft.ansi"
check "go" "godaemon/internal/supervisor/roles/roles.go"
check "ops go" "ops/host-baseline/baseline.toml"
check "ops go" "scripts/ops/host-baseline-sync-mac-verify.sh"
check "web" "web/src/lib/outboxList.ts"
check "web go" "web/src/lib/__fixtures__/codex-async-screen-cases.json"
check "web go" "web/src/lib/__fixtures__/codex-async-ordinary-menu.txt"
check "web go" "web/src/lib/__fixtures__/other.json"

check "" "docs/SPEC.md"
check "full" "docs/SPEC.md" "somewhere/unknown.rs"
check "ops" "docs/SPEC.md" "scripts/ops/README.md"
check "ops" "AGENTS.md"
check "ops" "AGENTS.md" "docs/SPEC.md"
check "" "README.md"

for f in web/vite.config.ts web/tsconfig.app.json web/tsconfig.json web/tsconfig.node.json web/package.json web/bun.lock web/bunfig.toml web/test/node-test-shim.ts web/index.html web/public/x.svg; do
    check "web" "$f"
done

if [ "$fail" = 0 ]; then echo "ci-changed-parts: OK"; fi
exit "$fail"
