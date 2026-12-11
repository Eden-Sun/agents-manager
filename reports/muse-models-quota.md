# Muse Code：模型與額度（#2561）

實測版本 Muse Code 1.4.28（1.4.28-R10562.1），Ubuntu 本機，2026-12-11。與 `reports/muse-cli-probe.md`（分支 `docs/muse-probe`）互補；兩份有出入的地方以本檔第 1、2 節的實測為準（預設模型、每個模型的強度、切換會寫回設定檔）。

## 1. 模型（實測）

### 1.1 `muse exec --list-models`

```
muse-wonder-1.0
muse-ember-1.1
muse-ember-1.0
muse-spark-1.3
muse-spark-1.2
```

- stdout 一行一個 id，沒有顯示名稱、預設標記、強度。結束碼 0。約 1 秒，不耗模型回合。
- stderr 會多一行 `muse: local session messaging disabled: session logging is required`，解析時只讀 stdout。
- `--list-models --json` 不支援：`--list-models cannot be used with --json`，結束碼 2。
- 未登入：`not logged in`，非 0 結束。
- 沒有 tier／fast 之類的服務等級選項。

### 1.2 模型目錄檔（預設、強度、context 的來源）

`${XDG_DATA_HOME:-~/.local/share}/muse/model-catalog/<provider>__p<profile>.json`（實測只有一個 `*.json`；另有 `*.credential`、`*.lock` 不要讀）。CLI 登入後抓一次並快取；`--list-models` 的 5 個就是這份檔案裡 `visibility == "visible"` 的列。

```json
{ "schema_version": 3, "source": "provider_catalog", "provider_id": "meta",
  "rows": [ { "model_id": "muse-wonder-1.0", "display_label": "muse-wonder-1.0",
              "is_default": true, "is_current": true, "visibility": "visible",
              "context_limit": 1007997, "output_limit": 128000,
              "reasoning_effort_variants": [ {"tier": "high", "description": null}, … ],
              "background_agent_model": "muse-spark-1.3", "release_date": "2026-10-12" } ] }
```

| model_id | visibility | is_default | 強度（`reasoning_effort_variants`） | context_limit |
|---|---|---|---|---|
| muse-wonder-1.0 | visible | **true** | minimal low medium high xhigh max | 1007997 |
| muse-ember-1.1 | visible | false | minimal low medium high xhigh max | 1007997 |
| muse-ember-1.0 | visible | false | minimal low medium high xhigh max | 1007997 |
| muse-spark-1.3 | visible | false | minimal low medium high xhigh max | 1007997 |
| muse-spark-1.2 | visible | false | minimal low medium high xhigh（沒有 max） | 1007997 |
| `*-contributor`、muse-image-1.0、assetgen-nano-1.0 | hidden | false | — | — |

- **預設模型＝`muse-wonder-1.0`**（目錄檔 `is_default`）。`--list-models` 與 `/model` 選單都不標預設。
- 每個模型的預設強度：`muse model-profile show <id>` 印 `default_reasoning_effort   high`（5 個都是 high；這個指令對不存在的 id 也照印，不能拿來驗證 id）。
- `ultra`：旗標與 `/effort` 都收，但實測回 `reasoning effort ultra is not available (gate ultra_reasoning_effort is closed); using xhigh`。`none`：旗標收，目錄檔沒列。兩者都不放進清單。

### 1.3 啟動時指定

- `muse --model <id> --reasoning-effort <tier>`（別名 `--effort`），`muse exec` 同名旗標。tier：`none|minimal|low|medium|high|xhigh|max|ultra`。
- 環境變數 `MUSE_MODEL`（binary 字串，未實測優先序）。
- **旗標優先於設定檔、而且不寫回設定檔**（實測：`settings.json` 為 `model=muse-ember-1.1`／`reasoning_effort=low` 時，不帶旗標的 `exec` 用 ember-1.1；帶 `--model muse-spark-1.2 --reasoning-effort minimal` 用 spark-1.2，結束後設定檔不變）。
- 不帶旗標時讀 `$XDG_CONFIG_HOME/muse/settings.json` 的 `model`、`reasoning_effort`、`model_reasoning_efforts`（每個模型各自的強度）；都沒有才是目錄檔預設＋high。
- 實際生效的模型可從 `exec --json` 的 `run.model.configured`（`payload.model_id`，`source: "startup"`）或 TUI 狀態列（`<model> · <effort> · <cwd> · <approval>`）確認。

