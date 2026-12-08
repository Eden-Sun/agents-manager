//! 一般 bot principal 對「全部路由」的範圍表（#790–#812 那一族）。
//!
//! 路由從 [`crate::api::router`] 的 Debug 列出來，不手抄。每條用 Bot A 的 token 打，
//! 路徑上的 bot／project 屬於 Bot B（沒有列的 id 用固定的外國 id）。
//! 允許表沒有這一列、或多一列沒打到，測試就失敗。
//!
//! `open_leak`：政策是 403，但這一輪實測仍放行（不是 401／403／404）。
//! `Some("")` 是還沒有票的洩漏。已決定允許的例外用 `allow_rule` 附理由；
//! 已封鎖的列寫成 `UserOnly`（403 `user_only`）、`RoleRequired`（403 `role_required`）、
//! `Forbidden`、`Unauthorized` 或 404，不再標洩漏。
//! bot 自己的 hook、relay、build-slots，以及跨 bot 的 `POST /api/bots/{id}/prompt`，表上是允許。

use super::*;
use axum::http::StatusCode;

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Expect {
    /// 允許：不是 401／403／404（含 2xx、400、409、415、422、5xx）。
    Allow,
    /// 403，不限 reason（資源閘或尚未細分）。
    Forbidden,
    /// 403，body reason 是 `user_only`。
    UserOnly,
    /// 403，body reason 是 `role_required`。
    RoleRequired,
    /// 401; the websocket handshake requires the UI token.
    Unauthorized,
    /// 404。
    NotFound,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Decision {
    Allowed,
    Denied,
    Pending,
}

struct Rule {
    method: &'static str,
    /// router 上的樣板，例如 `/api/bots/{id}`。
    path: &'static str,
    expect: Expect,
    /// `Some(票號)` 或 `Some("")`（無票）＝政策 403，現況仍允許。
    open_leak: Option<&'static str>,
    /// Explicit reason for a reviewed Bot allow or a still-pending decision.
    rationale: Option<&'static str>,
    /// Policy decision may differ from this Bot-A-to-B probe's expected response for scoped access.
    decision: Option<Decision>,
}

fn rule(method: &'static str, path: &'static str, expect: Expect, open_leak: Option<&'static str>) -> Rule {
    Rule { method, path, expect, open_leak, rationale: None, decision: None }
}

fn allow_rule(method: &'static str, path: &'static str, rationale: &'static str) -> Rule {
    Rule { method, path, expect: Expect::Allow, open_leak: None, rationale: Some(rationale), decision: Some(Decision::Allowed) }
}

/// The route is available to ordinary Bots only within the named scope; the Bot-A-to-B probe must deny.
fn scoped_allow_rule(method: &'static str, path: &'static str, rationale: &'static str) -> Rule {
    Rule { method, path, expect: Expect::Forbidden, open_leak: None, rationale: Some(rationale), decision: Some(Decision::Allowed) }
}

/// The route is intentionally limited to a different principal class, so an ordinary Bot must deny.
fn principal_allow_rule(method: &'static str, path: &'static str, rationale: &'static str) -> Rule {
    Rule { method, path, expect: Expect::Forbidden, open_leak: None, rationale: Some(rationale), decision: Some(Decision::Allowed) }
}

fn deny_rule(method: &'static str, path: &'static str, expect: Expect, rationale: &'static str) -> Rule {
    Rule { method, path, expect, open_leak: None, rationale: Some(rationale), decision: Some(Decision::Denied) }
}

fn rules() -> Vec<Rule> {
    vec![
        deny_rule("GET", "/api/session", Expect::Forbidden, "This loopback bootstrap returns the shared UI token to browsers; Bot and Service principals must not receive it."),
        allow_rule("GET", "/api/healthz", "Unauthenticated liveness probe (#2036): returns only ok, the DB probe latency, or a DB error string; no user, bot, or host state."),
        rule("GET", "/api/bots/{id}/credential/rotate", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/credential/rotate", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/credential/rotate", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/credential/rotate", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/credential/rotate", Expect::Forbidden, None),
        rule("GET", "/api/supervisor", Expect::RoleRequired, None),
        principal_allow_rule("POST", "/api/services/daemon-swap/restart-window", "This operation is allowed only to the daemon-swap Service principal; a Bot credential must be rejected."),
        rule("GET", "/api/fs/dirs", Expect::Forbidden, None),
        rule("POST", "/api/fs/dirs", Expect::UserOnly, None),
        rule("GET", "/api/supervisor/persona", Expect::RoleRequired, None),
        deny_rule("PUT", "/api/supervisor/persona", Expect::RoleRequired, "Persona is supervisory configuration; only User or a registered AGM role may change it."),
        rule("GET", "/api/judge/shadow", Expect::UserOnly, None),
        allow_rule("POST", "/api/judge/collision-check", "A Bot asks whether its own claim overlaps other work in its own project (#1330); the handler takes the project from the verified caller, never from the body, and only records a ledger row or a hint."),
        rule("POST", "/api/services/daemon-swap/probe/{id}", Expect::Forbidden, None),
        rule("GET", "/api/bots/{id}/terminal", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/terminal", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/terminal", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/terminal", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/terminal", Expect::Forbidden, None),
        rule("GET", "/api/bots/{id}/composer-draft", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/composer-draft", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/composer-draft", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/composer-draft", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/composer-draft", Expect::Forbidden, None),
        rule("GET", "/api/supervisor/approvals", Expect::RoleRequired, None),
        allow_rule("POST", "/api/supervisor/approvals", "A Bot may request its own approval; requester_claim binds the request to that Bot and decisions remain AGM-role-only (#799)."),
        rule("POST", "/api/hosts/{name}/identities/{identity}/login", Expect::Forbidden, None),
        rule("POST", "/api/hosts/{name}/identities/{identity}/recheck", Expect::Forbidden, None),
        rule("DELETE", "/api/hosts/{name}/shell-identities/{identity}", Expect::UserOnly, None),
        rule("GET", "/api/bots/{id}/scratchpad", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/scratchpad", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/scratchpad", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/scratchpad", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/scratchpad", Expect::Forbidden, None),
        rule("GET", "/api/bots/{id}/attachments", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/attachments", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/attachments", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/attachments", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/attachments", Expect::Forbidden, None),
        rule("GET", "/api/claude-update/review", Expect::UserOnly, None),
        rule("POST", "/api/claude-update/review", Expect::UserOnly, None),
        rule("POST", "/relay/spawn/abort", Expect::Allow, None),
        rule("GET", "/api/bots/{id}/local-image", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/local-image", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/local-image", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/local-image", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/local-image", Expect::Forbidden, None),
        rule("GET", "/api/bots/{id}/abort", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/abort", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/abort", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/abort", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/abort", Expect::Forbidden, None),
        rule("GET", "/api/model-mode", Expect::UserOnly, None),
        rule("PUT", "/api/model-mode", Expect::UserOnly, None),
        allow_rule("GET", "/api/settings/time-zone", "使用者時區是唯讀資訊（bot 的指示與 CLI 時區用），bot 可讀。"),
        rule("PUT", "/api/settings/time-zone", Expect::UserOnly, None),
        rule("GET", "/api/settings/auto-update", Expect::UserOnly, None),
        rule("PUT", "/api/settings/auto-update", Expect::UserOnly, None),
        rule("GET", "/api/settings/external-access", Expect::UserOnly, None),
        rule("PUT", "/api/settings/external-access", Expect::UserOnly, None),
        rule("GET", "/api/bots/update-restart", Expect::UserOnly, None),
        rule("POST", "/api/bots/update-restart", Expect::UserOnly, None),
        rule("DELETE", "/api/bots/update-restart", Expect::UserOnly, None),
        rule("GET", "/api/codex/stop-hook", Expect::UserOnly, None),
        rule("POST", "/api/codex/stop-hook/trust", Expect::UserOnly, None),
        rule("GET", "/api/push/vapid-key", Expect::UserOnly, None),
        rule("GET", "/api/push/subscriptions", Expect::UserOnly, None),
        rule("POST", "/api/push/subscriptions", Expect::UserOnly, None),
        rule("DELETE", "/api/push/subscriptions", Expect::UserOnly, None),
        rule("POST", "/api/push/test", Expect::UserOnly, None),
        rule("GET", "/api/push/settings", Expect::UserOnly, None),
        rule("PUT", "/api/push/settings", Expect::UserOnly, None),
        rule("POST", "/api/push/presence", Expect::UserOnly, None),
        rule("GET", "/api/build/remote", Expect::UserOnly, None),
        rule("PUT", "/api/build/remote", Expect::UserOnly, None),
        rule("GET", "/api/projects/{id}/peers", Expect::Forbidden, None),
        rule("POST", "/api/projects/{id}/peers", Expect::Forbidden, None),
        rule("PUT", "/api/projects/{id}/peers", Expect::Forbidden, None),
        rule("PATCH", "/api/projects/{id}/peers", Expect::Forbidden, None),
        rule("DELETE", "/api/projects/{id}/peers", Expect::Forbidden, None),
        scoped_allow_rule("GET", "/api/projects/{id}/lineage", "Session lineage (#1943) is readable by any Bot of the same project; another project's path is refused by the project-tree scope."),
        scoped_allow_rule("POST", "/api/projects/{id}/lineage", "Session lineage (#1943) writes are limited in the handler to the same project's expert manager, acting deputy, AGM role, or a top-level Bot of a parent_child project; another project's path is refused by the project-tree scope."),
        rule("PUT", "/api/projects/{id}/lineage", Expect::Forbidden, None),
        rule("PATCH", "/api/projects/{id}/lineage", Expect::Forbidden, None),
        rule("DELETE", "/api/projects/{id}/lineage", Expect::Forbidden, None),
        scoped_allow_rule("GET", "/api/projects/{id}/lineage/stats", "Session lineage stats (#1943) is readable by any Bot of the same project; another project's path is refused by the project-tree scope."),
        rule("POST", "/api/projects/{id}/lineage/stats", Expect::Forbidden, None),
        rule("PUT", "/api/projects/{id}/lineage/stats", Expect::Forbidden, None),
        rule("PATCH", "/api/projects/{id}/lineage/stats", Expect::Forbidden, None),
        rule("DELETE", "/api/projects/{id}/lineage/stats", Expect::Forbidden, None),
        rule("GET", "/api/projects/{id}/lineage/advance", Expect::Forbidden, None),
        scoped_allow_rule("POST", "/api/projects/{id}/lineage/advance", "Session lineage (#1943) writes are limited in the handler to the same project's expert manager, acting deputy, AGM role, or a top-level Bot of a parent_child project; another project's path is refused by the project-tree scope."),
        rule("PUT", "/api/projects/{id}/lineage/advance", Expect::Forbidden, None),
        rule("PATCH", "/api/projects/{id}/lineage/advance", Expect::Forbidden, None),
        rule("DELETE", "/api/projects/{id}/lineage/advance", Expect::Forbidden, None),
        rule("GET", "/api/projects/{id}/lineage/retire", Expect::Forbidden, None),
        scoped_allow_rule("POST", "/api/projects/{id}/lineage/retire", "Session lineage (#1943) writes are limited in the handler to the same project's expert manager, acting deputy, AGM role, or a top-level Bot of a parent_child project; another project's path is refused by the project-tree scope."),
        rule("PUT", "/api/projects/{id}/lineage/retire", Expect::Forbidden, None),
        rule("PATCH", "/api/projects/{id}/lineage/retire", Expect::Forbidden, None),
        rule("DELETE", "/api/projects/{id}/lineage/retire", Expect::Forbidden, None),
        scoped_allow_rule("GET", "/api/projects/{id}/ledger", "Ledger (#1862 Phase 1) reads are open to any Bot of the same project; writes are limited in the handler to the project's management entry (expert manager, acting deputy, parent_child top-level Bot) or the User; another project's path is refused by the project-tree scope."),
        scoped_allow_rule("POST", "/api/projects/{id}/ledger", "Ledger (#1862 Phase 1) reads are open to any Bot of the same project; writes are limited in the handler to the project's management entry (expert manager, acting deputy, parent_child top-level Bot) or the User; another project's path is refused by the project-tree scope."),
        rule("PUT", "/api/projects/{id}/ledger", Expect::Forbidden, None),
        rule("PATCH", "/api/projects/{id}/ledger", Expect::Forbidden, None),
        rule("DELETE", "/api/projects/{id}/ledger", Expect::Forbidden, None),
        scoped_allow_rule("PATCH", "/api/projects/{id}/ledger/{item_id}", "Ledger (#1862 Phase 1) reads are open to any Bot of the same project; writes are limited in the handler to the project's management entry (expert manager, acting deputy, parent_child top-level Bot) or the User; another project's path is refused by the project-tree scope."),
        rule("GET", "/api/projects/{id}/ledger/{item_id}", Expect::Forbidden, None),
        rule("POST", "/api/projects/{id}/ledger/{item_id}", Expect::Forbidden, None),
        rule("PUT", "/api/projects/{id}/ledger/{item_id}", Expect::Forbidden, None),
        rule("DELETE", "/api/projects/{id}/ledger/{item_id}", Expect::Forbidden, None),
        rule("GET", "/api/projects/{id}/lineage/claim", Expect::Forbidden, None),
        scoped_allow_rule("POST", "/api/projects/{id}/lineage/claim", "Session lineage (#1943) writes are limited in the handler to the same project's expert manager, acting deputy, AGM role, or a top-level Bot of a parent_child project; another project's path is refused by the project-tree scope."),
        rule("PUT", "/api/projects/{id}/lineage/claim", Expect::Forbidden, None),
        rule("PATCH", "/api/projects/{id}/lineage/claim", Expect::Forbidden, None),
        rule("DELETE", "/api/projects/{id}/lineage/claim", Expect::Forbidden, None),
        rule("GET", "/api/projects/{id}/lineage/claim/{claim_id}", Expect::Forbidden, None),
        rule("POST", "/api/projects/{id}/lineage/claim/{claim_id}", Expect::Forbidden, None),
        rule("PUT", "/api/projects/{id}/lineage/claim/{claim_id}", Expect::Forbidden, None),
        scoped_allow_rule("PATCH", "/api/projects/{id}/lineage/claim/{claim_id}", "Session lineage (#1943) writes are limited in the handler to the same project's expert manager, acting deputy, AGM role, or a top-level Bot of a parent_child project; another project's path is refused by the project-tree scope."),
        rule("DELETE", "/api/projects/{id}/lineage/claim/{claim_id}", Expect::Forbidden, None),
        rule("GET", "/api/projects/{id}/lineage/claim/{claim_id}/abandon", Expect::Forbidden, None),
        scoped_allow_rule("POST", "/api/projects/{id}/lineage/claim/{claim_id}/abandon", "Session lineage (#1943) writes are limited in the handler to the same project's expert manager, acting deputy, AGM role, or a top-level Bot of a parent_child project; another project's path is refused by the project-tree scope."),
        rule("PUT", "/api/projects/{id}/lineage/claim/{claim_id}/abandon", Expect::Forbidden, None),
        rule("PATCH", "/api/projects/{id}/lineage/claim/{claim_id}/abandon", Expect::Forbidden, None),
        rule("DELETE", "/api/projects/{id}/lineage/claim/{claim_id}/abandon", Expect::Forbidden, None),
        rule("GET", "/api/spawn-authority", Expect::Allow, None),
        rule("POST", "/relay/spawn/begin", Expect::Allow, None),
        rule("GET", "/api/bots/{id}/login", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/login", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/login", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/login", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/login", Expect::Forbidden, None),
        rule("GET", "/api/bots/{id}/low-priority", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/low-priority", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/low-priority", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/low-priority", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/low-priority", Expect::Forbidden, None),
        rule("GET", "/api/bots/{id}/compact", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/compact", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/compact", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/compact", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/compact", Expect::Forbidden, None),
        rule("GET", "/api/bots/{id}/keep-warm/skip", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/keep-warm/skip", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/keep-warm/skip", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/keep-warm/skip", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/keep-warm/skip", Expect::Forbidden, None),
        rule("GET", "/api/bots/{id}", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}", Expect::Forbidden, None),
        rule("GET", "/api/supervisor/ops-alerts", Expect::Forbidden, None),
        rule("POST", "/api/supervisor/ops-alerts", Expect::Forbidden, None),
        rule("PUT", "/api/supervisor/ops-alerts", Expect::Forbidden, None),
        rule("PATCH", "/api/supervisor/ops-alerts", Expect::Forbidden, None),
        rule("DELETE", "/api/supervisor/ops-alerts", Expect::Forbidden, None),
        rule("DELETE", "/api/hosts/{name}", Expect::Forbidden, None),
        rule("POST", "/build-slots/renew", Expect::Allow, None),
        rule("GET", "/api/projects/{id}/issues", Expect::Forbidden, None),
        rule("POST", "/api/projects/{id}/issues", Expect::Forbidden, None),
        rule("PUT", "/api/projects/{id}/issues", Expect::Forbidden, None),
        rule("PATCH", "/api/projects/{id}/issues", Expect::Forbidden, None),
        rule("DELETE", "/api/projects/{id}/issues", Expect::Forbidden, None),
        rule("POST", "/api/hosts/{name}/shells/{pane_id}/keys", Expect::Forbidden, None),
        rule("GET", "/api/bots/{id}/pending-question", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/pending-question", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/pending-question", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/pending-question", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/pending-question", Expect::Forbidden, None),
        allow_rule("GET", "/api/capabilities", "Returns only the daemon's static capability names; no user, bot, or host state is exposed."),
        rule("POST", "/api/quota/reset-credit/use", Expect::UserOnly, None),
        rule("PUT", "/api/quota/reset-credit/snooze", Expect::UserOnly, None),
        rule("DELETE", "/api/quota/reset-credit/snooze", Expect::UserOnly, None),
        rule("POST", "/api/quota/probe", Expect::UserOnly, None),
        rule("GET", "/api/supervisor/approvals/{id}/decide", Expect::Forbidden, None),
        rule("POST", "/api/supervisor/approvals/{id}/decide", Expect::Forbidden, None),
        rule("PUT", "/api/supervisor/approvals/{id}/decide", Expect::Forbidden, None),
        rule("PATCH", "/api/supervisor/approvals/{id}/decide", Expect::Forbidden, None),
        rule("DELETE", "/api/supervisor/approvals/{id}/decide", Expect::Forbidden, None),
        rule("POST", "/relay/pane", Expect::Allow, None),
        rule("POST", "/relay/kids", Expect::Allow, None),
        rule("GET", "/api/supervisor/setup", Expect::Forbidden, None),
        rule("POST", "/api/supervisor/setup", Expect::Forbidden, None),
        rule("PUT", "/api/supervisor/setup", Expect::Forbidden, None),
        rule("PATCH", "/api/supervisor/setup", Expect::Forbidden, None),
        rule("DELETE", "/api/supervisor/setup", Expect::Forbidden, None),
        rule("GET", "/api/supervisor/inbox", Expect::RoleRequired, None),
        allow_rule("GET", "/api/models", "Ordinary Bots can read a fresh cached model snapshot only; a miss/stale cache cannot start a CLI probe (#809)."),
        rule("POST", "/api/build/remote/test", Expect::UserOnly, None),
        rule("POST", "/api/hosts/{name}/tools/refresh", Expect::Forbidden, None),
        rule("GET", "/api/hosts/{name}/baseline/plan", Expect::Forbidden, None),
        rule("GET", "/api/hosts/{name}/baseline/backups", Expect::Forbidden, None),
        rule("POST", "/api/hosts/{name}/baseline/apply", Expect::Forbidden, None),
        rule("POST", "/api/hosts/{name}/baseline/restore", Expect::Forbidden, None),
        rule("GET", "/api/hosts/{name}/identities/sync-plan", Expect::UserOnly, None),
        rule("POST", "/api/hosts/{name}/identities/sync", Expect::UserOnly, None),
        rule("GET", "/api/bots/{id}/rewind", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/rewind", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/rewind", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/rewind", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/rewind", Expect::Forbidden, None),
        rule("GET", "/api/projects/{id}", Expect::Forbidden, None),
        rule("POST", "/api/projects/{id}", Expect::Forbidden, None),
        rule("PUT", "/api/projects/{id}", Expect::Forbidden, None),
        rule("PATCH", "/api/projects/{id}", Expect::Forbidden, None),
        rule("DELETE", "/api/projects/{id}", Expect::Forbidden, None),
        rule("POST", "/api/supervisor/inbox/{id}/ack", Expect::Forbidden, None),
        rule("GET", "/api/supervisor/leases", Expect::RoleRequired, None),
        rule("GET", "/api/projects/{id}/git/pull", Expect::Forbidden, None),
        rule("POST", "/api/projects/{id}/git/pull", Expect::Forbidden, None),
        rule("PUT", "/api/projects/{id}/git/pull", Expect::Forbidden, None),
        rule("PATCH", "/api/projects/{id}/git/pull", Expect::Forbidden, None),
        rule("DELETE", "/api/projects/{id}/git/pull", Expect::Forbidden, None),
        deny_rule("GET", "/api/deploy/status", Expect::UserOnly, "The response includes global Bot activity, deployment repository state, and log paths; it is for the User UI."),
        deny_rule("POST", "/api/deploy/wait/escalate", Expect::UserOnly, "Relaxing a waiting deployment is the user's dispatch decision (SPEC 18.10); AGM must ask the user, not press it."),
        deny_rule("POST", "/api/deploy/wait/dismiss", Expect::UserOnly, "Hiding the deploy-wait notice is the user's own UI action (SPEC 18.10)."),
        rule("GET", "/api/supervisor/incidents", Expect::RoleRequired, None),
        rule("POST", "/api/hosts/{name}/tools/install", Expect::UserOnly, None),
        rule("GET", "/api/supervisor/responder/start", Expect::Forbidden, None),
        rule("POST", "/api/supervisor/responder/start", Expect::Forbidden, None),
        rule("PUT", "/api/supervisor/responder/start", Expect::Forbidden, None),
        rule("PATCH", "/api/supervisor/responder/start", Expect::Forbidden, None),
        rule("DELETE", "/api/supervisor/responder/start", Expect::Forbidden, None),
        rule("GET", "/api/supervisor/maintenance/safety", Expect::RoleRequired, None),
        rule("GET", "/api/supervisor/build-inputs", Expect::RoleRequired, None),
        rule("GET", "/api/supervisor/assignments/{id}/review", Expect::Forbidden, None),
        rule("POST", "/api/supervisor/assignments/{id}/review", Expect::Forbidden, None),
        rule("PUT", "/api/supervisor/assignments/{id}/review", Expect::Forbidden, None),
        rule("PATCH", "/api/supervisor/assignments/{id}/review", Expect::Forbidden, None),
        rule("DELETE", "/api/supervisor/assignments/{id}/review", Expect::Forbidden, None),
        rule("GET", "/api/intents", Expect::UserOnly, None),
        rule("POST", "/api/release-triage/dispatched", Expect::UserOnly, None),
        rule("POST", "/api/release-triage/auto", Expect::UserOnly, None),
        rule("GET", "/api/bots/{id}/preview", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/preview", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/preview", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/preview", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/preview", Expect::Forbidden, None),
        rule("GET", "/api/bots/{id}/preview/ticket", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/preview/ticket", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/preview/ticket", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/preview/ticket", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/preview/ticket", Expect::UserOnly, None),
        allow_rule("GET", "/api/kind-prefs", "Returns only disabled host/kind pairs so Bots can skip disabled CLI kinds; no credentials."),
        allow_rule("GET", "/api/identity-prefs", "Returns only disabled host/kind/identity preferences needed for identity selection; it contains no credentials (#806)."),
        rule("POST", "/api/panes/{id}/adopt", Expect::Forbidden, None),
        rule("GET", "/api/bots/{id}/base-snapshot", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/base-snapshot", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/base-snapshot", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/base-snapshot", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/base-snapshot", Expect::Forbidden, None),
        rule("GET", "/api/bots/{id}/base-snapshot/build", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/base-snapshot/build", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/base-snapshot/build", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/base-snapshot/build", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/base-snapshot/build", Expect::Forbidden, None),
        rule("GET", "/api/bots/{id}/member", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/member", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/member", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/member", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/member", Expect::Forbidden, None),
        rule("GET", "/api/projects/{id}/members", Expect::Forbidden, None),
        rule("POST", "/api/projects/{id}/members", Expect::Forbidden, None),
        rule("PUT", "/api/projects/{id}/members", Expect::Forbidden, None),
        rule("PATCH", "/api/projects/{id}/members", Expect::Forbidden, None),
        rule("DELETE", "/api/projects/{id}/members", Expect::Forbidden, None),
        rule("GET", "/api/bots/{id}/role", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/role", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/role", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/role", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/role", Expect::Forbidden, None),
        rule("GET", "/api/bots/{id}/recheck-status", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/recheck-status", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/recheck-status", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/recheck-status", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/recheck-status", Expect::Forbidden, None),
        rule("GET", "/api/bots/{id}/restart", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/restart", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/restart", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/restart", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/restart", Expect::Forbidden, None),
        allow_rule("GET", "/api/state", "Bot state is projected to the caller and descendants, excluding other projects and global/private configuration (#807)."),
        scoped_allow_rule("POST", "/api/release-triage/verdicts", "A Bot may submit only the verdict for a version dispatched to it (or to a child under it) at the current dispatch generation (#801); this unassigned Bot-A probe must be refused."),
        rule("PUT", "/api/drafts/{key}", Expect::Forbidden, None),
        scoped_allow_rule("POST", "/api/supervisor/leases/{resource}/renew", "A Bot may renew its own lease, including an upgrade-era tokenless lease; it cannot renew Bot B's lease."),
        rule("POST", "/api/hosts/{name}/gh/cancel", Expect::Forbidden, None),
        rule("POST", "/api/supervisor/persona/adopt-embedded", Expect::Forbidden, None),
        rule("POST", "/build-slots/acquire", Expect::Allow, None),
        rule("POST", "/api/hosts/{name}/identities/{identity}/logout", Expect::Forbidden, None),
        rule("POST", "/api/hosts/{name}/agy/logout", Expect::Forbidden, None),
        rule("POST", "/api/hosts/{name}/kinds/{kind}/logout", Expect::Forbidden, None),
        rule("POST", "/api/hosts/{name}/kinds/{kind}/prelogin-update", Expect::Forbidden, None),
        rule("POST", "/api/hosts/{name}/agy/install", Expect::Forbidden, None),
        rule("GET", "/api/supervisor/responder/persona", Expect::RoleRequired, None),
        deny_rule("PUT", "/api/supervisor/responder/persona", Expect::RoleRequired, "Responder persona is supervisory configuration; only User or a registered AGM role may change it."),
        rule("GET", "/api/projects/{id}/issues/{number}", Expect::Forbidden, None),
        rule("POST", "/api/projects/{id}/issues/{number}", Expect::Forbidden, None),
        rule("PUT", "/api/projects/{id}/issues/{number}", Expect::Forbidden, None),
        rule("PATCH", "/api/projects/{id}/issues/{number}", Expect::Forbidden, None),
        rule("DELETE", "/api/projects/{id}/issues/{number}", Expect::Forbidden, None),
        rule("GET", "/api/drafts", Expect::Forbidden, None),
        scoped_allow_rule("GET", "/api/projects/{id}/schedules", "Same-project Bots (child via parent chain), AGM roles and fleet operators may read schedules (user 2026-11-30); other projects and share Bots stay 403."),
        rule("POST", "/api/projects/{id}/schedules", Expect::Forbidden, None),
        rule("GET", "/api/projects/{id}/schedules/rebind", Expect::Forbidden, None),
        rule("POST", "/api/projects/{id}/schedules/rebind", Expect::Forbidden, None),
        rule("PUT", "/api/projects/{id}/schedules/rebind", Expect::Forbidden, None),
        rule("PATCH", "/api/projects/{id}/schedules/rebind", Expect::Forbidden, None),
        rule("DELETE", "/api/projects/{id}/schedules/rebind", Expect::Forbidden, None),
        rule("PUT", "/api/projects/{id}/schedules", Expect::Forbidden, None),
        rule("PATCH", "/api/projects/{id}/schedules", Expect::Forbidden, None),
        rule("DELETE", "/api/projects/{id}/schedules", Expect::Forbidden, None),
        scoped_allow_rule("GET", "/api/schedules/{id}", "Same-project Bots (child via parent chain), AGM roles and fleet operators may read schedules (user 2026-11-30); other projects and share Bots stay 403."),
        rule("PATCH", "/api/schedules/{id}", Expect::Forbidden, None),
        rule("DELETE", "/api/schedules/{id}", Expect::Forbidden, None),
        rule("POST", "/api/schedules/{id}/run", Expect::Forbidden, None),
        scoped_allow_rule("GET", "/api/schedules/{id}/history", "Same-project Bots (child via parent chain), AGM roles and fleet operators may read schedules (user 2026-11-30); other projects and share Bots stay 403."),
        allow_rule("GET", "/api/upstream-updates", "Returns the existing upstream update metadata snapshot; GET does not fetch or mutate remote state."),
        allow_rule("GET", "/api/integration-updates", "Returns the cached herdr integration status snapshot; GET does not run herdr or mutate remote state."),
        rule("POST", "/api/hosts/{name}/herdr-integration", Expect::Forbidden, None),
        rule("GET", "/api/bots/{id}/promote", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/promote", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/promote", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/promote", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/promote", Expect::Forbidden, None),
        rule("GET", "/api/supervisor/handoff", Expect::RoleRequired, None),
        rule("POST", "/api/supervisor/handoff", Expect::Forbidden, None),
        rule("PUT", "/api/supervisor/handoff", Expect::Forbidden, None),
        rule("PATCH", "/api/supervisor/handoff", Expect::Forbidden, None),
        rule("DELETE", "/api/supervisor/handoff", Expect::Forbidden, None),
        rule("GET", "/api/bots/{id}/restore", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/restore", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/restore", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/restore", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/restore", Expect::Forbidden, None),
        rule("POST", "/api/order", Expect::UserOnly, None),
        rule("GET", "/api/bots/{id}/outbox/file", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/outbox/file", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/outbox/file", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/outbox/file", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/outbox/file", Expect::UserOnly, None),
        rule("POST", "/api/panes/{id}/focus", Expect::Forbidden, None),
        rule("PUT", "/api/panes/{id}/alias", Expect::Forbidden, None),
        rule("POST", "/api/identities", Expect::UserOnly, None),
        rule("GET", "/api/projects/{id}/git", Expect::Forbidden, None),
        rule("POST", "/api/projects/{id}/git", Expect::Forbidden, None),
        rule("PUT", "/api/projects/{id}/git", Expect::Forbidden, None),
        rule("PATCH", "/api/projects/{id}/git", Expect::Forbidden, None),
        rule("DELETE", "/api/projects/{id}/git", Expect::Forbidden, None),
        rule("GET", "/api/projects/{id}/panes", Expect::Forbidden, None),
        rule("POST", "/api/projects/{id}/panes", Expect::Forbidden, None),
        rule("PUT", "/api/projects/{id}/panes", Expect::Forbidden, None),
        rule("PATCH", "/api/projects/{id}/panes", Expect::Forbidden, None),
        rule("DELETE", "/api/projects/{id}/panes", Expect::Forbidden, None),
        rule("POST", "/api/projects", Expect::UserOnly, None),
        rule("GET", "/api/supervisor/responder", Expect::RoleRequired, None),
        rule("GET", "/api/bots/{id}/fork", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/fork", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/fork", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/fork", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/fork", Expect::Forbidden, None),
        rule("GET", "/api/supervisor/assignments/{id}", Expect::RoleRequired, None),
        rule("GET", "/api/mem/processes", Expect::UserOnly, None),
        rule("GET", "/api/bots/{id}/stop", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/stop", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/stop", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/stop", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/stop", Expect::Forbidden, None),
        rule("POST", "/relay/spawn/finish", Expect::Allow, None),
        rule("POST", "/relay/spawn/claim", Expect::Allow, None),
        rule("GET", "/api/supervisor/start", Expect::Forbidden, None),
        rule("POST", "/api/supervisor/start", Expect::Forbidden, None),
        rule("PUT", "/api/supervisor/start", Expect::Forbidden, None),
        rule("PATCH", "/api/supervisor/start", Expect::Forbidden, None),
        rule("DELETE", "/api/supervisor/start", Expect::Forbidden, None),
        rule("POST", "/api/supervisor/herdr-maintenance/open", Expect::Forbidden, None),
        rule("GET", "/api/mem", Expect::UserOnly, None),
        rule("POST", "/api/release-triage/publish", Expect::UserOnly, None),
        rule("GET", "/api/projects/{id}/git/commit", Expect::Forbidden, None),
        rule("POST", "/api/projects/{id}/git/commit", Expect::Forbidden, None),
        rule("PUT", "/api/projects/{id}/git/commit", Expect::Forbidden, None),
        rule("PATCH", "/api/projects/{id}/git/commit", Expect::Forbidden, None),
        rule("DELETE", "/api/projects/{id}/git/commit", Expect::Forbidden, None),
        rule("GET", "/api/bots/{id}/pane/move-to-tab", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/pane/move-to-tab", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/pane/move-to-tab", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/pane/move-to-tab", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/pane/move-to-tab", Expect::Forbidden, None),
        scoped_allow_rule("POST", "/api/supervisor/leases/{resource}/release", "A Bot may release its own lease, including an upgrade-era tokenless lease; the owner Bot must not release Bot B's lease."),
        rule("POST", "/api/deploy/now", Expect::Forbidden, None),
        rule("POST", "/api/mem/processes/kill", Expect::UserOnly, None),
        deny_rule("GET", "/api/changelog", Expect::UserOnly, "This User UI route runs a local or remote CLI version check and must not be a Bot command-execution entry point."),
        deny_rule("GET", "/api/changelog/translation", Expect::UserOnly, "Paid changelog translation status is user-only; a Bot must not poll or read it."),
        deny_rule("POST", "/api/changelog/translation", Expect::UserOnly, "Paid changelog translation is user-only; a Bot must not start a spend."),
        rule("POST", "/relay/announce", Expect::Allow, None),
        rule("POST", "/internal/emit", Expect::NotFound, None),
        rule("POST", "/api/build/remote/install-toolchain", Expect::UserOnly, None),
        deny_rule("GET", "/api/hosts/{name}/shells/{pane_id}/stream", Expect::Unauthorized, "Host shell push stream: outside the /api auth layer like /ws, accepts only the UI token in the query; bot credentials are refused as mixed/invalid."),
        deny_rule("GET", "/ws", Expect::Unauthorized, "The WebSocket carries global UI events and accepts the UI token; Bot credentials do not authorize a subscription."),
        rule("POST", "/api/hosts/{name}/gh/login", Expect::Forbidden, None),
        rule("PUT", "/api/identities/{name}/disabled", Expect::UserOnly, None),
        rule("PUT", "/api/identities/{name}/agy-kickstart", Expect::UserOnly, None),
        rule("PUT", "/api/kinds/{kind}/disabled", Expect::UserOnly, None),
        rule("POST", "/api/bots/restart-idle", Expect::UserOnly, None),
        rule("GET", "/api/search/messages", Expect::RoleRequired, None),
        rule("GET", "/api/bots/{id}/interrupt", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/interrupt", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/interrupt", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/interrupt", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/interrupt", Expect::Forbidden, None),
        rule("GET", "/api/mem/processes/pane", Expect::UserOnly, None),
        rule("GET", "/api/hosts/{name}/shells/{pane_id}/terminal", Expect::Forbidden, None),
        rule("GET", "/api/attachments/{id}", Expect::Forbidden, None),
        rule("GET", "/api/supervisor/stop", Expect::Forbidden, None),
        rule("POST", "/api/supervisor/stop", Expect::Forbidden, None),
        rule("PUT", "/api/supervisor/stop", Expect::Forbidden, None),
        rule("PATCH", "/api/supervisor/stop", Expect::Forbidden, None),
        rule("DELETE", "/api/supervisor/stop", Expect::Forbidden, None),
        rule("GET", "/api/bots/{id}/scratchpad/file", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/scratchpad/file", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/scratchpad/file", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/scratchpad/file", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/scratchpad/file", Expect::Forbidden, None),
        rule("GET", "/api/projects/{id}/git/push", Expect::Forbidden, None),
        rule("POST", "/api/projects/{id}/git/push", Expect::Forbidden, None),
        rule("PUT", "/api/projects/{id}/git/push", Expect::Forbidden, None),
        rule("PATCH", "/api/projects/{id}/git/push", Expect::Forbidden, None),
        rule("DELETE", "/api/projects/{id}/git/push", Expect::Forbidden, None),
        rule("GET", "/api/hosts/{name}/gh", Expect::Forbidden, None),
        rule("GET", "/api/bots/{id}/outbox", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/outbox", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/outbox", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/outbox", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/outbox", Expect::Forbidden, None),
        rule("GET", "/api/supervisor/evidence", Expect::RoleRequired, None),
        rule("DELETE", "/api/hosts/{name}/shells/{pane_id}", Expect::Forbidden, None),
        rule("POST", "/hook/{provider}", Expect::Allow, None),
        rule("GET", "/api/panes", Expect::Forbidden, None),
        rule("POST", "/build-slots/release", Expect::Allow, None),
        rule("POST", "/api/hosts/{name}/herdr-update", Expect::Forbidden, None),
        rule("GET", "/api/supervisor/cli", Expect::RoleRequired, None),
        rule("POST", "/api/supervisor/cli", Expect::Forbidden, None),
        rule("PUT", "/api/supervisor/cli", Expect::Forbidden, None),
        rule("PATCH", "/api/supervisor/cli", Expect::Forbidden, None),
        rule("DELETE", "/api/supervisor/cli", Expect::Forbidden, None),
        rule("GET", "/api/build-slots", Expect::UserOnly, None),
        rule("GET", "/api/judge/settings", Expect::UserOnly, None),
        rule("PUT", "/api/judge/settings", Expect::UserOnly, None),
        rule("GET", "/api/openai-api/settings", Expect::UserOnly, None),
        rule("PUT", "/api/openai-api/settings", Expect::UserOnly, None),
        rule("GET", "/api/claude-api/settings", Expect::UserOnly, None),
        rule("PUT", "/api/claude-api/settings", Expect::UserOnly, None),
        rule("GET", "/api/claude-api/ledger", Expect::UserOnly, None),
        rule("GET", "/api/claude-api/balance", Expect::UserOnly, None),
        rule("GET", "/api/projects/{id}/deleted-bots", Expect::UserOnly, None),
        rule("POST", "/api/projects/{id}/deleted-bots", Expect::Forbidden, None),
        rule("PUT", "/api/projects/{id}/deleted-bots", Expect::Forbidden, None),
        rule("PATCH", "/api/projects/{id}/deleted-bots", Expect::Forbidden, None),
        rule("DELETE", "/api/projects/{id}/deleted-bots", Expect::Forbidden, None),
        rule("PUT", "/api/claude-api/balance-anchor", Expect::UserOnly, None),
        rule("GET", "/api/openai-api/balance", Expect::UserOnly, None),
        rule("PUT", "/api/openai-api/balance-anchor", Expect::UserOnly, None),
        rule("GET", "/api/claude-api/cap", Expect::UserOnly, None),
        rule("PUT", "/api/claude-api/cap", Expect::UserOnly, None),
        rule("GET", "/api/projects/{id}/github/refresh", Expect::Forbidden, None),
        rule("POST", "/api/projects/{id}/github/refresh", Expect::Forbidden, None),
        rule("PUT", "/api/projects/{id}/github/refresh", Expect::Forbidden, None),
        rule("PATCH", "/api/projects/{id}/github/refresh", Expect::Forbidden, None),
        rule("DELETE", "/api/projects/{id}/github/refresh", Expect::Forbidden, None),
        rule("DELETE", "/api/identities/{name}", Expect::UserOnly, None),
        scoped_allow_rule("POST", "/api/supervisor/leases/{resource}/acquire", "A Bot may acquire a lease only for an approved request owned by itself; it cannot acquire a lease for Bot B."),
        rule("POST", "/api/panes/{id}/close", Expect::Forbidden, None),
        rule("GET", "/api/supervisor/responder/stop", Expect::Forbidden, None),
        rule("POST", "/api/supervisor/responder/stop", Expect::Forbidden, None),
        rule("PUT", "/api/supervisor/responder/stop", Expect::Forbidden, None),
        rule("PATCH", "/api/supervisor/responder/stop", Expect::Forbidden, None),
        rule("DELETE", "/api/supervisor/responder/stop", Expect::Forbidden, None),
        rule("POST", "/api/turns/{id}/withdraw", Expect::UserOnly, None),
        rule("POST", "/api/supervisor/herdr-maintenance/end", Expect::Forbidden, None),
        allow_rule("GET", "/api/release-triage", "A Bot sees only the dispatched rows assigned to it (or to a child under it), with their dispatch_gen; the global ledger is for User and AGM roles (#801)."),
        principal_allow_rule("POST", "/api/services/herdr-upgrade/notify", "This notification path is allowed only to the herdr-upgrade Service principal; a Bot credential must be rejected."),
        allow_rule("GET", "/api/quota", "Reads the cached quota snapshot; refresh requests are centrally limited to User or registered AGM roles (#808)."),
        rule("GET", "/api/bots/{id}/prompt", Expect::Forbidden, None),
        rule("GET", "/api/relay-requests", Expect::Allow, None),
        rule("GET", "/api/relay/resolve", Expect::Allow, None),
        rule("POST", "/api/pane-authorize", Expect::Allow, None),
        rule("POST", "/api/bots/{id}/prompt", Expect::Allow, None),
        rule("PUT", "/api/bots/{id}/prompt", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/prompt", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/prompt", Expect::Forbidden, None),
        rule("GET", "/api/bots/{id}/text", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/text", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/text", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/text", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/text", Expect::Forbidden, None),
        rule("GET", "/api/bots/{id}/suggestion/accept", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/suggestion/accept", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/suggestion/accept", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/suggestion/accept", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/suggestion/accept", Expect::Forbidden, None),
        rule("GET", "/api/hosts/{name}/shells", Expect::Forbidden, None),
        rule("POST", "/api/hosts/{name}/shells", Expect::Forbidden, None),
        rule("GET", "/api/bots/{id}/api_fresh_target", Expect::UserOnly, None),
        rule("POST", "/api/bots/{id}/voice/transcriptions", Expect::UserOnly, None),
        rule("GET", "/api/bots/{id}/voice/transcriptions", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/voice/transcriptions", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/voice/transcriptions", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/voice/transcriptions", Expect::Forbidden, None),
        rule("GET", "/api/bots/{id}/api-usage", Expect::UserOnly, None),
        rule("POST", "/api/bots/{id}/api-usage", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/api-usage", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/api-usage", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/api-usage", Expect::Forbidden, None),
        rule("GET", "/api/bots/{id}/turns/{turn_id}/api-timeline", Expect::UserOnly, None),
        rule("POST", "/api/bots/{id}/turns/{turn_id}/api-timeline", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/turns/{turn_id}/api-timeline", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/turns/{turn_id}/api-timeline", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/turns/{turn_id}/api-timeline", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/api_fresh_target", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/api-session/retire", Expect::UserOnly, None),
        rule("GET", "/api/bots/{id}/api-session/retire", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/api-session/retire", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/api-session/retire", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/api-session/retire", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/api_fresh_target", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/api_fresh_target", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/api_fresh_target", Expect::Forbidden, None),
        rule("GET", "/api/bots/{id}/start", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/start", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/start", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/start", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/start", Expect::Forbidden, None),
        rule("POST", "/api/hosts", Expect::UserOnly, None),
        rule("POST", "/api/hosts/{name}/cli-update", Expect::Forbidden, None),
        rule("POST", "/api/update-chain", Expect::Forbidden, None),
        rule("POST", "/api/turns/{id}/abandon", Expect::UserOnly, None),
        rule("GET", "/api/supervisor/assignments", Expect::RoleRequired, None),
        scoped_allow_rule("POST", "/api/supervisor/assignments", "An ordinary Bot may send a notice to a registered AGM role; it may not dispatch work to Bot B or ask for review."),
        rule("GET", "/api/projects/{id}/bots", Expect::Forbidden, None),
        rule("POST", "/api/projects/{id}/bots", Expect::Forbidden, None),
        rule("PUT", "/api/projects/{id}/bots", Expect::Forbidden, None),
        rule("PATCH", "/api/projects/{id}/bots", Expect::Forbidden, None),
        rule("DELETE", "/api/projects/{id}/bots", Expect::Forbidden, None),
        rule("GET", "/api/supervisor/fallback", Expect::Forbidden, None),
        rule("POST", "/api/supervisor/fallback", Expect::Forbidden, None),
        rule("PUT", "/api/supervisor/fallback", Expect::Forbidden, None),
        rule("PATCH", "/api/supervisor/fallback", Expect::Forbidden, None),
        rule("DELETE", "/api/supervisor/fallback", Expect::Forbidden, None),
        rule("POST", "/api/hosts/{name}/shells/{pane_id}/text", Expect::Forbidden, None),
        rule("GET", "/api/hosts/{name}/shells/{pane_id}/login", Expect::Forbidden, None),
        rule("POST", "/api/hosts/{name}/shells/{pane_id}/login/code", Expect::Forbidden, None),
        rule("GET", "/api/projects/{id}/submodules", Expect::Forbidden, None),
        rule("POST", "/api/projects/{id}/submodules", Expect::Forbidden, None),
        rule("PUT", "/api/projects/{id}/submodules", Expect::Forbidden, None),
        rule("PATCH", "/api/projects/{id}/submodules", Expect::Forbidden, None),
        rule("DELETE", "/api/projects/{id}/submodules", Expect::Forbidden, None),
        rule("GET", "/api/supervisor/state", Expect::RoleRequired, None),
        rule("GET", "/api/supervisor/responder/setup", Expect::Forbidden, None),
        rule("POST", "/api/supervisor/responder/setup", Expect::Forbidden, None),
        rule("PUT", "/api/supervisor/responder/setup", Expect::Forbidden, None),
        rule("PATCH", "/api/supervisor/responder/setup", Expect::Forbidden, None),
        rule("DELETE", "/api/supervisor/responder/setup", Expect::Forbidden, None),
        rule("GET", "/api/supervisor/herdr-maintenance", Expect::RoleRequired, None),
        rule("POST", "/api/hosts/{name}/reconnect", Expect::Forbidden, None),
        rule("POST", "/api/services/herdr-upgrade/resume/{id}", Expect::Forbidden, None),
        rule("GET", "/api/bots/{id}/read", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/read", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/read", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/read", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/read", Expect::Forbidden, None),
        rule("GET", "/api/supervisor/health", Expect::RoleRequired, None),
        rule("GET", "/api/bots/{id}/keys", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/keys", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/keys", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/keys", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/keys", Expect::Forbidden, None),
        rule("GET", "/api/bots/{id}/send-queued-now", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/send-queued-now", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/send-queued-now", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/send-queued-now", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/send-queued-now", Expect::Forbidden, None),
        rule("POST", "/api/messages/{id}/translate", Expect::Forbidden, None),
        rule("POST", "/api/pending-questions/translate", Expect::Forbidden, None),
        rule("POST", "/api/messages/{id}/translate-report", Expect::Forbidden, None),
        rule("GET", "/api/messages/{id}/translate-record", Expect::Forbidden, None),
        rule("GET", "/api/translate-records", Expect::Forbidden, None),
        rule("GET", "/api/bots/{id}/messages", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/messages", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/messages", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/messages", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/messages", Expect::Forbidden, None),
        rule("GET", "/api", Expect::NotFound, None),
        rule("POST", "/api", Expect::NotFound, None),
        rule("PUT", "/api", Expect::NotFound, None),
        rule("PATCH", "/api", Expect::NotFound, None),
        rule("DELETE", "/api", Expect::NotFound, None),
        rule("GET", "/api/bots/{id}/share", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/share", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/share", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/share", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/share", Expect::Forbidden, None),
        rule("GET", "/api/bots/{id}/share/rotate", Expect::Forbidden, None),
        rule("POST", "/api/bots/{id}/share/rotate", Expect::Forbidden, None),
        rule("PUT", "/api/bots/{id}/share/rotate", Expect::Forbidden, None),
        rule("PATCH", "/api/bots/{id}/share/rotate", Expect::Forbidden, None),
        rule("DELETE", "/api/bots/{id}/share/rotate", Expect::Forbidden, None),
        rule("GET", "/", Expect::NotFound, None),

        rule("POST", "/api/supervisor/responder/persona", Expect::RoleRequired, None),
        rule("PATCH", "/api/supervisor/responder/persona", Expect::RoleRequired, None),
        rule("DELETE", "/api/supervisor/responder/persona", Expect::RoleRequired, None),
        rule("POST", "/api/supervisor/build-inputs", Expect::RoleRequired, None),
        rule("PUT", "/api/supervisor/build-inputs", Expect::RoleRequired, None),
        rule("PATCH", "/api/supervisor/build-inputs", Expect::RoleRequired, None),
        rule("DELETE", "/api/supervisor/build-inputs", Expect::RoleRequired, None),
        rule("POST", "/api/supervisor/maintenance/safety", Expect::RoleRequired, None),
        rule("PUT", "/api/supervisor/maintenance/safety", Expect::RoleRequired, None),
        rule("PATCH", "/api/supervisor/maintenance/safety", Expect::RoleRequired, None),
        rule("DELETE", "/api/supervisor/maintenance/safety", Expect::RoleRequired, None),
        rule("PATCH", "/api/bots/restart-idle", Expect::UserOnly, None),
        rule("DELETE", "/api/bots/restart-idle", Expect::UserOnly, None),
        rule("PATCH", "/api/bots/update-restart", Expect::UserOnly, None),
        rule("POST", "/api/supervisor/leases", Expect::RoleRequired, None),
        rule("PUT", "/api/supervisor/leases", Expect::RoleRequired, None),
        rule("PATCH", "/api/supervisor/leases", Expect::RoleRequired, None),
        rule("DELETE", "/api/supervisor/leases", Expect::RoleRequired, None),
        rule("POST", "/api/supervisor/assignments/{id}", Expect::RoleRequired, None),
        rule("PUT", "/api/supervisor/assignments/{id}", Expect::RoleRequired, None),
        rule("PATCH", "/api/supervisor/assignments/{id}", Expect::RoleRequired, None),
        rule("DELETE", "/api/supervisor/assignments/{id}", Expect::RoleRequired, None),
        rule("PUT", "/api/supervisor/assignments", Expect::RoleRequired, None),
        rule("PATCH", "/api/supervisor/assignments", Expect::RoleRequired, None),
        rule("DELETE", "/api/supervisor/assignments", Expect::RoleRequired, None),
        rule("PUT", "/api/supervisor/approvals", Expect::RoleRequired, None),
        rule("PATCH", "/api/supervisor/approvals", Expect::RoleRequired, None),
        rule("DELETE", "/api/supervisor/approvals", Expect::RoleRequired, None),
        rule("POST", "/api/search/messages", Expect::RoleRequired, None),
        rule("PUT", "/api/search/messages", Expect::RoleRequired, None),
        rule("PATCH", "/api/search/messages", Expect::RoleRequired, None),
        rule("DELETE", "/api/search/messages", Expect::RoleRequired, None),
        rule("POST", "/api/supervisor/persona", Expect::RoleRequired, None),
        rule("PATCH", "/api/supervisor/persona", Expect::RoleRequired, None),
        rule("DELETE", "/api/supervisor/persona", Expect::RoleRequired, None),
        rule("POST", "/api/supervisor/responder", Expect::RoleRequired, None),
        rule("PUT", "/api/supervisor/responder", Expect::RoleRequired, None),
        rule("PATCH", "/api/supervisor/responder", Expect::RoleRequired, None),
        rule("DELETE", "/api/supervisor/responder", Expect::RoleRequired, None),
        rule("POST", "/api/supervisor/incidents", Expect::RoleRequired, None),
        rule("PUT", "/api/supervisor/incidents", Expect::RoleRequired, None),
        rule("PATCH", "/api/supervisor/incidents", Expect::RoleRequired, None),
        rule("DELETE", "/api/supervisor/incidents", Expect::RoleRequired, None),
        rule("POST", "/api/supervisor", Expect::RoleRequired, None),
        rule("PUT", "/api/supervisor", Expect::RoleRequired, None),
        rule("PATCH", "/api/supervisor", Expect::RoleRequired, None),
        rule("DELETE", "/api/supervisor", Expect::RoleRequired, None),
        rule("POST", "/api/supervisor/state", Expect::RoleRequired, None),
        rule("PUT", "/api/supervisor/state", Expect::RoleRequired, None),
        rule("PATCH", "/api/supervisor/state", Expect::RoleRequired, None),
        rule("DELETE", "/api/supervisor/state", Expect::RoleRequired, None),
        rule("POST", "/api/supervisor/health", Expect::RoleRequired, None),
        rule("PUT", "/api/supervisor/health", Expect::RoleRequired, None),
        rule("PATCH", "/api/supervisor/health", Expect::RoleRequired, None),
        rule("DELETE", "/api/supervisor/health", Expect::RoleRequired, None),
        rule("POST", "/api/supervisor/evidence", Expect::RoleRequired, None),
        rule("PUT", "/api/supervisor/evidence", Expect::RoleRequired, None),
        rule("PATCH", "/api/supervisor/evidence", Expect::RoleRequired, None),
        rule("DELETE", "/api/supervisor/evidence", Expect::RoleRequired, None),
        rule("POST", "/api/supervisor/herdr-maintenance", Expect::RoleRequired, None),
        rule("PUT", "/api/supervisor/herdr-maintenance", Expect::RoleRequired, None),
        rule("PATCH", "/api/supervisor/herdr-maintenance", Expect::RoleRequired, None),
        rule("DELETE", "/api/supervisor/herdr-maintenance", Expect::RoleRequired, None),
        rule("POST", "/api/supervisor/inbox", Expect::RoleRequired, None),
        rule("PUT", "/api/supervisor/inbox", Expect::RoleRequired, None),
        rule("PATCH", "/api/supervisor/inbox", Expect::RoleRequired, None),
        rule("DELETE", "/api/supervisor/inbox", Expect::RoleRequired, None),

    ]
}

fn router_paths_and_methods(debug: &str) -> Vec<(String, String)> {
    let mut paths = Vec::new();
    let mut rest = debug;
    while let Some(i) = rest.find("\"/") {
        rest = &rest[i + 1..];
        let Some(end) = rest.find('"') else { break };
        let path = &rest[..end];
        rest = &rest[end + 1..];
        if path.contains("__private__") || path.contains('*') {
            continue;
        }
        if !paths.iter().any(|p: &String| p == path) {
            paths.push(path.to_string());
        }
    }
    let mut out = Vec::new();
    for path in paths {
        for method in ["GET", "POST", "PUT", "PATCH", "DELETE"] {
            out.push((method.to_string(), path.clone()));
        }
    }
    out
}

fn fill(template: &str, bot_b: &str, project_b: &str) -> String {
    let mut s = template.to_string();
    while let Some(start) = s.find('{') {
        let end = s[start..].find('}').map(|i| start + i).unwrap_or(s.len() - 1);
        let key = &s[start + 1..end];
        let before = s[..start].trim_end_matches('/');
        let value = match (before.rsplit('/').next().unwrap_or(""), key) {
            ("bots", "id") => bot_b,
            ("projects", "id") => project_b,
            ("turns", "id") => "turn-b",
            ("attachments", "id") => "att-b",
            ("assignments", "id") => "asg-b",
            ("ledger", "item_id") => "L-probe",
            ("inbox", "id") => "inbox-b",
            ("panes", "id") => "pane-b",
            (_, "name") if before.ends_with("hosts") => "local",
            (_, "name") => "cc0",
            (_, "identity") => "cc0",
            (_, "number") => "1",
            (_, "key") => "draft-key",
            (_, "provider") => "claude",
            (_, "resource") => "restart",
            (_, "pane_id") => "pane-b",
            _ => "foreign",
        };
        s.replace_range(start..=end, value);
    }
    s
}

fn observed(status: StatusCode, body: &str) -> Result<Expect, StatusCode> {
    if status == StatusCode::FORBIDDEN {
        if body.contains("\"reason\":\"user_only\"") {
            Ok(Expect::UserOnly)
        } else if body.contains("\"reason\":\"role_required\"") {
            Ok(Expect::RoleRequired)
        } else {
            Ok(Expect::Forbidden)
        }
    } else if status == StatusCode::NOT_FOUND {
        Ok(Expect::NotFound)
    } else if status == StatusCode::UNAUTHORIZED {
        Ok(Expect::Unauthorized)
    } else {
        Ok(Expect::Allow)
    }
}

fn matches_expect(expect: Expect, got: Expect) -> bool {
    match expect {
        Expect::Forbidden => matches!(got, Expect::Forbidden | Expect::UserOnly | Expect::RoleRequired),
        other => got == other,
    }
}

fn request_body(method: &str, template: &str, bot_a: &str, bot_b: &str) -> String {
    let body = match (method, template) {
        ("PUT", "/api/supervisor/persona" | "/api/supervisor/responder/persona") => json!({"text":"matrix persona", "expected_version":0}),
        ("POST", "/api/supervisor/approvals") => json!({"requester":bot_a, "purpose":"rebuild", "scope":"matrix review"}),
        ("POST", "/api/supervisor/assignments") => json!({"target_bot_id":bot_b, "text":"cross-bot task", "client_request_id":"matrix-cross-bot-task", "kind":"task"}),
        ("POST", "/api/supervisor/leases/{resource}/acquire") => json!({"owner":bot_b, "approval_id":"approval-b", "require_idle":false}),
        ("POST", "/api/supervisor/leases/{resource}/renew" | "/api/supervisor/leases/{resource}/release") => json!({"owner":bot_b, "fence":1}),
        ("POST", "/api/services/daemon-swap/restart-window") => json!({"owner":"daemon-update-kick", "commit":"abcdef0", "ttl_secs":600}),
        ("POST", "/api/services/herdr-upgrade/notify") => json!({"text":"matrix notification"}),
        _ => json!({}),
    };
    serde_json::to_string(&body).unwrap()
}

struct Target {
    env: crate::testing::Env,
    bot_a: db::Bot,
    bot_b: db::Bot,
    release_submission: String,
    discovered: Vec<(String, String)>,
    port: u16,
}

fn release_entries() -> Vec<crate::release_triage::Entry> {
    let sections = crate::release_triage::source_sections("claude", include_str!("../../crates/am-base/src/release_triage/fixtures/claude_2.1.276-278.md"));
    let section = sections.iter().find(|section| section.version == "2.1.277").unwrap();
    crate::release_triage::build_entries("claude", section).unwrap()
}

fn release_verdicts(entries: &[crate::release_triage::Entry]) -> String {
    json!({
        "kind":"claude",
        "version":"2.1.277",
        "verdicts":entries.iter().filter(|entry| entry.bucket != crate::release_triage::Bucket::Dropped).map(|entry| json!({
            "entry_id":entry.id,
            "verdict":"none",
            "reason":"scope matrix",
            "module":"none"
        })).collect::<Vec<_>>(),
        "issues":[]
    }).to_string()
}

async fn matrix_target() -> Target {
    let env = crate::testing::env().await;
    env.app.set_startup_ready(true);
    let now = db::now();
    for (id, path, label) in [("pa", "/tmp/pa", "A"), ("pb", "/tmp/pb", "B")] {
        sqlx::query("INSERT INTO projects (id, path, label, created_at) VALUES (?,?,?,?)")
            .bind(id)
            .bind(path)
            .bind(label)
            .bind(&now)
            .execute(&env.app.db)
            .await
            .unwrap();
    }
    let bot_a = crate::testing::claude_bot(&env.app, "pa", "bot-a").await;
    let bot_b = crate::testing::claude_bot(&env.app, "pb", "bot-b").await;
    sqlx::query("UPDATE bots SET hook_token = ? WHERE id = ?")
        .bind("token-a")
        .bind(&bot_a.id)
        .execute(&env.app.db)
        .await
        .unwrap();
    env.app.models_cache.lock().await.insert(
        "local/codex/".into(),
        (std::time::Instant::now(), json!({"kind":"codex", "host":"local", "models":[{"id":"cached-model"}]})),
    );

    let entries = release_entries();
    crate::release_triage::ledger::insert_version(&env.app.db, "claude", "2.1.277", &entries)
        .await
        .unwrap();
    let release_submission = release_verdicts(&entries);

    let router = router(env.app.clone());
    let discovered = router_paths_and_methods(&format!("{router:?}"));
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let port = listener.local_addr().unwrap().port();
    tokio::spawn(async move {
        let _ = axum::serve(
            listener,
            router.into_make_service_with_connect_info::<std::net::SocketAddr>(),
        )
        .await;
    });
    Target { env, bot_a, bot_b, release_submission, discovered, port }
}

#[tokio::test]
async fn bot_a_against_bot_b_matches_the_allow_table() {
    let Target { env: _env, bot_a, bot_b, release_submission, discovered, port } = matrix_target().await;
    assert!(discovered.iter().all(|(_, path)| !path.starts_with("/api/missions/") && path != "/api/projects/{id}/missions"));
    assert!(discovered.iter().any(|(_, path)| path == "/api/identity-prefs"));
    let client = reqwest::Client::new();
    let mut misses = Vec::new();
    let table = rules();
    let mut seen = vec![false; table.len()];
    for (method, template) in &discovered {
        let mut uri = fill(template, &bot_b.id, "pb");
        if template == "/api/models" {
            uri.push_str("?kind=codex");
        }
        let body = if method == "POST" && template == "/api/release-triage/verdicts" {
            release_submission.clone()
        } else {
            request_body(method, template, &bot_a.id, &bot_b.id)
        };
        let mut request = client
            .request(method.parse().unwrap(), format!("http://127.0.0.1:{port}{uri}"))
            .header("content-type", "application/json")
            .header("X-AM-Bot-Id", &bot_a.id)
            .header("X-AM-Bot-Token", "token-a")
            .body(body);
        if template == "/ws" || template.ends_with("/shells/{pane_id}/stream") {
            request = request
                .header("connection", "Upgrade")
                .header("upgrade", "websocket")
                .header("sec-websocket-version", "13")
                .header("sec-websocket-key", "dGhlIHNhbXBsZSBub25jZQ==");
        }
        let res = request.send().await.unwrap();
        let status = StatusCode::from_u16(res.status().as_u16()).unwrap();
        let body = res.text().await.unwrap_or_default();
        if status == StatusCode::METHOD_NOT_ALLOWED {
            continue;
        }
        let Some(idx) = table.iter().position(|r| r.method == method && r.path == template) else {
            misses.push(format!("UNLISTED {method} {template} -> {status}"));
            continue;
        };
        seen[idx] = true;
        let rule = &table[idx];
        let got = observed(status, &body).unwrap_or_else(|s| panic!("{method} {template} 出現未分類的 {s}"));
        if matches!(rule.decision, Some(Decision::Allowed | Decision::Pending)) {
            assert!(rule.rationale.is_some_and(|reason| !reason.trim().is_empty()), "{method} {template} 的允許／待決判定必須附理由");
        }
        if let Some(reason) = rule.rationale {
            assert!(!reason.trim().is_empty(), "{method} {template} 的權限判定必須附理由");
        }
        if template == "/api/state" {
            let state: Value = serde_json::from_str(&body).unwrap_or_else(|e| panic!("Bot /api/state 必須回 JSON：{e}: {body}"));
            let visible: Vec<&Value> = state["projects"]
                .as_array()
                .into_iter()
                .flatten()
                .flat_map(|project| project["bots"].as_array().into_iter().flatten())
                .collect();
            assert!(visible.iter().any(|bot| bot["id"] == bot_a.id), "filtered state keeps the caller: {body}");
            assert!(visible.iter().all(|bot| bot["id"] != bot_b.id), "filtered state must not include Bot B: {body}");
            assert!(state.get("hosts").is_none() && state.get("identities").is_none(), "Bot state excludes global host and identity data: {body}");
            for bot in visible {
                for field in ["persona", "args", "identity", "env", "herdr_session", "unread", "read_mark"] {
                    assert!(bot.get(field).is_none(), "Bot state must omit {field}: {bot}");
                }
            }
            assert!(!body.contains("token-a") && !body.contains("hook_token"), "Bot state excludes credential fields: {body}");
        }
        if rule.path == "/" {
            assert!(
                matches!(got, Expect::Allow | Expect::NotFound),
                "GET / 只接受嵌前端的 200 或沒嵌的 404，實際 {status}"
            );
            continue;
        }
        if let Some(ticket) = rule.open_leak {
            assert_eq!(rule.decision, Some(Decision::Pending), "open_leak 必須保留待決判定");
            assert_eq!(rule.expect, Expect::Forbidden, "{method} {template} 的 open_leak 只用於政策 403");
            let label = if ticket.is_empty() { "無票" } else { ticket };
            assert!(
                matches!(got, Expect::Allow),
                "{method} {template} 標成仍放行（{label}）但現在是 {status} {}，拿掉 open_leak",
                body.chars().take(180).collect::<String>()
            );
        } else if !matches_expect(rule.expect, got) {
            panic!("{method} {template} 期望 {:?} 實際 {status} {}", rule.expect, body.chars().take(180).collect::<String>());
        }
    }
    for (rule, hit) in table.iter().zip(seen) {
        if !hit {
            misses.push(format!("UNUSED {} {}", rule.method, rule.path));
        }
    }
    assert!(misses.is_empty(), "允許表與 router 不一致：\n{}", misses.join("\n"));
}

/// #855：把回覆公開到分享頁只有使用者能決定；Bot 帶 `share_reply_visible:true` 在任何副作用前就 403。
async fn share_prompt_server() -> (crate::testing::Env, u16, String, String) {
    let env = crate::testing::env().await;
    env.app.set_startup_ready(true);
    let bot_a = crate::testing::claude_bot(&env.app, &env.project_id, "share-caller").await;
    let bot_b = crate::testing::claude_bot(&env.app, &env.project_id, "share-target").await;
    sqlx::query("UPDATE bots SET hook_token='token-a' WHERE id=?")
        .bind(&bot_a.id)
        .execute(&env.app.db)
        .await
        .unwrap();
    crate::share::store::insert_share_bot(&env.app.db, &bot_b.id, crate::share::store::PROFILE_TRUSTED, "/tmp/x")
        .await
        .unwrap();
    let router = router(env.app.clone());
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let port = listener.local_addr().unwrap().port();
    tokio::spawn(async move {
        let _ = axum::serve(
            listener,
            router.into_make_service_with_connect_info::<std::net::SocketAddr>(),
        )
        .await;
    });
    (env, port, bot_a.id, bot_b.id)
}

#[tokio::test]
async fn a_bot_cannot_publish_a_share_reply_with_its_prompt() {
    let (env, port, a, b) = share_prompt_server().await;
    let url = format!("http://127.0.0.1:{port}/api/bots/{b}/prompt");
    let flagged = reqwest::Client::new()
        .post(&url)
        .header("content-type", "application/json")
        .header("X-AM-Bot-Id", &a)
        .header("X-AM-Bot-Token", "token-a")
        .body(r#"{"text":"x","client_request_id":"w-public-1","share_reply_visible":true}"#)
        .send()
        .await
        .unwrap();
    assert_eq!(flagged.status(), StatusCode::FORBIDDEN, "a Bot may not flag a share reply");
    let body = flagged.text().await.unwrap();
    assert!(body.contains("\"reason\":\"user_only\""), "{body}");
    let visible: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM share_reply_visible").fetch_one(&env.app.db).await.unwrap();
    assert_eq!(visible, 0, "nothing is published");
    let turns: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM turns WHERE client_request_id='w-public-1'")
        .fetch_one(&env.app.db)
        .await
        .unwrap();
    assert_eq!(turns, 0, "a refused request leaves no side effect");

    let plain = reqwest::Client::new()
        .post(&url)
        .header("content-type", "application/json")
        .header("X-AM-Bot-Id", &a)
        .header("X-AM-Bot-Token", "token-a")
        .body(r#"{"text":"x","client_request_id":"w-public-2"}"#)
        .send()
        .await
        .unwrap();
    let plain_status = plain.status();
    let plain_body = plain.text().await.unwrap();
    assert!(!(plain_status == StatusCode::FORBIDDEN && plain_body.contains("\"reason\":\"user_only\"")), "{plain_status} {plain_body}");
}

#[tokio::test]
async fn the_user_may_flag_a_share_reply() {
    let (_env, port, _a, b) = share_prompt_server().await;
    let response = reqwest::Client::new()
        .post(format!("http://127.0.0.1:{port}/api/bots/{b}/prompt"))
        .header("content-type", "application/json")
        .header("X-AM-Token", "test-token")
        .body(r#"{"text":"x","client_request_id":"w-public-3","share_reply_visible":true}"#)
        .send()
        .await
        .unwrap();
    let status = response.status();
    let body = response.text().await.unwrap();
    assert!(!(status == StatusCode::FORBIDDEN && body.contains("user_only")), "{status} {body}");
}

/// #989：一般 Bot 在**自己的**專案與回合上也不能打網頁專用的寫入（群組聊天、建任務、撤回、放棄）。
/// 這類不是「別人的資源」，所以不在 Bot-A-to-B 的探測表裡，要在這裡直接測。
async fn plain_bot_in_its_own_project() -> (crate::testing::Env, u16, String) {
    let env = crate::testing::env().await;
    env.app.set_startup_ready(true);
    let bot_a = crate::testing::claude_bot(&env.app, &env.project_id, "own-project-bot").await;
    sqlx::query("UPDATE bots SET hook_token='token-a' WHERE id=?")
        .bind(&bot_a.id)
        .execute(&env.app.db)
        .await
        .unwrap();
    let router = router(env.app.clone());
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let port = listener.local_addr().unwrap().port();
    tokio::spawn(async move {
        let _ = axum::serve(listener, router.into_make_service_with_connect_info::<std::net::SocketAddr>()).await;
    });
    (env, port, bot_a.id)
}

#[tokio::test]
async fn a_plain_bot_cannot_withdraw_or_abandon_its_own_turn() {
    let (env, port, a) = plain_bot_in_its_own_project().await;
    let conversation = crate::db::conversation_id(&env.app.db, &a).await.unwrap();
    let turn = crate::db::ulid();
    sqlx::query(
        "INSERT INTO turns (id, conversation_id, origin, status, delivery, prompt_text, created_at, awaits_idle)
         VALUES (?,?,'web','queued','pending','y1 撤回測試',?,1)",
    )
    .bind(&turn)
    .bind(&conversation)
    .bind(crate::db::now())
    .execute(&env.app.db)
    .await
    .unwrap();
    let client = reqwest::Client::new();
    for path in ["withdraw", "abandon"] {
        let response = client
            .post(format!("http://127.0.0.1:{port}/api/turns/{turn}/{path}"))
            .header("content-type", "application/json")
            .header("X-AM-Bot-Id", &a)
            .header("X-AM-Bot-Token", "token-a")
            .body("{}")
            .send()
            .await
            .unwrap();
        assert_eq!(response.status(), StatusCode::FORBIDDEN, "{path}");
        let body = response.text().await.unwrap();
        assert!(body.contains("\"reason\":\"user_only\""), "{path}: {body}");
    }
    let status: String = sqlx::query_scalar("SELECT status FROM turns WHERE id=?").bind(&turn).fetch_one(&env.app.db).await.unwrap();
    assert_eq!(status, "queued", "a refused withdraw or abandon must not touch the turn");
}

/// #990：一般 Bot 經跨 bot 的 `prompt` 不能用 `start_if_stopped` 替別人開機、用 `send_now` 打斷別人的回合。
/// 那等同 `start`／`interrupt`（已是 UserOrAgm），只能是使用者或登記的 AGM 角色。
#[tokio::test]
async fn a_plain_bot_cannot_start_or_interrupt_another_bot_through_prompt() {
    let (env, port, a, b) = share_prompt_server().await;
    let client = reqwest::Client::new();
    let url = format!("http://127.0.0.1:{port}/api/bots/{b}/prompt");
    for (crid, flag) in [("y2-start", "start_if_stopped"), ("y2-now", "send_now")] {
        let response = client
            .post(&url)
            .header("content-type", "application/json")
            .header("X-AM-Bot-Id", &a)
            .header("X-AM-Bot-Token", "token-a")
            .body(format!(r#"{{"text":"x","client_request_id":"{crid}","{flag}":true}}"#))
            .send()
            .await
            .unwrap();
        assert_eq!(response.status(), StatusCode::FORBIDDEN, "{flag}");
        let body = response.text().await.unwrap();
        assert!(body.contains("\"reason\":\"user_only\""), "{flag}: {body}");
    }
    let turns: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM turns WHERE client_request_id IN ('y2-start','y2-now')").fetch_one(&env.app.db).await.unwrap();
    assert_eq!(turns, 0, "a refused prompt must not open a turn on the target");
    assert!(crate::db::active_run(&env.app.db, &b).await.unwrap().is_none(), "a refused start must not start the target");

    let user = client
        .post(&url)
        .header("content-type", "application/json")
        .header("X-AM-Token", "test-token")
        .body(r#"{"text":"x","client_request_id":"y2-user","start_if_stopped":true}"#)
        .send()
        .await
        .unwrap();
    assert_ne!(user.status(), StatusCode::FORBIDDEN, "the user keeps start_if_stopped: {:?}", user.text().await);
}

/// Global identity preferences belong to the User even when a registered AGM Bot carries a
/// management role. This must stay distinct from ordinary cross-Bot management routes.
#[tokio::test]
async fn an_agm_role_bot_cannot_change_user_identity_preferences() {
    let env = crate::testing::env().await;
    env.app.set_startup_ready(true);
    let bot = crate::testing::claude_bot(&env.app, &env.project_id, "identity-prefs-writer").await;
    crate::supervisor::roles::set_env(
        &env.app.db,
        crate::supervisor::roles::Role::Responder,
        &bot.id,
        &env.project_id,
        "/tmp",
    )
    .await
    .unwrap();

    let router = router(env.app.clone());
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    let server = tokio::spawn(async move {
        axum::serve(listener, router.into_make_service_with_connect_info::<std::net::SocketAddr>()).await
    });
    let response = reqwest::Client::new()
        .put(format!("http://{addr}/api/identities/cc1/disabled"))
        .header("X-AM-Bot-Id", &bot.id)
        .header("X-AM-Bot-Token", &bot.hook_token)
        .json(&json!({"kind":"claude", "disabled":true, "host":"local"}))
        .send()
        .await
        .unwrap();
    let status = response.status();
    let body = response.text().await.unwrap();
    assert_eq!(status, StatusCode::FORBIDDEN, "AGM role Bots must not mutate User preferences: {body}");
    assert!(body.contains("user_only"), "the denial must identify the User-only policy: {body}");
    let rows: i64 = sqlx::query_scalar("SELECT count(*) FROM identity_prefs WHERE host='local' AND kind='claude' AND identity='cc1' AND disabled=1")
        .fetch_one(&env.app.db)
        .await
        .unwrap();
    assert_eq!(rows, 0, "a rejected Bot request must leave the preference unchanged");
    server.abort();
}

const BOT_ONLY: &[&str] = &["/api/spawn-authority"];
const FIXTURE: &str = concat!(env!("CARGO_MANIFEST_DIR"), "/../godaemon/contract/fixtures/scope_matrix.json");

fn expect_name(rule: &Rule) -> &'static str {
    if rule.path == "/" {
        return "allow_or_not_found";
    }
    if rule.open_leak.is_some() {
        return "allow";
    }
    match rule.expect {
        Expect::Allow => "allow",
        Expect::Forbidden => "forbidden",
        Expect::UserOnly => "user_only",
        Expect::RoleRequired => "role_required",
        Expect::Unauthorized => "unauthorized",
        Expect::NotFound => "not_found",
    }
}

fn upgrades(path: &str) -> bool {
    path == "/ws" || path.ends_with("/shells/{pane_id}/stream")
}

fn row(rule: &Rule, principal: &str, expect: &str) -> Value {
    let mut target = fill(rule.path, "$BOT_B", "$PROJECT_B");
    if rule.path == "/api/models" {
        target.push_str("?kind=codex");
    }
    let body = if rule.method == "POST" && rule.path == "/api/release-triage/verdicts" {
        release_verdicts(&release_entries())
    } else {
        request_body(rule.method, rule.path, "$BOT_A", "$BOT_B")
    };
    json!({
        "method": rule.method,
        "path": rule.path,
        "principal": principal,
        "expect": expect,
        "target": target,
        "body": body,
        "upgrade": upgrades(rule.path),
    })
}

fn render() -> String {
    let table = rules();
    let bot = table.iter().map(|rule| row(rule, "bot", expect_name(rule)));
    let user = table
        .iter()
        .filter(|rule| rule.method == "GET" && !upgrades(rule.path))
        .map(|rule| row(rule, "user", if BOT_ONLY.contains(&rule.path) { "forbidden" } else { "not_forbidden" }));
    let lines: Vec<String> = bot.chain(user).map(|row| row.to_string()).collect();
    format!("[\n{}\n]\n", lines.join(",\n"))
}

#[test]
fn the_committed_contract_fixture_matches_the_allow_table() {
    let rendered = render();
    if std::env::var_os("AM_UPDATE_CONTRACT_FIXTURE").is_some() {
        std::fs::create_dir_all(std::path::Path::new(FIXTURE).parent().unwrap()).unwrap();
        std::fs::write(FIXTURE, &rendered).unwrap();
    }
    let committed = std::fs::read_to_string(FIXTURE).unwrap_or_default();
    assert!(
        committed == rendered,
        "godaemon/contract/fixtures/scope_matrix.json is stale; rerun with AM_UPDATE_CONTRACT_FIXTURE=1 cargo test -p agents-managerd -- the_committed_contract_fixture"
    );
}

async fn contract_child(target: &Target) -> (String, String, String) {
    let app = &target.env.app;
    let child = crate::testing::claude_bot(app, "pa", "bot-a-child").await;
    sqlx::query("UPDATE bots SET managed_by='child', parent_bot_id=? WHERE id=?").bind(&target.bot_a.id).bind(&child.id).execute(&app.db).await.unwrap();
    let run_id = crate::testing::fake_run(app, &child.id).await;
    let pane = format!("pane-{}", child.id);
    let name = "bot-a-child";
    target.env.herdr.set_agent(name, &pane, true);
    sqlx::query("UPDATE runs SET native_session_id='sess-1' WHERE id=?").bind(&run_id).execute(&app.db).await.unwrap();
    let spawn = crate::db::ulid();
    let token = crate::projection::new_token();
    sqlx::query("INSERT INTO child_credentials(spawn_id,token_hash,parent_bot_id,child_name,host,herdr_session,pane_id,child_bot_id,run_id,state,created_at,expires_at) VALUES(?,?,?,?,'local','test',?,?,?,'active',?,?)")
        .bind(&spawn)
        .bind(crate::child_credentials::hash_token(&token))
        .bind(&target.bot_a.id)
        .bind(name)
        .bind(&pane)
        .bind(&child.id)
        .bind(&run_id)
        .bind(crate::db::now())
        .bind(crate::db::iso_in(900))
        .execute(&app.db)
        .await
        .unwrap();
    (spawn, token, child.id)
}

#[tokio::test]
#[ignore = "serves an isolated daemon for godaemon/contract/run-against-rust.sh"]
async fn serve_a_contract_target() {
    let path = std::path::PathBuf::from(std::env::var("AM_CONTRACT_TARGET").expect("AM_CONTRACT_TARGET"));
    let target = matrix_target().await;
    let (child_spawn, child_token, child_id) = contract_child(&target).await;
    let described = json!({
        "base_url": format!("http://127.0.0.1:{}", target.port),
        "bot_a": target.bot_a.id,
        "bot_a_token": "token-a",
        "bot_b": target.bot_b.id,
        "project_b": "pb",
        "ui_token": target.env.app.ui_token,
        "data_dir": target.env.app.data_dir,
        "home": crate::testing::fake_home(),
        "child_spawn": child_spawn,
        "child_token": child_token,
        "child_id": child_id,
    });
    let partial = path.with_extension("partial");
    std::fs::write(&partial, described.to_string()).unwrap();
    std::fs::rename(&partial, &path).unwrap();
    let deadline = std::time::Instant::now() + std::time::Duration::from_secs(600);
    while path.exists() {
        assert!(std::time::Instant::now() < deadline, "the contract runner never removed {}", path.display());
        tokio::time::sleep(std::time::Duration::from_millis(100)).await;
    }
}
