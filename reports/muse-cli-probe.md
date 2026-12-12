# Meta Muse Code（kind: `muse`）CLI 探勘報告（#2561 階段 1）

- 實測日期：2026-12-11（Ubuntu x86_64，本機）；版本 `Muse Code 1.4.28 (1.4.28-R10562.1)`，channel `muse-stable`。
- 每項標示：**實測**＝本機跑過並看到結果；**字串**＝從 binary 內嵌字串／說明文字讀到，未實際觸發；**未測**＝沒驗。
- 報告不含帳號、token、主機位址；路徑中的探勘工作目錄寫成 `<ws>`。

## 0. 重點摘要（給 daemon／前端先看）

1. **一般 Meta 帳號可用**（實測）：裝機下載不需登入；`muse login` 走 device code（不開瀏覽器），使用者核准後 `Model API access verified`。
2. **hooks 是 Claude 相容格式**（實測）：`settings.json` 的 `hooks` 物件 `{ "<Event>": [{ "hooks": [{ "type": "command", "command": "...", "timeout": 5 }] }] }`，stdin 收 JSON，欄位 `hook_event_name`／`session_id`／`turn_id`／`cwd`／`model`／`prompt`／`last_assistant_message`，可直接沿用 claude 的 hook 接收路徑。
3. **herdr 已原生判讀 muse**（實測）：`herdr pane list` 給 `agent: "muse"`，狀態 `working`／`blocked`（提問、信任提示）／`done`／`idle` 正確；但 `agent_session` 為 `null`，session id 要從 hook 取得。
4. **本機 sandbox 壞**（實測）：預設 bubblewrap 在這台失敗（`bwrap: loopback: Failed RTM_NEWADDR: Operation not permitted`），shell 工具全部無法執行。AG Man 啟動必帶 `--disable-sandbox`（或 `--yolo`）。
5. **Contributor mode 預設開**（實測）：TUI 開頭顯示「Contributor mode is on, so your content may be used for product improvement」。AG Man 啟動建議帶 `--contributor-mode off`（只影響該次執行，不寫設定）。
6. **會讀 Claude／Codex 的個人設定**（實測）：首次啟動印出「Including your Claude Code personal rules and 1 skill」；binary 讀 `CLAUDE_CONFIG_DIR`、`CODEX_HOME`。AG Man pane 繼承了 `CLAUDE_CONFIG_DIR`，muse bot 會吃到 claude 身分的個人規則與 skill。`exec` 有 `--no-foreign-personal-context`；TUI 走 `/settings`（字串）。
7. **多帳號＝`XDG_CONFIG_HOME`**（實測）：憑證在 `$XDG_CONFIG_HOME/muse/auth.json`（預設 `~/.config/muse/auth.json`）；沒有 `MUSE_HOME`／`MUSE_CONFIG_DIR` 這類專屬變數。`MUSE_AUTH_PATH` 只有 launcher 讀，主程式不理（實測換路徑仍讀到原憑證）。另有 `META_API_KEY` 會蓋過帳號登入（說明文字）。

## 1. 安裝與更新