### 1.4 執行中切換

- `/model <id>`：立刻生效，畫面印 `Model set to <id>`，狀態列更新。`/model` 不帶參數開選單（5 個，↑↓／Enter／Esc）。
- `/effort <tier>`：立刻生效，狀態列更新。`/effort` 不帶參數開選單（實測 ember-1.0 列出 minimal～max）。
- **兩者都會寫回該身份的 `settings.json`**（`model`、`reasoning_effort`／`model_reasoning_efforts`）。實測把設定檔換成唯讀掛載後，畫面出現 `model changed to …; settings save failed: failed to write settings file …` 與 `could not save the reasoning effort default: …`，切換本身仍生效。
  後果：同一個身份的 bot 共用一份設定檔，一顆 bot 的 `/model` 會變成其他**不帶旗標啟動**的 muse 的預設。所以 daemon 啟動 muse 一律要帶 `--model` 與 `--reasoning-effort`。
- session log 有 `runtime.model_reconfigure.completed` 事件（細節歸 session log 那份報告）。
- 送字注意：斜線指令文字與 Enter 同時送出時 Enter 會被吃掉，要分開送（文字 → 停約 1 秒 → Enter），跟 grok 探測的作法一樣。

## 2. 用量與額度（實測）

### 2.1 `muse usage [--json]`

```
Tier: Muse Code Everyday Usage
Window: 5% used, resets in 4h 50m
Weekly: 1% used, resets in 2d 7h
```

```json
{"allowance":{"asOfMs":1797005202232,"source":"mint","tier":"Muse Code Everyday Usage",
  "weekly":{"resetsAtMs":1797206400000,"usedPercent":1},
  "window":{"resetsAtMs":1797022653000,"usedPercent":5}},
 "hint":null,"reason":null,"schemaVersion":1}
```

- 不耗模型回合，約 0.9 秒，結束碼 0。未登入：`muse usage: not logged in: run \`muse login\` first`，結束碼 1。
- **兩個窗**：`window`＝短窗（實測重置在首次使用後 5 小時，滾動窗），`weekly`＝週窗（實測重置在週一 00:00 UTC）。`usedPercent` 是**已用**、整數；`resetsAtMs` 是 epoch 毫秒。
- `tier` 是方案名。binary 另有 `no_allowance`、`server_sent_no_usage` 字樣：沒有訂閱額度時 `allowance` 可能缺或為 null，`reason`／`hint` 帶原因（未實測到）。
- 這是唯一不需要 TUI 的權威來源。

### 2.2 其他來源

| 來源 | 內容 | 評估 |
|---|---|---|
| `exec --json` 的 `run.usage` 事件（stream `exec.usage`，`durability: "ephemeral"`） | `allowance`（蛇形命名：`as_of_ms`、`window.used_percent`、`window.resets_at_ms`、`weekly.*`，`source: "stream"`、`tier: null`）＋每模型 `input_tokens`／`cached_tokens`／`output_tokens`／`reasoning_tokens`、`calls` | 每個回合隨回應串流帶回額度；但 ephemeral，**不寫進 session.jsonl**，只有 headless stdout 看得到 |
| TUI `/usage` 面板 | session token 統計＋`Subscription · <tier>`、`Current N% used · Resets at 8:57 PM`、`Weekly N% used · Resets Dec 14 at 12:00 AM`、`as of …` | 時間是本地時區的顯示字串，不如 JSON；不採用 |
| TUI 狀態列 | 只有模型、強度、cwd、核准模式 | 沒有額度 |
| session.jsonl | 每回合 token（`goal_usage_attribution`、`model_completed.usage`） | 沒有額度百分比 |
| HTTP 回應標頭 | binary 只有 `retry-after`、`x-fb-request-id`、`x-meta-ai-gateway-*`，沒有 ratelimit 類標頭 | 額度走回應串流，不走標頭 |
| `~/.local/share/muse/pace-guardrail/<帳號>/<短窗重置秒>.json` | `{session_id, qualified, shown, emitted}` | 用量節奏提醒的去重紀錄，不是額度 |

結論：daemon 用 `muse usage --json` 輪詢；hook（`PostLLMCall`）若帶得到 allowance 再當即時來源補上（要看 hooks 那份報告的 payload，本檔不依賴它）。

### 2.3 身份

