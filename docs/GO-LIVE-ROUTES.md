# Go 正式模式路由對照（Rust → Go）

本文件由腳本靜態抽取，不手抄。抽取日 2026-12-12。範圍只看路由登記與群組開關；不含認證細節與 shadow 專用拒絕規則。

## 結論（缺口先列）

1. **Rust 有、Go 沒登記：`POST /internal/emit`**（`daemon/src/api.rs:431`）。只有影子模式的 emitter 會呼叫這條（live 不建立 emitter），不需 Go 接手。正式模式已沒有 Rust 行程，這條不影響上線。
2. **Go 有、Rust 沒登記：`GET /healthz`**。Go 在頂層登記（`internal/server/register.go:10`），Rust 只有 `/api/healthz`（兩邊都有）。`/healthz` 在 Rust 會落到資產回退，不是健康檢查。需決定是否對齊或刪除。
3. **同路徑方法不同：無。**
4. **文件缺口**：`docs/GO-DAEMON.md` 的群組表沒有列出 16 個群組（`build`、`cclass`、`core`、`deploy`、`hostchain`、`hostcrud`、`hostgh`、`hostherdr`、`hostidentity`、`hostlogin`、`hostupdate`、`preview`、`projgit`、`release-triage`、`supervisor`、`ws`）。這些群組的路由預設全數仍轉 Rust，清單不完整時容易漏掉。
5. **未覆蓋的條件（抽取看不到）**：
   - `deps.forwardToRust`：live 模式的轉發目標是 `Upstream`（`http.NotFoundHandler`），等同 404。
   - 正式環境實際的 `AM_GO_P2_GROUPS` 值未查（不碰正式環境）；表 5 以文件預設「未設」為準。
   - `shadow_api.go` 的 `Refuse` 只屬於影子模式，未納入。

## 抽取結果

- Rust 登記（去重後）：284 組（method＋path）；Go 登記（排除測試專用）：284 組
- Rust 有、Go 沒有：1；Go 有、Rust 沒有：1；同路徑方法不同：0
- Go 直接服務（無群組）：29；Go 登記但受 `AM_GO_P2_GROUPS` 控制：255
- 抽取問題（需人工看）：0

### 1. Rust 有、Go 沒登記

- `POST /internal/emit`（Rust `api.rs:431`）

### 2. Go 有、Rust 沒登記

- `GET /healthz`

### 3. 同路徑方法不同

無。

### 4. Go 直接服務（無群組，不看 `AM_GO_P2_GROUPS`）

| 方法 | 路徑 |
|---|---|
| GET | `/api/bots/update-restart` |
| GET | `/api/bots/{id}/messages` |
| GET | `/api/bots/{id}/scratchpad` |
| GET | `/api/bots/{id}/scratchpad/file` |
| GET | `/api/capabilities` |
| GET | `/api/drafts` |
| GET | `/api/identity-prefs` |
| GET | `/api/intents` |
| GET | `/api/kind-prefs` |
| GET | `/api/messages/{id}/translate-record` |
| GET | `/api/model-mode` |
| GET | `/api/panes` |
| GET | `/api/projects/{id}/deleted-bots` |
| GET | `/api/projects/{id}/lineage` |
| GET | `/api/projects/{id}/lineage/stats` |
| GET | `/api/projects/{id}/panes` |
| GET | `/api/projects/{id}/schedules` |
| GET | `/api/release-triage` |
| GET | `/api/schedules/{id}` |
| GET | `/api/schedules/{id}/history` |
| GET | `/api/spawn-authority` |
| GET | `/api/supervisor/approvals` |
| GET | `/api/supervisor/assignments` |
| GET | `/api/supervisor/assignments/{id}` |
| GET | `/api/supervisor/evidence` |
| GET | `/api/supervisor/incidents` |
| GET | `/api/supervisor/leases` |
| GET | `/api/translate-records` |
| GET | `/healthz` |

### 5. Go 登記、預設（`AM_GO_P2_GROUPS` 未設）不由 Go 回應（live 回 404）的路由，依群組