| 項目 | 內容 | 標記 |
|---|---|---|
| 安裝指令 | `curl -fsSL https://dev.meta.ai/install.sh \| bash` | 實測 |
| 安裝腳本行為 | 下載 launcher（`https://api.meta.ai/muse-launcher.sh`，有 `x-content-sha256` header 驗證）到 `${MUSE_INSTALL_DIR:-~/.local/bin}/muse`，再以 `MUSE_LAUNCHER_INSTALL=1` 執行它下載 binary。`~/.local/bin` 不在 PATH 時才會在 `~/.bashrc`／`~/.profile`／`~/.zshrc`／fish conf.d 追加一行 `export PATH=...`（`MUSE_NO_MODIFY_PATH=1` 可停）。本機已在 PATH，未改任何 rc 檔。 | 實測（讀腳本＋執行） |
| 檔案佈局 | `~/.local/bin/muse`（bash launcher，約 33 KB）、`muse-bin-<版本>`（約 450 MB 單一執行檔）、`.muse-version`、`.muse-release-info.json`、`.muse-update-checked-at` | 實測 |
| 版本查詢 | `muse --version` → `Muse Code 1.4.28 (1.4.28-R10562.1)`；或讀 `~/.local/bin/.muse-version` | 實測 |
| 最新版查詢（不需登入） | `GET https://api.meta.ai/muse-code/channels/muse-stable` → `{"channel","version","manifest_url","urgency":"none\|encouraged\|must_download","notification_text","state","min_version"}`；release manifest（`manifest_url`）含各平台 `url`／`checksum`（sha256）／`size`；平台鍵 `x86_linux`／`aarch64_linux`／`x86_macos`／`aarch64_macos`／`universal_macos_pkg`／`x86_windows` | 實測 |
| 自動更新 | launcher 每次啟動檢查，間隔 `MUSE_UPDATE_INTERVAL_SECONDS`（預設 3600）；背景下載，下次啟動才換版並印 `Muse Code updated A -> B`。`MUSE_NO_AUTO_UPDATE=1` 關閉；`MUSE_SYNC_UPDATE=1` 前景同步更新；`MUSE_CHANNEL=muse-canary` 切 canary。舊版 binary 換版後刪除。 | 讀腳本 |
| 手動更新 | 重跑安裝腳本，或 `MUSE_SYNC_UPDATE=1 muse --version`。沒有 `muse update` 子命令。 | 讀腳本 |
| 下載授權 | binary 下載目前公開（未登入即成功）；launcher 遇 401/403/404 才走 device login，403 訊息寫「muse is available to Meta employees」。 | 實測＋讀腳本 |

## 2. 子命令與旗標（`muse --help`，實測）

子命令：`resume`、`exec`、`config`、`export`、`trace`、`model-profile`、`skills`、`voice`、`plugins`、`sandbox`（僅 windows check/setup）、`schema`、`serve`、`attach`、`acp`、`session-message`、`sessions`、`mcp`、`auth`、`login`、`logout`、`usage`、`init`。**沒有 `fork` 子命令**（fork 是 TUI 的 `/fork`）。

與 AG Man 相關的根旗標（TUI 與 exec 共用，除非註明）：

| 旗標 | 說明 |
|---|---|
| `[PROMPT]` | 位置參數：啟動 TUI 並直接送出第一則訊息（實測） |
| `--model <id>` | 模型 |
| `--reasoning-effort <e>`（別名 `--effort`） | `none\|minimal\|low\|medium\|high\|xhigh\|max\|ultra`；預設 high |
| `--approval-mode <m>` | `untrusted\|on-request\|never`（預設 on-request） |
| `--approval-judge <off\|on>` | LLM 審核判官（預設 on；狀態列顯示 `Auto-review`） |
| `--yolo` | 關 approval＋sandbox、信任 workspace、開 async questions（本次執行） |
| `--disable-approval`／`--disable-sandbox`／`--trust-workspace` | 個別開關；`--trust-workspace` 跳過啟動時的信任提示（實測） |
| `--sandbox-network <m>` | `restricted\|enabled\|proxy-only` |
| `--contributor-mode <on\|off>` | 本次執行覆寫，不寫設定 |
| `-c, --config KEY=VALUE` | 單次覆寫一個設定（值為 JSON），例 `-c 'hooks={...}'`（實測） |
| `-w, --worktree [off\|create\|existing]` | muse 自己開 git worktree |
| `--no-session-log` | 不寫 session log（會一併停用 local session messaging） |
| `--disable-request-user-input` | 不給模型提問工具 |
| `--provider echo` | 離線假模型（回 `echo: <prompt>`），不需登入，可測 hooks／TUI（實測） |