多帳號＝對 muse 行程設 `XDG_CONFIG_HOME`（`muse usage`、`--list-models` 都跟著它讀 `auth.json` 與 `settings.json`）。實測 `MUSE_AUTH_PATH` 只有 launcher 用，binary 不理（設了仍回 `not logged in`）。模型目錄檔在 `XDG_DATA_HOME`，身份只換 `XDG_CONFIG_HOME` 時多個帳號共用同一個資料目錄，檔名含 provider 與 profile 片段。

## 3. daemon 現況（讀碼）

### 3.1 `/api/models`

- `daemon/src/runners/models.rs`
  - `list(app, host, kind, identity, refresh)`：記憶體快取 `app.models_cache`，key＝`{host}/{kind}/{identity}`，TTL 10 分鐘；`fetch` 成功且 `source != "static"` 時 `save_last_known`（`{data_dir}/models-last/…json`），失敗時 `fallback_last_known`（回應帶 `stale: true`）。
  - `fetch(...)`：`match kind`——codex＝app-server `model/list`；grok＝`grok models` 文字＋`models_cache.json`／`config.toml` 補強；claude＝寫死清單＋讀 `settings.json` 的強度；agy＝`agy models`（遠端 ssh 失敗改 pane）；其他 `bail!("unknown kind")`。回傳 `{kind, host, source, fetched_at, models}`。
- `crates/am-base/src/models.rs`：各 kind 的純解析函式（`grok_models_from_text`、`enrich_grok_models`、`codex_models_from_rpc`…）、`identity_home_dir(app, host, identity, kind, var)`、`home_file_expr`、`read_optional_text`。
- 模型列的欄位（`web/src/api/types.ts` `ModelInfo`）：`id`、`display_name`、`description`、`is_default`、`default_effort`、`account_default_effort?`、`efforts[]`、`context_window?`、`service_tiers[]`。
- `daemon/src/runners/models_refresh.rs`：一般 Bot 快取未命中時的背景刷新（同一條 `list(refresh=true)` 管線，kind 無關）。
- Go 版對應：`godaemon/internal/runners/runaux/models.go` 的 `Models.fetch` 與 `models_files.go`。

### 3.2 `/api/quota`

- 資料型別 `crates/am-core/src/lib.rs`：`Quota { five_hour, seven_day, …, limit_hit, plan, updated_at, source, account, host }`、`Window { used_pct, resets_at, observed_at }`。
- 存放與 key `crates/am-base/src/quota.rs`：`quota_key(host, base)`（本機裸 key，遠端 `<host>/`）、`quota_base_for_host`（身份是否共用預設帳號看 `pane_identity::config_dir_var(kind)`）、`set_fenced(app, host, base, q, &fence)`（寫快取＋DB `quota_cache`＋推 `quota_updated`）、`snapshot`、`STALE_AFTER` 30 分鐘、`probe_lock(host)`、`pollable_hosts`、`for_each_host`。
- 各 kind 的來源：
  - codex：`runners/quota.rs::refresh_codex`——app-server `account/rateLimits/read` → `quota_from_codex`；`refresh_codex_identities` 對每個有自己 `CODEX_HOME` 的身份各問一次；另有狀態列與撞限橫幅補充；`spawn_codex_poller`。
  - claude：statusLine hook 為主，`runners/quota_claude.rs::refresh_claude` 跑 `claude -p "/usage"`；`POST /api/quota/probe` 強制重跑。
  - grok：`runners/quota_grok.rs::refresh_grok`——開探測 pane 送 `/usage`、讀畫面（`am-base/src/quota_grok.rs::parse_probe_screen`）；`refresh_grok_if_due`＋`spawn_grok_poller`（失敗 `park`，未登入不探）。
  - agy：`runners/quota_agy.rs`——探測 pane，含身份輪詢、登入監看、退避。
- `daemon/src/api.rs::get_quota`：`refresh=1` 時每台主機 `tokio::join!(refresh_codex, refresh_claude, refresh_grok, refresh_agy)`，最多等 20 秒；回 `quota::snapshot`。
- 輪詢啟動：`daemon/src/serve.rs`（`spawn_grok_poller` 等）；`runners/background_tracking_tests.rs` 逐一檢查每個 poller 有被追蹤、shutdown 會停。

## 4. muse 接法（設計）

原則：muse 兩件事都是「跑一個約 1 秒的 CLI、解析 stdout／讀一個檔」，不需要探測 pane、app-server 或 TUI。照 codex 的結構（直接問、每個身份各問一次），不照 grok／agy 的 pane 探測。