| 群組 | 路由數 | 路由（方法 路徑） |
|---|---|---|
| `ai-api` | 15 | `GET /api/changelog/translation`<br>`GET /api/claude-api/balance`<br>`GET /api/claude-api/cap`<br>`GET /api/claude-api/ledger`<br>`GET /api/claude-api/settings`<br>`GET /api/claude-update/review`<br>`GET /api/openai-api/balance`<br>`GET /api/openai-api/settings`<br>`POST /api/changelog/translation`<br>`POST /api/claude-update/review`<br>`PUT /api/claude-api/balance-anchor`<br>`PUT /api/claude-api/cap`<br>`PUT /api/claude-api/settings`<br>`PUT /api/openai-api/balance-anchor`<br>`PUT /api/openai-api/settings` |
| `ai-text` | 4 | `POST /api/bots/{id}/voice/transcriptions`<br>`POST /api/messages/{id}/translate`<br>`POST /api/messages/{id}/translate-report`<br>`POST /api/pending-questions/translate` |
| `bot-ops` | 5 | `POST /api/bots/{id}/credential/rotate`<br>`POST /api/bots/{id}/fork`<br>`POST /api/bots/{id}/pane/move-to-tab`<br>`POST /api/bots/{id}/restore`<br>`PUT /api/bots/{id}/role` |
| `build` | 4 | `GET /api/build-slots`<br>`POST /build-slots/acquire`<br>`POST /build-slots/release`<br>`POST /build-slots/renew` |
| `build-remote` | 4 | `GET /api/build/remote`<br>`POST /api/build/remote/install-toolchain`<br>`POST /api/build/remote/test`<br>`PUT /api/build/remote` |
| `cclass` | 20 | `DELETE /api/bots/update-restart`<br>`DELETE /api/hosts/{name}/shell-identities/{identity}`<br>`DELETE /api/hosts/{name}/shells/{pane_id}`<br>`GET /api/hosts/{name}/shells`<br>`GET /api/hosts/{name}/shells/{pane_id}/login`<br>`GET /api/hosts/{name}/shells/{pane_id}/stream`<br>`GET /api/hosts/{name}/shells/{pane_id}/terminal`<br>`GET /api/settings/auto-update`<br>`GET /api/settings/external-access`<br>`GET /api/settings/time-zone`<br>`POST /api/bots/update-restart`<br>`POST /api/bots/{id}/promote`<br>`POST /api/hosts/{name}/shells`<br>`POST /api/hosts/{name}/shells/{pane_id}/keys`<br>`POST /api/hosts/{name}/shells/{pane_id}/login/code`<br>`POST /api/hosts/{name}/shells/{pane_id}/text`<br>`POST /api/order`<br>`PUT /api/settings/auto-update`<br>`PUT /api/settings/external-access`<br>`PUT /api/settings/time-zone` |
| `core` | 47 | `DELETE /api/bots/{id}`<br>`DELETE /api/projects/{id}`<br>`GET /api/bots/{id}/api-usage`<br>`GET /api/bots/{id}/api_fresh_target`<br>`GET /api/bots/{id}/composer-draft`<br>`GET /api/bots/{id}/pending-question`<br>`GET /api/bots/{id}/terminal`<br>`GET /api/bots/{id}/turns/{turn_id}/api-timeline`<br>`GET /api/healthz`<br>`GET /api/relay-requests`<br>`GET /api/relay/resolve`<br>`GET /api/search/messages`<br>`GET /api/session`<br>`GET /api/state`<br>`PATCH /api/bots/{id}`<br>`PATCH /api/projects/{id}`<br>`POST /api/bots/{id}/abort`<br>`POST /api/bots/{id}/api-session/retire`<br>`POST /api/bots/{id}/attachments`<br>`POST /api/bots/{id}/compact`<br>`POST /api/bots/{id}/interrupt`<br>`POST /api/bots/{id}/keep-warm/skip`<br>`POST /api/bots/{id}/keys`<br>`POST /api/bots/{id}/login`<br>`POST /api/bots/{id}/low-priority`<br>`POST /api/bots/{id}/member`<br>`POST /api/bots/{id}/prompt`<br>`POST /api/bots/{id}/recheck-status`<br>`POST /api/bots/{id}/restart`<br>`POST /api/bots/{id}/send-queued-now`<br>`POST /api/bots/{id}/start`<br>`POST /api/bots/{id}/stop`<br>`POST /api/bots/{id}/suggestion/accept`<br>`POST /api/bots/{id}/text`<br>`POST /api/projects`<br>`POST /api/projects/{id}/bots`<br>`POST /api/projects/{id}/members`<br>`POST /api/turns/{id}/abandon`<br>`POST /api/turns/{id}/withdraw`<br>`POST /hook/{provider}`<br>`POST /relay/announce`<br>`POST /relay/kids`<br>`POST /relay/pane`<br>`POST /relay/spawn/abort`<br>`POST /relay/spawn/begin`<br>`POST /relay/spawn/claim`<br>`POST /relay/spawn/finish` |
| `deploy` | 6 | `GET /api/deploy/status`<br>`POST /api/deploy/now`<br>`POST /api/deploy/wait/dismiss`<br>`POST /api/deploy/wait/escalate`<br>`POST /api/services/daemon-swap/probe/{id}`<br>`POST /api/services/daemon-swap/restart-window` |
| `drafts` | 1 | `PUT /api/drafts/{key}` |
| `github` | 4 | `GET /api/projects/{id}/issues`<br>`GET /api/projects/{id}/issues/{number}`<br>`GET /api/projects/{id}/submodules`<br>`POST /api/projects/{id}/github/refresh` |
| `herdr-maintenance` | 5 | `GET /api/supervisor/herdr-maintenance`<br>`POST /api/services/herdr-upgrade/notify`<br>`POST /api/services/herdr-upgrade/resume/{id}`<br>`POST /api/supervisor/herdr-maintenance/end`<br>`POST /api/supervisor/herdr-maintenance/open` |
| `hostchain` | 3 | `POST /api/bots/restart-idle`<br>`POST /api/hosts/{name}/agy/install`<br>`POST /api/update-chain` |
| `hostcrud` | 8 | `DELETE /api/hosts/{name}`<br>`GET /api/hosts/{name}/baseline/backups`<br>`GET /api/hosts/{name}/baseline/plan`<br>`POST /api/hosts`<br>`POST /api/hosts/{name}/baseline/apply`<br>`POST /api/hosts/{name}/baseline/restore`<br>`POST /api/hosts/{name}/reconnect`<br>`POST /api/hosts/{name}/tools/refresh` |
| `hostgh` | 3 | `GET /api/hosts/{name}/gh`<br>`POST /api/hosts/{name}/gh/cancel`<br>`POST /api/hosts/{name}/gh/login` |
| `hostherdr` | 3 | `GET /api/integration-updates`<br>`POST /api/hosts/{name}/herdr-integration`<br>`POST /api/hosts/{name}/herdr-update` |
| `hostidentity` | 4 | `DELETE /api/identities/{name}`<br>`GET /api/hosts/{name}/identities/sync-plan`<br>`POST /api/hosts/{name}/identities/sync`<br>`POST /api/identities` |
| `hostlogin` | 7 | `POST /api/hosts/{name}/agy/logout`<br>`POST /api/hosts/{name}/identities/{identity}/login`<br>`POST /api/hosts/{name}/identities/{identity}/logout`<br>`POST /api/hosts/{name}/identities/{identity}/recheck`<br>`POST /api/hosts/{name}/kinds/{kind}/logout`<br>`POST /api/hosts/{name}/kinds/{kind}/prelogin-update`<br>`POST /api/hosts/{name}/tools/install` |
| `hostupdate` | 1 | `POST /api/hosts/{name}/cli-update` |
| `ledger` | 3 | `GET /api/projects/{id}/ledger`<br>`PATCH /api/projects/{id}/ledger/{item_id}`<br>`POST /api/projects/{id}/ledger` |
| `lineage` | 6 | `PATCH /api/projects/{id}/lineage/claim/{claim_id}`<br>`POST /api/projects/{id}/lineage`<br>`POST /api/projects/{id}/lineage/advance`<br>`POST /api/projects/{id}/lineage/claim`<br>`POST /api/projects/{id}/lineage/claim/{claim_id}/abandon`<br>`POST /api/projects/{id}/lineage/retire` |
| `misc` | 4 | `GET /api/attachments/{id}`<br>`GET /api/fs/dirs`<br>`POST /api/fs/dirs`<br>`PUT /api/model-mode` |
| `misc-reads` | 9 | `GET /api/judge/settings`<br>`GET /api/judge/shadow`<br>`GET /api/mem`<br>`GET /api/mem/processes`<br>`GET /api/models`<br>`GET /api/push/settings`<br>`GET /api/push/subscriptions`<br>`GET /api/push/vapid-key`<br>`GET /api/quota` |
| `misc-writes` | 11 | `DELETE /api/push/subscriptions`<br>`GET /api/codex/stop-hook`<br>`GET /api/mem/processes/pane`<br>`POST /api/codex/stop-hook/trust`<br>`POST /api/judge/collision-check`<br>`POST /api/mem/processes/kill`<br>`POST /api/push/presence`<br>`POST /api/push/subscriptions`<br>`POST /api/push/test`<br>`PUT /api/judge/settings`<br>`PUT /api/push/settings` |
| `outbox` | 4 | `DELETE /api/bots/{id}/outbox/file`<br>`GET /api/bots/{id}/local-image`<br>`GET /api/bots/{id}/outbox`<br>`GET /api/bots/{id}/outbox/file` |
| `panes` | 5 | `POST /api/pane-authorize`<br>`POST /api/panes/{id}/adopt`<br>`POST /api/panes/{id}/close`<br>`POST /api/panes/{id}/focus`<br>`PUT /api/panes/{id}/alias` |
| `peers` | 1 | `GET /api/projects/{id}/peers` |
| `prefs` | 3 | `PUT /api/identities/{name}/agy-kickstart`<br>`PUT /api/identities/{name}/disabled`<br>`PUT /api/kinds/{kind}/disabled` |
| `preview` | 4 | `DELETE /api/bots/{id}/preview`<br>`GET /api/bots/{id}/preview`<br>`POST /api/bots/{id}/preview`<br>`POST /api/bots/{id}/preview/ticket` |
| `projgit` | 4 | `GET /api/projects/{id}/git`<br>`POST /api/projects/{id}/git/commit`<br>`POST /api/projects/{id}/git/pull`<br>`POST /api/projects/{id}/git/push` |
| `quota` | 4 | `DELETE /api/quota/reset-credit/snooze`<br>`POST /api/quota/probe`<br>`POST /api/quota/reset-credit/use`<br>`PUT /api/quota/reset-credit/snooze` |
| `readmarks` | 1 | `POST /api/bots/{id}/read` |
| `release-triage` | 4 | `POST /api/release-triage/auto`<br>`POST /api/release-triage/dispatched`<br>`POST /api/release-triage/publish`<br>`POST /api/release-triage/verdicts` |
| `rewind` | 1 | `POST /api/bots/{id}/rewind` |
| `schedules` | 9 | `DELETE /api/bots/{id}/base-snapshot`<br>`DELETE /api/schedules/{id}`<br>`GET /api/bots/{id}/base-snapshot`<br>`PATCH /api/schedules/{id}`<br>`POST /api/bots/{id}/base-snapshot/build`<br>`POST /api/projects/{id}/schedules`<br>`POST /api/projects/{id}/schedules/rebind`<br>`POST /api/schedules/{id}/run`<br>`PUT /api/bots/{id}/base-snapshot` |
| `share` | 3 | `GET /api/bots/{id}/share`<br>`POST /api/bots/{id}/share`<br>`POST /api/bots/{id}/share/rotate` |
| `supervisor` | 32 | `GET /api/supervisor`<br>`GET /api/supervisor/build-inputs`<br>`GET /api/supervisor/cli`<br>`GET /api/supervisor/handoff`<br>`GET /api/supervisor/health`<br>`GET /api/supervisor/inbox`<br>`GET /api/supervisor/maintenance/safety`<br>`GET /api/supervisor/persona`<br>`GET /api/supervisor/responder`<br>`GET /api/supervisor/responder/persona`<br>`GET /api/supervisor/state`<br>`POST /api/supervisor/approvals`<br>`POST /api/supervisor/approvals/{id}/decide`<br>`POST /api/supervisor/assignments`<br>`POST /api/supervisor/assignments/{id}/review`<br>`POST /api/supervisor/cli`<br>`POST /api/supervisor/fallback`<br>`POST /api/supervisor/inbox/{id}/ack`<br>`POST /api/supervisor/leases/{resource}/acquire`<br>`POST /api/supervisor/leases/{resource}/release`<br>`POST /api/supervisor/leases/{resource}/renew`<br>`POST /api/supervisor/ops-alerts`<br>`POST /api/supervisor/persona/adopt-embedded`<br>`POST /api/supervisor/responder/setup`<br>`POST /api/supervisor/responder/start`<br>`POST /api/supervisor/responder/stop`<br>`POST /api/supervisor/setup`<br>`POST /api/supervisor/start`<br>`POST /api/supervisor/stop`<br>`PUT /api/supervisor/handoff`<br>`PUT /api/supervisor/persona`<br>`PUT /api/supervisor/responder/persona` |
| `updates-read` | 2 | `GET /api/changelog`<br>`GET /api/upstream-updates` |
| `ws` | 1 | `GET /ws` |