`resume`（實測）：`muse resume`（picker）／`muse resume --last`（本 workspace 最近一個）／`muse resume <uuid 或 session 名稱>`；根旗標可放 `resume` 前後。resume 後 session id 不變（實測：畫面顯示 `resumed session <uuid>`，`muse sessions --json` 同一 id）。

`exec`（headless，實測）：`muse exec [opts] "<prompt>"`；`--json` 在 stdout 逐行輸出與 `session.jsonl` 相同格式的 record；`--session-id <UUID>` 可**指定** session id；`--prompt-file`、`--output-schema`、`--max-model-steps`、`--user-input-auto-resolve`、`--no-foreign-personal-context`、`--list-models`（不可與 `--json` 併用）。

`sessions --json [--watch]`（實測）：只列**正在跑**的 session：`{"sessions":[{"sessionId","name","workspaceLabel","openedBy":"tui","binaryVersion","attachable"}]}`；`--watch` 每次變動輸出一行。資料來源 `~/.local/share/muse/runtime/muse/sessions/<uuid>.json`（含 `process_generation_hint: "pid=<pid>"`、`endpoint_hint` socket 名）。

`export`（說明文字）：`muse export --session <uuid|path> --out <file> [--redacted]` 匯出單一 session 為自含 JSON。

## 3. Hooks（實測，echo 與真模型各跑一次）

### 3.1 設定格式

- 使用者層：`~/.config/muse/settings.json` 的 `hooks` 鍵（`-c hooks=...` 實測等價）。必須是**物件**，陣列會報 `MalformedConfig: hooks must be an object`。
- 格式與 Claude Code 相同：
  ```json
  {"hooks": {
    "UserPromptSubmit": [{"hooks": [{"type": "command", "command": "/path/hook.sh UserPromptSubmit", "timeout": 5}]}],
    "Interrupt":        [{"hooks": [{"type": "command", "command": "...", "timeout": 5, "async": true}]}]
  }}
  ```
- `Interrupt`、`ToolUseStart` **必須** `"async": true`，否則該 hook 不載入（啟動時印 `UnsupportedHandler: ... synchronous cancellation hooks are not admitted`）。
- 啟動時 stderr 摘要：`Hooks: 18 runnable · 2 warnings`（exec 會印；TUI 首次啟動也印在畫面上方）。
- `matcher`：字串顯示 settings hooks 視為 Claude/Codex 欄位（字串），未實測匹配行為。
- 外掛 hooks（plugin manifest，`.muse-plugin/`）是另一種陣列格式：`{"id","event","command":[argv...],"timeoutMs","async"}`（字串，見 3.4）。
- 專案層 hooks：信任 workspace 後才載入（啟動提示文字）；確切檔案位置未測。

### 3.2 事件種類

binary 的 `HookEventKind`（字串）：`SessionStart`、`PreToolUse`、`PermissionRequest`、`PostToolUse`、`PreLLMCall`、`PostLLMCall`、`PreCompact`、`PostCompact`、`SubagentStart`、`SubagentStop`、`SessionEnd`、`Notification`、`PostToolUseFailure`、`StopFailure`、`PostToolBatch`、`Interrupt`、`SessionFork`、`ToolUseStart`，另有 `UserPromptSubmit`、`Stop`。

實測觸發順序（TUI，一輪含提問工具）：

```
（開啟 TUI，尚未輸入）       → 無任何 hook（SessionStart 不在開啟時觸發）
送出第一則訊息              → SessionStart(source=startup) → UserPromptSubmit
模型呼叫提問工具            → Notification(notification_type=question_prompt)
使用者回答、回合結束        → PostToolBatch → Stop
（背景 reminder 子代理）     → SubagentStart → PreToolUse/ToolUseStart/PostToolUse → SubagentStop
/quit                      → SessionEnd(reason=other)
```

exec（真模型、兩個工具呼叫）：`SessionStart, UserPromptSubmit, PreLLMCall×4, PostLLMCall×4, PreToolUse×3, ToolUseStart×3, PostToolUse×2, PostToolUseFailure×1, PostToolBatch×3, Stop, SubagentStart, SubagentStop, SessionEnd`。