### 4.1 共用：身份與指令列

- `crates/am-base/src/pane_identity.rs::config_dir_var`：加 `"muse" => Some("XDG_CONFIG_HOME")`（額度 key 與 `identity_shares_default` 靠它；與 kind 管線那一票是同一行，誰先合誰加）。
- 新檔 `crates/am-base/src/muse.rs`（純函式＋腳本字串，附單元測試）：
  - `muse_cli_script(exe, config_home: Option<&str>, args) -> String`：`{XDG_CONFIG_HOME=… }MUSE_NO_AUTO_UPDATE=1 {exe} {args} 2>/dev/null </dev/null`。用 `home_env_prefix("XDG_CONFIG_HOME", dir)`；一律帶 `MUSE_NO_AUTO_UPDATE=1`（否則 launcher 可能在探測時下載約 450 MB 的新版）。
  - cwd 用該主機的 HOME（跟 grok 探測一樣取 `home_for_fence`）；不在 `/tmp` 底下跑（`exec` 在 `/tmp` 當 workspace 會啟動失敗）。
  - 逾時 30 秒（本機 `sh_local_stdout`，遠端 `conn.ssh_exec_path_timeout`）。

### 4.2 models

改 `daemon/src/runners/models.rs::fetch`，在 `"agy"` 前加一臂：

```
"muse" => {
    let cfg_home = identity_home_dir(app, host, identity, "muse", "XDG_CONFIG_HOME").await?;
    let exe = cached_path(app, host, "muse") 或 "muse";
    let text = 跑 muse_cli_script(exe, cfg_home, "exec --list-models");
    let ids = muse_ids_from_text(&text);            // 空 → bail!("could not parse `muse exec --list-models` output …")
    let catalog = read_optional_text(app, host, <XDG_DATA_HOME 或 ~/.local/share>/muse/model-catalog/*.json 中 provider_id=="meta" 的那份);
    let settings = read_optional_text(app, host, home_file_expr(cfg_home, ".config/muse", "settings.json"));
    ("muse-cli", muse_models(ids, &catalog, &settings))
}
```

`crates/am-base/src/muse.rs` 的純函式：

- `muse_ids_from_text(text) -> Vec<String>`：逐行 trim，只收符合 `^[a-z0-9][a-z0-9.-]*$` 的行（擋掉混進 stdout 的提示），去重、保序。
- `muse_models(ids, catalog_json, settings_json) -> Vec<Value>`：以 `ids` 為準（清單的權威是 CLI），目錄檔只用來補欄位；目錄檔讀不到或格式不符時照樣回清單。每列：

| 欄位 | 值 |
|---|---|
| `id` | CLI 的 id |
| `display_name` | 目錄檔 `display_label`，沒有就同 id |
| `description` | `""` |
| `is_default` | 目錄檔 `is_default`；目錄檔缺時全部 false（前端不預選，bot 一定要自己帶模型） |
| `default_effort` | `"high"`（`model-profile` 實測值；寫成常數 `MUSE_DEFAULT_EFFORT`） |
| `account_default_effort` | `settings.model_reasoning_efforts[id]`，沒有再取 `settings.reasoning_effort`；都沒有省略 |
| `efforts` | 目錄檔 `reasoning_effort_variants[].tier`，依固定順序 `minimal, low, medium, high, xhigh, max` 排序（檔案裡是字母序）；目錄檔缺時用 `["minimal","low","medium","high","xhigh"]`（5 個模型的交集） |
| `context_window` | 目錄檔 `context_limit` |
| `service_tiers` | `[]` |

- `list` 不用改：`source = "muse-cli"` 不是 `static`，自動 `save_last_known`、失敗時回上次清單（`stale: true`）；快取 key 已含 identity。
- `models_refresh.rs` 不用改（kind 無關）；kind 白名單若在路由層（`api.rs` 的 `kind` 檢查、`am-config` 的 `KINDS`）由 kind 管線那一票加 `muse`。
- 測試（`crates/am-base/src/muse.rs` 內）：5 行清單解析；stdout 混入雜行；目錄檔完整／缺檔／壞 JSON；spark-1.2 沒有 max；settings 的每模型強度優先於全域。fixture 用第 1.2 節的欄位自己寫，不放真實檔案（檔名與目錄含帳號片段）。