## 重跑方式

1. 在 worktree 放入附錄 B 的三個輔助檔（只為抽取，不提交）。
2. `bash scripts/go-remote.sh go test -count=1 -run TestZZRouteDump -v ./cmd/agents-managerd-go > dump.raw`
3. `python3 route_audit.py <worktree 根目錄> dump.raw --md`
4. 刪除輔助檔。

## 附錄 A：抽取腳本 `route_audit.py`

```python
import re, sys, pathlib, json

REPO = pathlib.Path(sys.argv[1])
DUMP = pathlib.Path(sys.argv[2])
MERGED = {
    "claude_api.rs", "herdr_integration.rs", "openai_api_balance.rs",
    "runners/judge.rs", "runners/release_triage.rs", "runners/upstream_update.rs",
    "runners/supervisor/responder_api.rs",
}
METHODS = r"(get|post|put|patch|delete|head|options|trace)"

def strip_strings(s):
    return re.sub(r'"(?:\\.|[^"\\])*"', '""', s)

def call_args(src, open_idx):
    depth, i, n = 0, open_idx, len(src)
    in_str = False
    while i < n:
        c = src[i]
        if in_str:
            if c == "\\": i += 2; continue
            if c == '"': in_str = False
        else:
            if c == '"': in_str = True
            elif c == "(": depth += 1
            elif c == ")":
                depth -= 1
                if depth == 0: return src[open_idx + 1:i]
        i += 1
    raise SystemExit("unbalanced route call")

def non_test_lines(text):
    lines = text.split("\n")
    out, skip_depth, pending = [], 0, False
    for ln in lines:
        s = ln.strip()
        if skip_depth:
            skip_depth += ln.count("{") - ln.count("}")
            out.append("")
            continue
        if s == "#[cfg(test)]" or s.startswith("#[test]") or s.startswith("#[tokio::test"):
            pending = True
            out.append("")
            continue
        if pending and (s.startswith("mod ") or s.startswith("fn ") or s.startswith("async fn ") or s.startswith("pub fn ") or s.startswith("pub(crate) fn ") or s.startswith("pub async fn ") or re.match(r"(pub\s*(\([\w:]+\))?\s+)?(async\s+)?fn ", s)) and "{" in s:
            pending = False
            skip_depth = ln.count("{") - ln.count("}")
            out.append("")
            continue
        if not s.startswith("#["):
            pending = False
        out.append(ln)
    return out

def rust_routes():
    found, problems = [], []
    api_start = api_end = None
    api_text = (REPO / "daemon/src/api.rs").read_text()
    for idx, ln in enumerate(api_text.split("\n"), 1):
        if "let api = Router::new()" in ln: api_start = idx
        if ln.strip().startswith("let router = Router::new()"): api_end = idx
    for path in sorted((REPO / "daemon/src").rglob("*.rs")):
        rel = path.relative_to(REPO / "daemon/src").as_posix()
        if "test" in rel.lower():
            continue
        text = "\n".join(non_test_lines(path.read_text()))
        for m in re.finditer(r"\.route\(", text):
            line = text.count("\n", 0, m.start()) + 1
            arg = call_args(text, m.end() - 1)
            lit = re.match(r'\s*"((?:\\.|[^"\\])*)"', arg)
            if not lit:
                problems.append(f"{rel}:{line} non-literal path")
                continue
            p = lit.group(1)
            methods = sorted({x.upper() for x in re.findall(r"(?:^|[^\w])" + METHODS + r"\s*\(", strip_strings(arg))})
            if rel == "api.rs":
                full = "/api" + p if api_start and api_end and api_start < line < api_end else p
            elif rel in MERGED:
                full = "/api" + p
            else:
                problems.append(f"{rel}:{line} prefix unknown ({p})")
                full = p
            for mth in methods or ["ANY?"]:
                found.append((mth, full, f"{rel}:{line}"))
    return found, problems

def go_routes():
    reg, meta = set(), {}
    for raw in DUMP.read_text().splitlines():
        if "\t" not in raw: continue
        tag, _, rest = raw.partition("\t")
        if tag == "REG" and rest.startswith(("GET ", "POST ", "PUT ", "PATCH ", "DELETE ")):
            method, _, pat = rest.partition(" ")
            if not any(pat == x[1] and method == x[0] for x in meta):
                reg.add((method, pat))
        if tag == "META":
            method, pat, group, access = rest.split("\t")
            meta[(method, pat)] = (group, access)
    for (method, pat) in reg:
        meta.setdefault((method, pat), ("", "reg"))
    return meta

if __name__ == "__main__" and "--json" in sys.argv:
    rust, problems = rust_routes()
    go = go_routes()
    rust_set = {(m, p): loc for m, p, loc in rust}
    rust_set_norm = {(m, p) for m, p, _ in rust}
    rust_only = sorted(k for k in rust_set if k not in go)
    go_only = sorted(k for k in go if k not in rust_set_norm)
    rust_paths = {}
    for m, p, _ in rust:
        rust_paths.setdefault(p, set()).add(m)
    go_paths = {}
    for m, p in go:
        go_paths.setdefault(p, set()).add(m)
    method_diff = sorted((p, sorted(rust_paths[p]), sorted(go_paths[p])) for p in rust_paths if p in go_paths and rust_paths[p] != go_paths[p])
    out = {
        "rust_count": len(rust), "rust_unique": len(rust_set_norm), "go_count": len(go),
        "problems": problems,
        "rust_only": [(m, p, rust_set[(m, p)]) for m, p in rust_only],
        "go_only": [(m, p, go[(m, p)][0]) for m, p in go_only],
        "method_diff": method_diff,
        "go_forward_default": [(m, p, g) for (m, p), (g, a) in sorted(go.items()) if g],
        "go_groups": sorted({g for g, a in go.values() if g}),
    }
    json.dump(out, sys.stdout, ensure_ascii=False, indent=1)

def render(rust, problems, go, rust_set):
    rust_norm = {(m, p): loc for m, p, loc in rust}
    test_only = {"/cutover-test/counted"}
    go_clean = {k: v for k, v in go.items() if k[1] not in test_only}
    ungrouped = sorted(k for k, v in go_clean.items() if v[0] == "")
    grouped = sorted(k for k, v in go_clean.items() if v[0] != "")
    rust_only = sorted(k for k in rust_norm if k not in go_clean)
    go_only = sorted(k for k in go_clean if k not in rust_norm)
    rp, gp = {}, {}
    for m, p in rust_norm: rp.setdefault(p, set()).add(m)
    for m, p in go_clean: gp.setdefault(p, set()).add(m)
    diff = sorted(p for p in rp if p in gp and rp[p] != gp[p])
    lines = []
    w = lines.append
    w(f"- Rust 登記（去重後）：{len(rust_norm)} 組（method＋path）；Go 登記（排除測試專用）：{len(go_clean)} 組")
    w(f"- Rust 有、Go 沒有：{len(rust_only)}；Go 有、Rust 沒有：{len(go_only)}；同路徑方法不同：{len(diff)}")
    w(f"- Go 直接服務（無群組）：{len(ungrouped)}；Go 登記但受 `AM_GO_P2_GROUPS` 控制：{len(grouped)}")
    w(f"- 抽取問題（需人工看）：{len(problems)}")
    w("")
    w("### 1. Rust 有、Go 沒登記")
    w("")
    for m, p in rust_only:
        w(f"- `{m} {p}`（Rust `{rust_norm[(m, p)]}`）")
    w("")
    w("### 2. Go 有、Rust 沒登記")
    w("")
    for m, p in go_only:
        w(f"- `{m} {p}`")
    w("")
    w("### 3. 同路徑方法不同")
    w("")
    if not diff:
        w("無。")
    for p in diff:
        w(f"- `{p}`：Rust {sorted(rp[p])}，Go {sorted(gp[p])}")
    w("")
    w("### 4. Go 直接服務（無群組，不看 `AM_GO_P2_GROUPS`）")
    w("")
    w("| 方法 | 路徑 |")
    w("|---|---|")
    for m, p in ungrouped:
        w(f"| {m} | `{p}` |")
    w("")
    w("### 5. Go 登記、預設（`AM_GO_P2_GROUPS` 未設）不由 Go 回應（live 回 404）的路由，依群組")
    w("")
    w("| 群組 | 路由數 | 路由（方法 路徑） |")
    w("|---|---|---|")
    by = {}
    for m, p in grouped:
        by.setdefault(go_clean[(m, p)][0], []).append(f"{m} {p}")
    for g in sorted(by):
        items = by[g]
        w(f"| `{g}` | {len(items)} | " + "<br>".join(f"`{x}`" for x in items) + " |")
    return "\n".join(lines)

if __name__ == "__main__" and "--md" in sys.argv:
    rust, problems = rust_routes()
    go = go_routes()
    print(render(rust, problems, go, None))
```

## 附錄 B：一次性 dump 輔助（不提交）

`internal/deps/zz_routedump.go`（只為抽取，不提交）：

```go
package deps

import "strconv"

func ZZRouteMeta() []string {
	routeMetaMu.RLock()
	defer routeMetaMu.RUnlock()
	out := make([]string, 0, len(routeMeta))
	for _, r := range routeMeta {
		out = append(out, r.method+"\t"+r.pattern+"\t"+r.group+"\t"+strconv.Itoa(int(r.access)))
	}
	return out
}
```

`internal/routes/zz_routedump.go`（只為抽取，不提交）：

```go
package routes

func ZZRoutes() []string {
	mu.Lock()
	defer mu.Unlock()
	out := make([]string, 0, len(registry))
	for _, r := range registry {
		out = append(out, r.pattern)
	}
	return out
}
```

`cmd/agents-managerd-go/zz_routedump_test.go`（只為抽取，不提交）：

```go
package main

import (
	"fmt"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
)

func TestZZRouteDump(t *testing.T) {
	for _, l := range routes.ZZRoutes() {
		fmt.Println("REG\t" + l)
	}
	for _, l := range deps.ZZRouteMeta() {
		fmt.Println("META\t" + l)
	}
}
```