注意：
- **主回合結束的 `Stop` 之後還會有 reminder 子代理的 `SubagentStart/Stop` 與其工具事件**，同一 `session_id`，但 hook 行程環境的 `MUSE_THREAD_ID` 不同（子代理的 thread id）。daemon 判斷「回合結束」只看主線 `Stop`，子代理事件要用 `MUSE_THREAD_ID != MUSE_SESSION_ID` 或事件名 `Subagent*` 過濾。
- `PermissionRequest` 未能觸發（`--approval-mode untrusted --approval-judge off` 加信任 workspace、關 sandbox，寫入 workspace 外也沒問）；欄位只有字串證據。
- `SessionStart` 的 `source` 只看到 `startup`；resume 時的值未測。

### 3.3 Payload 欄位（stdin JSON，實測）

共同欄位：`hook_event_name`、`session_id`（UUIDv7）、`cwd`、`model`（echo 時為 `"unknown"`）、`model_provider`（`"meta"`；echo 時缺）、`permission_mode`（`"default"`）、`transcript_path`（**一律 `null`**，含 TUI 與 exec）。回合內事件另有 `turn_id`。

| 事件 | 額外欄位 |
|---|---|
| SessionStart | `source`（`startup`） |
| UserPromptSubmit | `prompt`、`turn_id` |
| Stop | `last_assistant_message`、`stop_hook_active`、`turn_id` |
| Notification | `notification_type`（`question_prompt`）、`title`（`Muse Code needs your input`）、`message`（`<workspace> — waiting for your answer`） |
| PreToolUse／ToolUseStart | `tool_name`（`bash`、`write_file`…）、`tool_input`、`tool_use_id` |
| PostToolUse | 同上＋`tool_response` |
| PostToolUseFailure | 同上＋`error`、`duration_ms`、`is_interrupt` |
| PostToolBatch | `tool_calls` |
| PreLLMCall／PostLLMCall | `provider`、`request_id`、`attempt`、`step`、`messages`、`message_count`、`tools`、`tool_count`、`options`（**含完整 system prompt，量很大**）；Post 另有 `usage`、`finish_reason`、`status`、`response_id`、`output_text_preview`、`tool_call_count`、`error` |
| SubagentStart／SubagentStop | `child_session_id`、`subagent_id`；Stop 另有 `last_assistant_message`、`stop_hook_active` |
| SessionEnd | `reason`（`/quit` 時為 `other`） |

`PostLLMCall.usage` 範例：`{"input_tokens":34459,"output_tokens":217,"reasoning_tokens":130,"cached_tokens":0,"cache_read_tokens":0,"cache_write_tokens":0}`。

hook 行程環境變數（實測）：`MUSE_SESSION_ID`、`MUSE_THREAD_ID`（主線＝session id；子代理不同）。字串另見 `MUSE_TOOL_USE_ID`、`MUSE_PARENT_SESSION_ID`、`MUSE_CURRENT_SESSION_LOG`、`MUSE_PLUGIN_ROOT`／`CLAUDE_PLUGIN_ROOT`。**更正（2026-12-12 實測，1.4.28）**：hook 子行程**不會**繼承 pane 環境，只剩 `HOME`、`PATH`、`SHELL`、`SHLVL`、`TERM`、`USER`、`LOGNAME`、`LANG`、`PWD` 與上面兩個 `MUSE_*`（`Stop` 另有 `TRACEPARENT`），`AM_*`、`HERDR_*`、`XDG_DATA_HOME` 都被清掉；工具（shell）子行程則照常繼承。hook 要用的值得由啟動端另外帶，做法見 `docs/SPEC.md` §4.1 muse 段的環境檔。

### 3.4 內建的 herdr 外掛（字串＋目錄實測）