### 4.3 啟動與執行中切換（給 lifecycle／kind 管線的介面）

- 啟動指令一律帶 `--model <bot.model>` 與 `--reasoning-effort <bot.effort>`；bot 沒設模型時取 `/api/models` 的 `is_default`，沒設強度時取該列 `default_effort`。不可省略旗標（第 1.4 節：設定檔會被別顆 bot 的切換改掉）。
- `crates/am-lifecycle/src/lifecycle/slash.rs::live_slash_command`：`("claude" | "agy", "effort")` 與 `("claude" | "agy", "model")` 兩臂各加 `"muse"`（`/effort <tier>`、`/model <id>`，強度小寫）。送出方式走既有的分段送字（文字與 Enter 分開）。
- 強度驗證：PATCH 的 `effort` 不在該模型 `efforts` 內時回錯，不送 slash（`ultra` 會被 CLI 靜默降成 xhigh，`max` 在 spark-1.2 不存在）。
- 已知限制：live 切換會把值寫進該身份的 `settings.json`。因為啟動一律帶旗標，不影響 AG Man 的 bot；使用者手動開的 muse 會吃到。記在 `docs/SPEC.md` 的 muse 段。

### 4.4 quota

新檔 `daemon/src/runners/quota_muse.rs`（`runners/mod.rs` 加 `pub mod quota_muse;`）：

- `refresh_muse(app, host) -> Result<bool>`：
  1. `identity_prefs::kind_disabled(host, "muse")` → `Ok(false)`。
  2. 取 `fence`；`tools` 沒這台就 `tools::detect`；`cached_path(app, host, "muse")` 沒有 → `Ok(false)`（沒裝，額度維持 null）。
  3. 預設帳號：跑 `muse_cli_script(exe, None, "usage --json")` → `quota_from_muse_usage` → `set_fenced(app, host, "muse", q, &fence)`。
  4. `refresh_muse_identities`：對該主機每個 `kind == "muse"` 且 env 有 `XDG_CONFIG_HOME` 的身份各跑一次，base＝`quota_base_for_host(app, host, "muse", Some(name))`（即 `muse:<身份>`）。單一身份失敗只 `warn`，不影響其他身份（照 `refresh_codex_identities`）。
  5. 輸出含 `not logged in`（結束碼 1）→ 回 `NotLoggedIn` 類錯誤，不寫額度；`tools` 的 `logged_in` 交給登入那一票的偵測，這裡不改。
- `refresh_muse_if_due`＋`spawn_muse_poller(app)`：照 `spawn_grok_poller` 的骨架（`background_loop::spawn_restartable`、`for_each_host(pollable_hosts)`、失敗 `park` 15 分鐘、shutdown 可停）。週期 5 分鐘（一次約 1 秒、不耗回合；`STALE_AFTER` 是 30 分鐘）。不需要 `probe_lock`（不開 pane）。
- `crates/am-base/src/quota.rs` 加純函式 `quota_from_muse_usage(v: &Value) -> Option<Quota>`：

| `Quota` 欄位 | 來源 |
|---|---|
| `five_hour` | `allowance.window` → `Window { used_pct: usedPercent, resets_at: resetsAtMs 轉 RFC3339, observed_at: None }` |
| `seven_day` | `allowance.weekly` 同上 |
| `plan` | `allowance.tier` |
| `source` | `"muse-usage"` |
| `updated_at` | `db::now()`（不用 `asOfMs`，與其他 kind 一致） |
| 其餘 | `None` |

  兩個窗都讀不出來（`allowance` 缺、null、`schemaVersion != 1` 且欄位對不上）回 `None`，呼叫端當探測失敗、不寫入，舊值保留（同 codex #1506 的規則）。同一函式也收蛇形命名（`used_percent`／`resets_at_ms`），之後接 `run.usage` 或 hook 時共用。
- 撞限（`limit_hit`）：這次不做專屬偵測。窗到 100% 時既有的 low／critical 計算照常；muse 撞限時的 TUI 橫幅與錯誤文字未實測（要真的用完才看得到），列為後續。
- 接線：
  - `daemon/src/api.rs::get_quota`：`tokio::join!` 加 `quota_muse::refresh_muse`，結果陣列加 `("muse", muse)`。
  - `daemon/src/serve.rs`：`runners::quota_muse::spawn_muse_poller(app.clone());`。
  - `runners/background_tracking_tests.rs`：加一行 `tracked_and_stops(false, …::spawn_muse_poller)`。
  - `crates/am-base/src/quota.rs::snapshot`：「每台主機的基本 kind 一定在 map」的清單是否加 `muse` 由前端需求決定；建議**不加**（沒裝 muse 的主機不必多一格 null），裝了、讀到才出現，同 `agy`。
  - `POST /api/quota/probe`：維持只收 `claude`；muse 的 `refresh=1` 本來就是權威來源。
  - 不新增路由，`bot_scope_matrix.rs` 不用動；不動 schema，`SCHEMA_VERSION` 不用升。