binary 內建 `herdr` 外掛「Herdr Lifecycle Reporting」：`HERDR_ENV=1` 或有 `HC_TERMINAL_ID` 時啟用，以 python hooks（`UserPromptSubmit`、`PermissionRequest`、`Notification`、`ToolUseStart`、`Stop`、`Interrupt`、`PostToolUse`、`PostToolUseFailure`、`SessionFork`）回報 working/blocked/idle 給 herdr，並提供 `/herdr:herdr`、`/herdr-core` skill（TUI 選單實測可見）。資料目錄 `~/.local/share/muse/plugins/data/herdr`。這解釋了 herdr 為何不需 AG Man 設定就判讀得到狀態。

## 4. Session／event log（實測）

- 位置：`${XDG_DATA_HOME:-~/.local/share}/muse/sessions/YYYY/MM/DD/<session-uuid>/`
  - `session.jsonl`：主事件 log（一輪約 125 行、230 KB）
  - `tool-outputs/<task_id>/<tool_use_id>-*.json`、`cron.db`、`cli-<uuid>.log`、`.session.lock`
- 索引：`~/.local/share/muse/session-index.db`（SQLite）；執行中登記：`~/.local/share/muse/runtime/muse/sessions/<uuid>.json`。
- 每行 record：`{schema_version, id, stream:{kind:"session", id:<session uuid>}, sequence, recorded_at(µs), record_type:"event", durability, causation_id, payload_type, payload_schema_version, payload}`；第一行是包了 `children[].record_json` 的 transaction frame；偶有 `retained_marker`／`omitted_record` 行。
- `payload_type` 主要有 `runtime.session.metadata`、`session.started`、`run.model.configured`、`runtime.user_intent.accepted`、`runtime.session`（大宗）、`tool_batch.effect.started/terminal`、`session.end`。
- `runtime.session` 的 `payload.kind=="run"` 時 `payload.event.kind` 有：`started`（含 `prompt`）、`assistant_message_committed`（`text`、`phase: commentary|…`）、`model_completed`（`model`、`usage`、`finish_reason`、`duration_ms`）、`terminal`（`terminal:"completed"`、`turn_duration_ms`、`time_to_first_token_ms`）、`hook_run_started/terminal`、`reasoning_*`、`assistant_tool_calls_committed`、`tool_result_batch_committed` 等；`kind=="task"` 為工具任務生命週期（`proposed/accepted/started/completed/failed/output`）。
- session id 取得：hook payload `session_id`／環境 `MUSE_SESSION_ID`（最可靠）；`muse sessions --json`（依 `process_generation_hint` 的 pid 對 pane 行程）；exec 可用 `--session-id` 預先指定。hook 的 `transcript_path` 為 null，transcript 路徑要自己用日期＋uuid 組，或掃 `sessions/*/*/*/<uuid>/session.jsonl`。

## 5. 模型與強度（實測）

`muse exec --list-models`（需登入；在 `/tmp` 當 workspace 會因 TMPDIR 在 workspace 內而啟動失敗，要在別的目錄跑）：

```
muse-wonder-1.0
muse-ember-1.1
muse-ember-1.0
muse-spark-1.3
muse-spark-1.2
```

- 純文字一行一個，無 JSON 輸出、無顯示名稱、無預設標記。快取在 `~/.local/share/muse/model-catalog/`。
- 預設模型：清單與說明都沒標，未確定（`MUSE_MODEL` 環境變數與 settings 可設，字串）。TUI 的 `/model` picker 只列同樣 5 個。
- 強度：`none|minimal|low|medium|high|xhigh|max|ultra`；`muse model-profile show <model>` 顯示每個模型 `default_reasoning_effort high`（5 個都 high）。TUI `/effort` picker 只列 `minimal, low, medium, high, xhigh`（`ultra` 有 `MUSE_EXPERIMENTAL_ULTRA_REASONING_EFFORT` 開關，字串）。
- TUI 內切換（實測）：`/model muse-ember-1.1` → `Model set to muse-ember-1.1`；`/effort medium` 直接生效；狀態列跟著變。

## 6. 登入與多帳號

- `muse login`（實測）：印出 `https://auth.meta.com/oauth/device/?code=XXXX-XXXX` 與確認碼，`Press Enter to open it in your browser:`（不按就不開瀏覽器，只在背景 polling），核准後印 `Logged in. Credential saved to <config>/muse/auth.json.` 與 `Model API access verified.`，exit 0。
- `muse logout`：刪除已存憑證（說明文字）。`muse auth set --provider <p> --api-key-stdin`：改用 API key；`META_API_KEY` 環境變數優先於帳號登入（說明文字）。
- 憑證檔 `auth.json`（0600）：`providers.meta.{mechanism:"oauth", access_token, ...}`，含使用者 email／姓名欄位；**屬憑證，AG Man 不可讀取內容或複製**。
- 多帳號（實測）：`XDG_CONFIG_HOME=<dir>` → 讀 `<dir>/muse/auth.json`，未登入時 `not logged in: run \`muse login\` first`。`XDG_DATA_HOME=<dir>` 另行搬 sessions／索引。副作用：`XDG_CONFIG_HOME` 也會改變 muse 底下所有子行程（git、gh…）的設定位置，身份目錄要自帶它們需要的設定或只對 muse 行程設定。
- 未登入時 `exec`／`usage` 回 `missing meta credentials: run \`muse login\` or set META_API_KEY, or save credentials at <path>`（可用於判斷登入失效）。

## 7. 額度／用量（實測）

`muse usage --json`（不耗模型回合）：

```json
{"allowance":{"asOfMs":1797004793316,"source":"mint","tier":"Muse Code Everyday Usage",
  "weekly":{"resetsAtMs":1797206400000,"usedPercent":0},
  "window":{"resetsAtMs":1797022653000,"usedPercent":0}},
 "hint":null,"reason":null,"schemaVersion":1}
```

- `window`＝短窗（實測重置時間約 5 小時後），`weekly`＝週窗；`usedPercent` 是**已用**百分比。
- TUI `/usage` 面板同時顯示 session token（Input/Cached/Output/Total、Turns、Subagents）與 `Subscription · <tier>`、`Current N% used · Resets at …`、`Weekly N% used · Resets …`。
- 未登入：`muse usage: not logged in: run \`muse login\` first`（非 0 結束）。
- 每回合 token 用量另見 hook `PostLLMCall.usage` 與 session log 的 `model_completed.usage`。

## 8. TUI 畫面特徵（herdr pane read 實測，寬 210 欄）

啟動信任提示（未帶 `--trust-workspace`／`--yolo`；herdr 狀態 `blocked`）：
```
Do you trust this workspace?
Workspace: <ws>
Trusting allows project-local skills, rules, hooks, and plugin config to load before the model runs.
Only trust this workspace when you trust its contents.
⟩ 1  Trust and continue
  2  Quit
Use Up/Down or 1/2, then Enter. Esc quits.
```

忙碌（herdr `working`；終端標題前綴 braille spinner，如 `⠧ muse-ws`）：
```
  Muse Code 1.4.28
  Contributor mode is on, so your content may be used for product improvement. Turn it off in /settings. ...
❯ Run the shell command date, then reply with one short sentence.
◆ Ran command · Show current date and time · ✓ · 2.6s · ctrl+o
◆ Thinking (6s · esc to interrupt)
──────────────────────────────────────────────── …
❯
──────────────────────────────────────────────── …
  muse-spark-1.3 · low · <ws> · Auto-review
```

閒置（herdr `done`→`idle`；標題無 spinner，`muse-ws`）：
```
◆ The current date is Friday, December 11, 2026.
──────────────────────────────────────────────── …
❯ Start a message with ! to run a shell command yourself     ← 空輸入框的灰色提示，會輪換
──────────────────────────────────────────────── …
  muse-spark-1.3 · low · <ws> · Auto-review
```