- 測試：`quota_from_muse_usage` 的駝峰／蛇形／缺窗／null allowance；`refresh_muse` 在沒裝 muse 的假主機回 `Ok(false)`（照 `quota_grok_probe_tests.rs`）；假 `muse` 腳本回 `not logged in` 時不寫額度。

### 4.5 Go 移植（另記，不在這一輪）

`godaemon/internal/runners/runaux/models.go` 的 `fetch` 加 `case "muse"`；`godaemon/internal/quota` 加 muse 來源；fixture 由 Rust 版產生。

### 4.6 `docs/API.md` 要加的內容

- 第 12.1 節標題的 kind 列舉加 `muse`：`GET /api/models?kind=claude|codex|grok|agy|muse&…`。
- 第 12.1 節補一段：

  > **muse**：`source = "muse-cli"`。清單來自 `muse exec --list-models`（以該身份的 `XDG_CONFIG_HOME` 執行，需已登入）；`is_default`、`efforts`、`context_window` 取自 CLI 的模型目錄檔（`~/.local/share/muse/model-catalog/`），讀不到時 `is_default` 全為 false、`efforts` 為 `minimal`～`xhigh`。`default_effort` 為 `high`；`account_default_effort` 是該身份 `settings.json` 的 `model_reasoning_efforts[<id>]` 或 `reasoning_effort`。`service_tiers` 恆為空。未登入或 CLI 失敗時回上次抓到的清單（`stale: true`），沒有上次清單回錯誤。

- 「最後抓到的清單」那段的括號 `（codex／grok／agy，來源不是 static）` 加 `muse`。
- 第 12.4 節 JSON 範例加一格：

  ```json
  "muse": { "five_hour": {"used_pct": 5.0, "resets_at": "…", "low": false, "critical": false}, "seven_day": {"used_pct": 1.0, "resets_at": "…", "low": false, "critical": false}, "plan": "Muse Code Everyday Usage", "updated_at": "…", "source": "muse-usage", "host": "local" }
  ```

- 第 12.4 節 key 說明：home 變數列舉加「muse＝`XDG_CONFIG_HOME`」；有自己 `XDG_CONFIG_HOME` 的身份寫 `muse:<身份>`。
- 第 12.4 節補一段：

  > **muse**：來源是 `muse usage --json`（不耗模型回合），每 5 分鐘、以及 `refresh=1` 時各身份各問一次。`five_hour` 對應 CLI 的 `window`（短窗），`seven_day` 對應 `weekly`，`plan` 是 `tier`。未登入或沒有訂閱額度時不寫入，該格維持 `null` 或上一筆讀數。

- `docs/SPEC.md` §14（額度）與 §4.4a（不重啟套用設定）各補一句 muse（來源、live 切換會寫回 `settings.json`、啟動一律帶旗標）。

## 5. 沒做到與風險

- 遠端主機（m4p）未實測：macOS 上 `XDG_DATA_HOME` 預設路徑、非互動 ssh 能否讀到憑證（agy 在 macOS 就讀不到 Keychain）都要等那台裝好再驗；讀不到時要比照 agy 改 pane 探測。
- 撞限時的行為（錯誤文字、`reason`／`hint` 內容、`no_allowance`）未實測。
- `MUSE_MODEL` 與旗標、設定檔的優先序未實測；設計不依賴它。
- TUI 切換的實測在自己的 shell 裡用 tmux 做（herdr 把跑著 muse 的 shell pane 認成 agent pane 後，daemon 拒絕對它 `send-text`／`send-keys`／`close`，回 `agent_pane_forbidden`）；設定檔用唯讀掛載隔離，沒有動到共用的 `~/.config/muse/settings.json`。
- 模型目錄檔是 CLI 的內部快取（`schema_version: 3`），格式可能隨版本改；設計已讓它缺席時仍回可用清單。