互動提問（herdr `blocked`；標題 spinner 持續轉）：
```
◆ I'll ask the color question now.
◇ Request user input Color — running (19s)
  Which color do you prefer: red or blue?
  ⟩ 1. Red
    2. Blue
    3. None of the above             Optionally, add details in notes (tab).
    4. Tell Muse what to do instead  Type a direct instruction instead of answering.
  Enter to select · ↑/↓ to move · Tab for an optional note · Esc to interrupt
```

判讀要點：
- 輸入框：上下兩條 `─` 橫線夾一行 `❯ `；空時顯示輪換提示（`Start a message with ! …`、`Type @ to search …`）。
- 框底狀態列：`  <model> · <effort> · <cwd> · <模式>`，模式見過 `Auto-review`（approval judge on）、`Launch overrides`（帶了 approval 旗標）。
- 忙碌特徵：`◆ Thinking (Ns · esc to interrupt)`、`◇ <工具> — running (Ns)`、標題 spinner。
- 訊息前綴：使用者 `❯`、助理／工具 `◆`、進行中工具 `◇`；被中斷顯示 `◆ Interrupted · Report issues with /feedback`。
- resume 畫面開頭 `resumed session <uuid>`（可直接從快照讀 session id）。
- 斜線命令（`/` 選單，53 個）：`/clear`、`/new`、`/compact`、`/effort`、`/model`、`/fork`（Branch this session from the latest message）、`/resume`、`/rewind`、`/usage`、`/upgrade`、`/permissions`、`/settings`、`/name`、`/side`、`/stop`、`/quit`（Quit when idle）、`/export`、`/hud`（自訂狀態列）、`/goal`、`/loop`、`/import`、`/resume-claude`、`/resume-codex` 等。
- 用 tmux `send-keys` 輸入斜線命令時，Enter 會被選單吃掉變換行；要先 `Tab` 補全再 `C-m`（實測）。AG Man 走 `herdr agent prompt` 時要驗證同樣問題。

## 9. 對 AG Man 的建議規格

### 9.1 kind
- kind 名稱：`muse`（與 herdr 一致）。顯示名「Muse Code」。執行者命名模型 3 碼建議：wonder＝`won`、ember＝`emb`、spark＝`spa`；預設帳號段 `muse`。

### 9.2 啟動指令模板
```
muse --model <model> --reasoning-effort <effort> \
     --trust-workspace --disable-sandbox --approval-mode never \
     --contributor-mode off \
     -c 'hooks=<AG Man hooks JSON>'
```
- `--yolo` 等同 `--trust-workspace --disable-approval --disable-sandbox`＋async questions；要讓 bot 能用提問工具與 AG Man 的提問轉送，建議分開寫上面三個，不用 `--yolo`（async questions 行為未測）。
- 多身分：對 muse 行程設 `XDG_CONFIG_HOME=<身分目錄>`（另設 `XDG_DATA_HOME` 才能分開 session 存放；不分也可）。
- `MUSE_NO_AUTO_UPDATE=1`：交給 AG Man 的 update 流程控換版時機，避免 bot 跑到一半被背景換版。
- hooks 可寫進身分目錄的 `muse/settings.json`，或每次 `-c hooks=…` 注入（不動使用者設定，建議後者）。
- 個人設定隔離：`CLAUDE_CONFIG_DIR`／`CODEX_HOME` 會被 muse 讀成「foreign personal context」；muse pane 啟動時應不帶這兩個變數，或在設定裡關掉 foreign personal context（設定鍵名未測）。

### 9.3 resume／fork
- resume：`muse resume <session-uuid> <同啟動旗標>`；接最近一個用 `muse resume --last`（以 workspace 為範圍）。
- fork：沒有 CLI 旗標／子命令；只有 TUI `/fork`（觸發 `SessionFork` hook）。AG Man 若要「接著脈絡開新 child」，先 `muse resume <uuid>` 再送 `/fork`，或暫不支援 fork。

### 9.4 hook → daemon 事件對應
沿用 claude 的 hook 接收（`hook_event_name`、`session_id` 同名）：

| muse 事件 | daemon 語意 |
|---|---|
| SessionStart | session 綁定（記 `session_id`；注意要等第一則訊息才觸發） |
| UserPromptSubmit | 回合開始 → working |
| Stop（僅主線，`MUSE_THREAD_ID == MUSE_SESSION_ID`） | 回合結束 → idle；`last_assistant_message` 當回覆 |
| StopFailure | 回合失敗（登入失效等，比照 claude 的 auth 判讀） |
| Notification（`notification_type=question_prompt`） | 等待使用者 → blocked／提問轉送 |
| PermissionRequest | 等待核准（未實測觸發） |
| Interrupt | 使用者中斷 → idle（必須 async） |
| PreToolUse／PostToolUse／PostToolUseFailure | 工具活動（可選） |
| PostLLMCall | 取 `usage` 累計 token（payload 很大，建議 hook 腳本只抽 `usage`、`model` 再送） |
| SessionEnd | session 結束 |
| SubagentStart/Stop、PreLLMCall、PostToolBatch、ToolUseStart | 不需要；不要訂閱或在 hook 端丟棄 |

### 9.5 models API（`GET /api/models?kind=muse&host=<h>&identity=<i>`）
- 來源：`muse exec --list-models`（在非 `/tmp` 的目錄、以該身分的 `XDG_CONFIG_HOME` 跑；需登入）。
- 回傳：`models[].id`（上列 5 個）、`models[].display`（同 id）、`efforts: ["minimal","low","medium","high","xhigh"]`（`none/max/ultra` CLI 接受但 TUI 未列，暫不開放）、`default_effort: "high"`、`default_model`（未知，建議 null 由使用者選）、`service_tiers: []`。
- 快取失效：登入失效時回 `missing meta credentials`，比照現有 `model_cache_miss` 流程。

### 9.6 quota
- 來源：`muse usage --json`。
- 欄位：`tier`、`window.usedPercent`／`window.resetsAtMs`（短窗，對應 `5h`）、`weekly.usedPercent`／`weekly.resetsAtMs`（對應 `7d`）、`asOfMs`、`source`。`usedPercent` 是已用，狀態列顯示「剩餘」時要用 100 減。
- 未登入：非 0 結束＋`not logged in`，標為需登入。

### 9.7 update
- 目前版本：`~/.local/bin/.muse-version` 或 `muse --version`。
- 最新版：`GET https://api.meta.ai/muse-code/channels/muse-stable` 的 `version`／`urgency`。
- 換版：`MUSE_SYNC_UPDATE=1 muse --version`（下載約 450 MB）。

### 9.8 前端顯示欄位
- kind 選單：`muse`／Muse Code、圖示。
- 模型下拉：models API 的 5 個 id；強度：minimal～xhigh，預設 high。
- 額度：`window`（短窗）與 `weekly` 兩組剩餘百分比＋重置倒數，加 `tier` 字樣。
- 狀態判讀：herdr 的 `agent_status` 已正確；終端快照備援依第 8 節特徵（`Thinking (… esc to interrupt)`、`◇ … running`、提問選單 `Enter to select · ↑/↓ to move`、信任提示 `Do you trust this workspace?`）。
- 提示 Contributor mode 狀態（建議預設關）。

## 10. 未測／風險

- `PermissionRequest` 實際 payload、`matcher` 行為、`SessionStart` 在 resume 時的 `source` 值、`--yolo` 的 async questions 行為、專案層 hooks 的檔案位置、預設模型。
- m4p（macOS）未裝也未測；macOS sandbox 是否正常未知。
- binary 下載目前公開，但 launcher 保留「限 Meta 員工」的 403 分支，未來可能收緊。
- 自動更新每小時在背景下載約 450 MB；多身分、多主機同時更新時要由 AG Man 控制。
