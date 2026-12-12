# Go 即時事件對照（Rust → Go，WebSocket）

- 基準：`origin/go/stage1` @ `3f90f72c9`（2026-12-12 (+8)）
- 性質：只讀文件，不改程式、不跑 Go 測試、不建 Rust。
- 重跑：把下方附錄 B 的腳本存成 `go_live_events.py`，執行 `python3 go_live_events.py <repo根目錄> [輸出檔]`。附錄 A 是它產生的逐種類對照（機器產生，以重跑為準）。

## 結論

**缺口：沒有 Go 沒發、前端在等的事件種類；也沒有 Rust 發出而 Go 完全沒有的種類。** 以下逐點說明。

1. **名稱層級**：前端 `web/src/store/store.ts` 中 `case '<種類>'` 的 49 個種類，以及 Rust 原始碼出現過的所有事件名，Go 非測試、非影子、非 eventbus 定義處都有使用點（grep 查核，附錄 A 的 §6 逐列可對照）。
2. **控制框**：`ping`、`resync` 由 Go `eventbus.PingFrame()`、`ResyncFrame()` 送出，格式與 Rust（`daemon/src/api.rs:7703`、`api.rs:7714`）相同。
3. **Go 獨有、但不是 WebSocket 事件，不算缺**：
   - `bot_read_seen`：Go `cmd/agents-managerd-go/wire_ws.go:84` 攔下改走 web push，不進 WS 匯流排；Rust `daemon/src/internal_emit.rs:62` 同樣分流到 `read_seen`。
   - `local_fallback`：不是事件種類，是 remote cargo 事件的 `outcome` 值（Go `godaemon/internal/cmd/remotecargo/flow.go:193`；Rust `daemon/src/remote_cargo.rs:3374` 同字串）。
4. **欄位差異**：抽取器列出的差異，逐一回查原始碼後，多數是抽取器看不到結構體或 helper 組的 payload，實際一致（見下表）。

| 種類 | 抽取器的說法 | 回查結果 |
|---|---|---|
| `agy_kickstart` | Rust 獨有 error、host、identity、mode、next_reset、quota_key | Go 的 map 鍵完全相同（`godaemon/internal/runners/quota/agykickstart_run.go`）；前端 `agyKickstartNotice` 讀的也都有 |
| `daemon_status` | 前端讀 default_connected、herdr_connected、hosts，Go 無 | Go `godaemon/internal/hostwire/events.go` 的 `DaemonStatus()` 回傳這三個鍵 |
| `host_changed` | 前端讀一長串欄位，Go 只有 name、connected、error | 前端以 `name` 為主；沒有 name 才以 `host` 觸發 `refreshState`。Go 送的 name 有在 payload 內 |
| `quota_updated` | 前端讀 `kinds`，Go、Rust 送 kind、host、quota | 兩邊都送 kind、host、quota；前端 `kinds` 分支目前沒有發送端走到，無功能缺口 |
| `draft_updated` | 前端讀 client_id、key、rev、text，Go 無 | Go `godaemon/internal/api/drafts/handler.go` 的 `updated` 結構有這四個 json 欄位 |
| `herdr_recovery_done` | 前端讀 limited、skipped，Go 無 | Go `godaemon/internal/herdrrecovery/recovery.go:101-102` 的 `Report.JSON()` 有這兩個鍵 |
| `bots_restart_progress` | Rust 獨有 error、index、total 等 | Go `godaemon/internal/runners/reconcile/bulk.go:568-622` 送 status、error、reason；前端 `web/src/store/restartBatch.ts` 讀的 status、error 都有 |
| `update_restart_changed` | Rust 獨有 bot_ids | Go `godaemon/internal/api/cclass/update_restart.go` 的 snap 有 `bot_ids` json tag |
| `supervisor_changed` | Rust 獨有 judge_stuck_screen | Go `godaemon/internal/lifecycle/judge/stuck.go` 也送這個鍵 |
| `identity_prefs_changed`、`kind_prefs_changed`、`agy_kickstart_prefs_changed` | 抽取器報 Go 沒送 | Go `godaemon/internal/api/prefs/handlers.go` 以 `event:` 欄位送出（153、183 行） |
| `deploy_wait` | 抽取器報 Go 沒送 | Go `godaemon/internal/deploywait/state.go` 的 `eventKind` 常數送出；欄位 wait、first 與 Rust 相同 |
| `pending_question_hint` | 抽取器報 Go 沒送 | Go `godaemon/internal/lifecycle/judge/ask_option_flow.go:285` 以 `AskEvent` 常數送出 |
| `turn_progress` | 前端讀 est_cost_microusd，Go 無 | Go poller 不送；Rust poller 也不送，只有 API bot 的 adapter 送（Go `godaemon/internal/apibot/runner/adapter.go:214`、Rust `daemon/src/api_bot/adapter.rs:177`）。前端缺欄位時回 null，不是 Go 退步 |
| `cli_update_progress` | Rust 獨有 from、to；Go 獨有 phase | **未核對完**。Rust `progress()` 也帶 phase；前端 `web/src/store/cliUpdate.ts` 的 `cliUpdateProgressMany` 讀的鍵未逐一查完 |

## 未核對與限制

- 抽取器的動態發出處：Rust 11 處、Go 802 處（附錄 A 的 §7）。Go 的多數是把 kind 當參數轉交的包裝函式與結構體 payload。名稱層級的結論不靠這份清單，靠的是 grep 查核。
- 名稱查核只證明「有使用點」，不是「執行期一定會送出」。條件式發送（例如 `bot_read` 只在特定分支送，`handlers.go:133`）沒有逐一以執行驗證。
- 欄位比對只看呼叫參數內的字面鍵；結構體與 helper 組的 payload 看不到。上表是人工回查的結果，不是腳本保證的。
- 沒做：執行期比對、影子模式 0 次外部呼叫的驗證（本文件沒有改程式，所以不需要）、Rust 建置（不需要，也未進行）。
- 除 `cli_update_progress` 外，沒有發現需要修的 Go 缺口，因此沒有新增程式或測試。

## 附錄 A：機器產生的對照


> 注意：附錄 A 是腳本原始輸出，§1 的 5 種（`agy_kickstart_prefs_changed`、`deploy_wait`、`identity_prefs_changed`、`kind_prefs_changed`、`pending_question_hint`）與 §4 的欄位差異，已依上文「結論」逐一回查，Go 實際都有發送點；以上文結論為準。
- Rust 送出的事件種類：47（無法解析的發出處 11）
- Go 送出的事件種類：44（無法解析的發出處 802）
- 前端 handleFrame 處理的種類：44；另有以 frame.type 比對的：2
### 1. Rust 有、Go 沒有送出的種類
- `agy_kickstart_prefs_changed`（Rust 3 處，例：daemon/src/identity_prefs.rs:183）
- `deploy_wait`（Rust 9 處，例：daemon/src/deploy_wait.rs:330）
- `identity_prefs_changed`（Rust 3 處，例：daemon/src/identity_prefs.rs:110）
- `kind_prefs_changed`（Rust 3 處，例：daemon/src/identity_prefs.rs:255）
- `pending_question_hint`（Rust 3 處，例：crates/am-lifecycle/src/judge/ask_option.rs:441）
### 2. Go 有、Rust 沒有的種類
- `bot_read_seen`（Go 20 處，例：godaemon/internal/api/readmarks/handlers.go:131）
- `local_fallback`（Go 1 處，例：godaemon/internal/cmd/remotecargo/flow.go:193）
### 3. 前端在處理、但 Go 沒送出的種類
- `agy_kickstart_prefs_changed`（Rust 有；前端：web/src/store/store.ts）
- `deploy_wait`（Rust 有；前端：web/src/store/store.ts）
- `identity_prefs_changed`（Rust 有；前端：web/src/store/store.ts）
- `kind_prefs_changed`（Rust 有；前端：web/src/store/store.ts）
### 4. 兩邊都有、欄位不同的種類
- `agy_kickstart`：只有 Rust 的欄位 ['error', 'host', 'identity', 'mode', 'next_reset', 'quota_key']；只有 Go 的欄位 []
- `bot_status`：只有 Rust 的欄位 ['bot_id', 'connected', 'herdr_session', 'host', 'limit_hit', 'run']；只有 Go 的欄位 []
- `bots_restart_progress`：只有 Rust 的欄位 ['batch_id', 'bot_id', 'error', 'index', 'name', 'status', 'total']；只有 Go 的欄位 []
- `cli_update_progress`：只有 Rust 的欄位 ['from', 'to']；只有 Go 的欄位 ['phase']
- `daemon_status`：只有 Rust 的欄位 ['default_connected', 'herdr_connected', 'hosts']；只有 Go 的欄位 []
- `herdr_integration_auto_install`：只有 Rust 的欄位 ['error', 'host', 'name', 'ok', 'state']；只有 Go 的欄位 []
- `supervisor_changed`：只有 Rust 的欄位 ['judge_stuck_screen']；只有 Go 的欄位 []
- `update_restart_changed`：只有 Rust 的欄位 ['bot_ids']；只有 Go 的欄位 []
### 5. 前端讀的欄位，Go 沒給
- `daemon_status`：前端讀 ['default_connected', 'herdr_connected', 'hosts']；Go 送出的欄位 []
- `draft_updated`：前端讀 ['client_id', 'key', 'rev', 'text']；Go 送出的欄位 []
- `herdr_recovery_done`：前端讀 ['children_lost', 'failed', 'limited', 'recovery_id', 'resumed', 'skipped']；Go 送出的欄位 []
- `host_changed`：前端讀 ['baseline', 'claude_login_expires_at', 'deleted', 'herdr', 'host', 'identities', 'tools']；Go 送出的欄位 ['connected', 'error', 'name']
- `quota_updated`：前端讀 ['kinds']；Go 送出的欄位 ['host', 'kind', 'quota']
- `turn_progress`：前端讀 ['activity', 'alert', 'est_cost_microusd', 'revision', 'text', 'turn_id']；Go 送出的欄位 []
### 6. 逐種類明細
| 種類 | Rust 發出處 | Rust 欄位 | Go 發出處 | Go 欄位 | 前端讀的欄位 |
|---|---|---|---|---|---|
| `agy_kickstart` | daemon/src/runners/agy_kickstart.rs:462<br>daemon/src/runners/agy_kickstart.rs:474<br>daemon/src/runners/agy_kickstart.rs:462<br>daemon/src/runners/agy_kickstart.rs:474 …共6 | error, host, identity, mode, next_reset, quota_key | godaemon/internal/runners/runwire/notify.go:27<br>godaemon/internal/runners/runwire/notify.go:27<br>godaemon/internal/runners/runwire/notify.go:27<br>godaemon/internal/runners/runwire/notify.go:27 …共19 | — | 有處理 |
| `agy_kickstart_prefs_changed` | daemon/src/identity_prefs.rs:183<br>daemon/src/identity_prefs.rs:183<br>daemon/src/identity_prefs.rs:183 | enabled, host, identity | — | — | enabled, host, identity |
| `base_snapshot_progress` | daemon/src/schedules/base.rs:210<br>daemon/src/schedules/base.rs:210<br>daemon/src/schedules/base.rs:210 | bot_id, message, state | godaemon/internal/schedules/base_service.go:219<br>godaemon/internal/schedules/base_service.go:219<br>godaemon/internal/schedules/base_service.go:219<br>godaemon/internal/schedules/base_service.go:219 …共28 | bot_id, message, state | bot_id, message, state |
| `bot_changed` | daemon/src/api.rs:2818<br>daemon/src/api.rs:3359<br>daemon/src/api.rs:3605<br>daemon/src/api.rs:3670 …共117 | asleep, bot_id | godaemon/cmd/agents-managerd-go/wire_runners_quota.go:227<br>godaemon/internal/lifecycle/childruntime/childruntime.go:90<br>godaemon/internal/claudelive/store.go:94<br>godaemon/internal/lifecycle/deferredlive/deferredlive.go:208 …共501 | asleep, bot_id | 有處理 |
| `bot_read` | daemon/src/read_marks.rs:277<br>daemon/src/read_marks.rs:277<br>daemon/src/read_marks.rs:277 | — | godaemon/internal/api/readmarks/handlers.go:133<br>godaemon/internal/api/readmarks/handlers.go:133<br>godaemon/internal/api/readmarks/handlers.go:133<br>godaemon/internal/api/readmarks/handlers.go:133 …共20 | — | 有處理 |
| `bot_read_seen` | — | — | godaemon/internal/api/readmarks/handlers.go:131<br>godaemon/internal/api/readmarks/handlers.go:131<br>godaemon/internal/api/readmarks/handlers.go:131<br>godaemon/internal/api/readmarks/handlers.go:131 …共20 | bot_id | — |
| `bot_share_changed` | daemon/src/runners/share_admin.rs:67<br>daemon/src/runners/share_admin.rs:74<br>daemon/src/runners/share_admin.rs:99<br>daemon/src/runners/share_admin.rs:67 …共9 | allow_embed, bot_id, enabled | godaemon/internal/api/share/share.go:85 | allow_embed, bot_id, enabled | bot_id |
| `bot_status` | daemon/src/state.rs:680<br>daemon/src/state.rs:680<br>daemon/src/state.rs:680 | bot_id, connected, herdr_session, host, limit_hit, run | godaemon/internal/botstatus/botstatus.go:201<br>godaemon/internal/botstatus/botstatus.go:201<br>godaemon/internal/botstatus/botstatus.go:201<br>godaemon/internal/botstatus/botstatus.go:201 …共19 | — | 有處理 |
| `bots_restart_done` | daemon/src/runners/bulk_restart.rs:354<br>daemon/src/runners/bulk_restart.rs:484<br>daemon/src/runners/bulk_restart.rs:354<br>daemon/src/runners/bulk_restart.rs:484 …共6 | batch_id, failed, ok, skipped | godaemon/internal/runners/reconcile/bulk.go:480<br>godaemon/internal/runners/reconcile/bulk.go:630<br>godaemon/internal/runners/reconcile/bulk.go:480<br>godaemon/internal/runners/reconcile/bulk.go:630 …共62 | batch_id, failed, ok, skipped | batch_id, failed, ok, skipped |
| `bots_restart_progress` | daemon/src/runners/bulk_restart.rs:398<br>daemon/src/runners/bulk_restart.rs:406<br>daemon/src/runners/bulk_restart.rs:414<br>daemon/src/runners/bulk_restart.rs:419 …共24 | batch_id, bot_id, error, index, name, status, total | godaemon/internal/runners/reconcile/bulk.go:565<br>godaemon/internal/runners/reconcile/bulk.go:565<br>godaemon/internal/runners/reconcile/bulk.go:565<br>godaemon/internal/runners/reconcile/bulk.go:565 …共31 | — | 有處理 |
| `build_slots_updated` | daemon/src/runners/build_counts.rs:131<br>daemon/src/runners/build_counts.rs:131<br>daemon/src/runners/build_counts.rs:131 | — | godaemon/internal/runners/buildslots/buildslots.go:111<br>godaemon/internal/runners/buildslots/buildslots.go:111<br>godaemon/internal/runners/buildslots/buildslots.go:111<br>godaemon/internal/runners/buildslots/buildslots.go:111 …共19 | — | 有處理 |
| `cli_update_done` | daemon/src/cli_update.rs:712<br>daemon/src/cli_update.rs:785<br>daemon/src/cli_update.rs:1165<br>daemon/src/cli_update.rs:712 …共9 | — | godaemon/internal/runners/cliupdate/recover.go:183<br>godaemon/internal/runners/cliupdate/run.go:59<br>godaemon/internal/runners/cliupdate/start.go:204<br>godaemon/internal/runners/cliupdate/recover.go:183 …共84 | — | 有處理 |
| `cli_update_progress` | daemon/src/cli_update.rs:806<br>daemon/src/cli_update.rs:830<br>daemon/src/cli_update.rs:852<br>daemon/src/cli_update.rs:933 …共15 | from, to | godaemon/internal/runners/cliupdate/recover.go:196<br>godaemon/internal/runners/cliupdate/run.go:38<br>godaemon/internal/runners/cliupdate/recover.go:196<br>godaemon/internal/runners/cliupdate/run.go:38 …共56 | phase | 有處理 |
| `codex_reset_updated` | daemon/src/codex_reset.rs:229<br>daemon/src/codex_reset.rs:229<br>daemon/src/codex_reset.rs:229 | — | godaemon/internal/codexreset/service.go:115 | — | 有處理 |
| `composer_draft` | daemon/src/runners/composer_draft_watch.rs:41<br>daemon/src/runners/composer_draft_watch.rs:41<br>daemon/src/runners/composer_draft_watch.rs:41 | bot_id, present, run_id | godaemon/internal/runners/events/composerwatch.go:69<br>godaemon/internal/runners/events/composerwatch.go:69<br>godaemon/internal/runners/events/composerwatch.go:69<br>godaemon/internal/runners/events/composerwatch.go:69 …共19 | bot_id, present, run_id | bot_id, present |
| `daemon_status` | daemon/src/state.rs:736<br>daemon/src/state.rs:736<br>daemon/src/state.rs:736 | default_connected, herdr_connected, hosts | godaemon/cmd/agents-managerd-go/wire_hosts.go:226<br>godaemon/cmd/agents-managerd-go/wire_hosts.go:226<br>godaemon/cmd/agents-managerd-go/wire_hosts.go:226<br>godaemon/cmd/agents-managerd-go/wire_hosts.go:226 …共19 | — | default_connected, herdr_connected, hosts |
| `deploy_wait` | daemon/src/deploy_wait.rs:330<br>daemon/src/deploy_wait.rs:490<br>daemon/src/deploy_wait.rs:621<br>daemon/src/deploy_wait.rs:330 …共9 | first, wait | — | — | 有處理 |
| `draft_updated` | daemon/src/drafts.rs:154<br>daemon/src/drafts.rs:169<br>daemon/src/drafts.rs:154<br>daemon/src/drafts.rs:169 …共6 | — | godaemon/internal/api/drafts/clear.go:30<br>godaemon/internal/api/drafts/handler.go:68<br>godaemon/internal/api/drafts/clear.go:30<br>godaemon/internal/api/drafts/handler.go:68 …共39 | — | client_id, key, rev, text |
| `herdr_integration_auto_install` | daemon/src/herdr_integration.rs:429<br>daemon/src/herdr_integration.rs:429<br>daemon/src/herdr_integration.rs:429 | error, host, name, ok, state | godaemon/internal/runners/herdrintegration/service.go:96<br>godaemon/internal/runners/herdrintegration/service.go:96<br>godaemon/internal/runners/herdrintegration/service.go:96<br>godaemon/internal/runners/herdrintegration/service.go:96 …共19 | — | 有處理 |
| `herdr_recovery_done` | daemon/src/herdr_recovery.rs:88<br>daemon/src/herdr_recovery.rs:88<br>daemon/src/herdr_recovery.rs:88 | — | godaemon/internal/herdrrecovery/recovery.go:143<br>godaemon/internal/herdrrecovery/recovery.go:143<br>godaemon/internal/herdrrecovery/recovery.go:143<br>godaemon/internal/herdrrecovery/recovery.go:143 …共19 | — | children_lost, failed, limited, recovery_id, resumed, skipped |
| `herdr_update_done` | daemon/src/herdr_upgrade.rs:338<br>daemon/src/herdr_upgrade.rs:338<br>daemon/src/herdr_upgrade.rs:338 | — | godaemon/internal/runners/herdrupgrade/service.go:191<br>godaemon/internal/runners/herdrupgrade/service.go:191<br>godaemon/internal/runners/herdrupgrade/service.go:191<br>godaemon/internal/runners/herdrupgrade/service.go:191 …共28 | — | 有處理 |
| `herdr_update_progress` | daemon/src/herdr_upgrade.rs:415<br>daemon/src/herdr_upgrade.rs:415<br>daemon/src/herdr_upgrade.rs:415 | host, manual_upgrade_command, phase, session, target_version, update_id | godaemon/internal/runners/herdrupgrade/service.go:237<br>godaemon/internal/runners/herdrupgrade/service.go:237<br>godaemon/internal/runners/herdrupgrade/service.go:237<br>godaemon/internal/runners/herdrupgrade/service.go:237 …共28 | host, manual_upgrade_command, phase, session, target_version, update_id | 有處理 |
| `hook_fenced` | crates/am-lifecycle/src/hookrecv.rs:1814<br>crates/am-lifecycle/src/hookrecv.rs:1834<br>crates/am-lifecycle/src/hookrecv.rs:1814<br>crates/am-lifecycle/src/hookrecv.rs:1834 …共6 | bot_id, prior_run_id, provider, run_id, session_id, why | godaemon/internal/lifecycle/hookproc/hookproc.go:480<br>godaemon/internal/lifecycle/hookproc/hookproc.go:480<br>godaemon/internal/lifecycle/hookproc/hookproc.go:480<br>godaemon/internal/lifecycle/hookproc/hookproc.go:480 …共19 | bot_id, prior_run_id, provider, run_id, session_id, why | — |
| `host_changed` | daemon/src/api.rs:4342<br>daemon/src/api.rs:4342<br>daemon/src/app_ports_p3.rs:87<br>daemon/src/state.rs:783 …共9 | connected, error, name | godaemon/cmd/agents-managerd-go/wire_hosts.go:291<br>godaemon/internal/api/hostcrud/hostcrud.go:381<br>godaemon/internal/hostwire/hostchanged.go:36<br>godaemon/cmd/agents-managerd-go/wire_hosts.go:291 …共66 | connected, error, name | baseline, claude_login_expires_at, connected, deleted, herdr, host, identities, name, tools |
| `identities_changed` | daemon/src/api.rs:5588<br>daemon/src/api.rs:5704<br>daemon/src/api.rs:5588<br>daemon/src/api.rs:5704 …共9 | — | godaemon/internal/api/hostidentity/identities.go:153<br>godaemon/internal/api/hostidentity/identities.go:288<br>godaemon/internal/runners/identitysync/service.go:661<br>godaemon/internal/api/hostidentity/identities.go:153 …共57 | — | 有處理 |
| `identity_prefs_changed` | daemon/src/identity_prefs.rs:110<br>daemon/src/identity_prefs.rs:110<br>daemon/src/identity_prefs.rs:110 | disabled, host, identity, kind | — | — | disabled, host, identity, kind |
| `kind_prefs_changed` | daemon/src/identity_prefs.rs:255<br>daemon/src/identity_prefs.rs:255<br>daemon/src/identity_prefs.rs:255 | disabled, host, kind | — | — | disabled, host, kind |
| `ledger_updated` | daemon/src/ledger_api.rs:199<br>daemon/src/ledger_api.rs:199<br>daemon/src/ledger_api.rs:199<br>crates/am-lifecycle/src/lifecycle/ledger_ingest.rs:21 | item_id, project_id, source_message_id | godaemon/internal/api/ledger/handler.go:358<br>godaemon/internal/api/ledger/handler.go:431<br>godaemon/internal/ledger/ingest/ingest.go:45<br>godaemon/internal/api/ledger/handler.go:358 …共59 | item_id, project_id, source_message_id | source_message_id |
| `local_fallback` | — | — | godaemon/internal/cmd/remotecargo/flow.go:193 | — | — |
| `mem_updated` | daemon/src/app_ports_p3.rs:160<br>daemon/src/app_ports_p3.rs:160<br>daemon/src/app_ports_p3.rs:160 | — | godaemon/cmd/agents-managerd-go/wire_miscwrites.go:96<br>godaemon/cmd/agents-managerd-go/wire_miscwrites.go:96 | — | 有處理 |
| `message_added` | crates/am-lifecycle/src/ask_answers.rs:249<br>crates/am-lifecycle/src/lifecycle/messages.rs:73<br>crates/am-lifecycle/src/lifecycle/messages.rs:128<br>crates/am-lifecycle/src/lifecycle/messages.rs:174 …共20 | bot_id, message | godaemon/internal/lifecycle/messages/messages.go:61<br>godaemon/internal/lifecycle/prompt/promptstore.go:111<br>godaemon/internal/lifecycle/prompt/promptstore.go:266<br>godaemon/internal/lifecycle/sendwire/prompt.go:80 …共80 | bot_id, message | 有處理 |
| `messages_rewound` | daemon/src/runners/rewind.rs:230<br>daemon/src/runners/rewind.rs:230<br>daemon/src/runners/rewind.rs:230 | bot_id, message_id, rewound_at | godaemon/internal/runners/rewind/runner.go:259<br>godaemon/internal/runners/rewind/runner.go:259<br>godaemon/internal/runners/rewind/runner.go:259<br>godaemon/internal/runners/rewind/runner.go:259 …共19 | bot_id, message_id, rewound_at | message_id, rewound_at |
| `panes_changed` | daemon/src/panes.rs:712<br>daemon/src/runners/panes.rs:239<br>daemon/src/panes.rs:712<br>daemon/src/runners/panes.rs:239 …共6 | host | godaemon/internal/runners/reconcile/panes.go:417<br>godaemon/internal/runners/reconcile/side.go:51<br>godaemon/internal/runners/reconcile/panes.go:417<br>godaemon/internal/runners/reconcile/panes.go:417 …共50 | host | 有處理 |
| `pending_question_hint` | crates/am-lifecycle/src/judge/ask_option.rs:441<br>crates/am-lifecycle/src/judge/ask_option.rs:441<br>crates/am-lifecycle/src/judge/ask_option.rs:441 | bot_id, run_id, tool_use_id | — | — | — |
| `preview_changed` | daemon/src/preview.rs:767<br>daemon/src/preview.rs:767<br>daemon/src/preview.rs:767 | bot_id, port, source, status | godaemon/internal/preview/service.go:159<br>godaemon/internal/preview/service.go:159<br>godaemon/internal/preview/service.go:159<br>godaemon/internal/preview/service.go:159 …共19 | bot_id, port, source, status | bot_id |
| `project_changed` | daemon/src/api.rs:2001<br>daemon/src/api.rs:2012<br>daemon/src/api.rs:2240<br>daemon/src/api.rs:2463 …共51 | project_id, reason | godaemon/cmd/agents-managerd-go/wire_events.go:332<br>godaemon/internal/api/hostcrud/hostcrud.go:448<br>godaemon/internal/github/detect.go:391<br>godaemon/internal/runners/promote/service.go:388 …共208 | project_id, reason | 有處理 |
| `quota_updated` | daemon/src/api.rs:5700<br>daemon/src/api.rs:5700<br>daemon/src/app_ports_p3.rs:111<br>daemon/src/identity_kind.rs:97 …共36 | host, kind, quota | godaemon/cmd/agents-managerd-go/wire_hosts_services.go:176<br>godaemon/internal/api/hostidentity/identities.go:299<br>godaemon/internal/runners/agyauth/agyauth.go:84<br>godaemon/internal/runners/identitykind/identitykind.go:132 …共101 | host, kind, quota | kind, kinds, quota |
| `resync` | crates/am-lifecycle/src/lifecycle/agy_insert.rs:353<br>crates/am-lifecycle/src/lifecycle/start.rs:1231<br>crates/am-lifecycle/src/lifecycle/agy_insert.rs:353<br>crates/am-lifecycle/src/lifecycle/agy_insert.rs:353 …共6 | bot_id, reason, turn_id | godaemon/internal/lifecycle/agyinsert/insert.go:593<br>godaemon/internal/lifecycle/prompt/promptstore.go:117<br>godaemon/internal/lifecycle/prompt/promptstore.go:385<br>godaemon/internal/lifecycle/agyinsert/insert.go:593 …共58 | bot_id, reason, turn_id | 有處理 |
| `schedule_notice` | daemon/src/schedules/runner.rs:141<br>daemon/src/schedules/runner.rs:141<br>daemon/src/schedules/runner.rs:141 | attempt_no, error, occurrence_id, outcome, project_id, schedule_code, schedule_id, schedule_name, status | godaemon/internal/schedules/runner.go:272<br>godaemon/internal/schedules/runner.go:272<br>godaemon/internal/schedules/runner.go:272<br>godaemon/internal/schedules/runner.go:272 …共19 | attempt_no, error, occurrence_id, outcome, project_id, schedule_code, schedule_id, schedule_name, status | attempt_no, error, occurrence_id, outcome, schedule_code, schedule_name, status |
| `schedules_changed` | daemon/src/api.rs:3932<br>daemon/src/api.rs:3932<br>daemon/src/schedules/api.rs:146<br>daemon/src/schedules/base.rs:466 …共21 | id, project_id | godaemon/internal/schedules/api.go:311<br>godaemon/internal/schedules/base_service.go:588<br>godaemon/internal/schedules/runner.go:270<br>godaemon/internal/schedules/runner.go:582 …共153 | id, project_id | id, project_id |
| `supervisor_changed` | daemon/src/app_ports_p4obs.rs:123<br>daemon/src/claude_review/triage.rs:94<br>daemon/src/claude_review_api.rs:405<br>daemon/src/deploy_now.rs:452 …共171 | acked, applied_live, approval, approval_superseded, approvals_reassigned, assignment_id, bot_id, bot_request, by, changelog_review, deploy_now, events, generation, inbox_gave_up, incident, judge_report_evidence, judge_same_work, judge_stuck_screen, lease, model, ops_alert, persona_version, quota_reset_at, reason, release_triage, release_triage_notice, responder, responder_bot_id, responder_persona_version, restarted, retry_at, sha, started, status, stopped, summary_version, to_role, watchdog, why | godaemon/internal/goneburst/store.go:128<br>godaemon/internal/herdrrecovery/recovery.go:163<br>godaemon/internal/lifecycle/codexnotice/codexnotice.go:107<br>godaemon/internal/lifecycle/judge/collision.go:476 …共238 | acked, applied_live, approval, approval_superseded, approvals_reassigned, assignment_id, bot_id, bot_request, by, changelog_review, deploy_now, events, generation, inbox_gave_up, incident, judge_report_evidence, judge_same_work, lease, model, ops_alert, persona_version, quota_reset_at, reason, release_triage, release_triage_notice, responder, responder_bot_id, responder_persona_version, restarted, retry_at, sha, started, status, stopped, summary_version, to_role, watchdog, why | 有處理 |
| `supervisor_health` | daemon/src/runners/supervisor/health.rs:70<br>daemon/src/runners/supervisor/health.rs:70<br>daemon/src/runners/supervisor/health.rs:70 | — | godaemon/internal/supervisor/supwire/health.go:138<br>godaemon/internal/supervisor/supwire/health.go:138<br>godaemon/internal/supervisor/supwire/health.go:138<br>godaemon/internal/supervisor/supwire/health.go:138 …共5 | — | — |
| `tool_install_done` | daemon/src/tool_install_shell.rs:173<br>daemon/src/tool_install_shell.rs:177<br>daemon/src/tool_install_shell.rs:189<br>daemon/src/tool_install_shell.rs:207 …共12 | — | godaemon/internal/runners/toolinstall/toolinstall.go:271<br>godaemon/internal/runners/toolinstall/toolinstall.go:279<br>godaemon/internal/runners/toolinstall/toolinstall.go:296<br>godaemon/internal/runners/toolinstall/toolinstall.go:300 …共76 | — | 有處理 |
| `turn_progress` | daemon/src/api_bot/runtime.rs:1805<br>daemon/src/api_bot/runtime.rs:1805<br>crates/am-lifecycle/src/lifecycle/poller.rs:105<br>daemon/src/api_bot/runtime.rs:1805 …共6 | — | godaemon/internal/lifecycle/poller/progress.go:115<br>godaemon/internal/lifecycle/poller/progress.go:115<br>godaemon/internal/lifecycle/poller/progress.go:115<br>godaemon/internal/lifecycle/poller/progress.go:115 …共20 | — | activity, alert, est_cost_microusd, revision, text, turn_id |
| `turn_updated` | crates/am-lifecycle/src/lifecycle/messages.rs:207<br>crates/am-lifecycle/src/lifecycle/messages.rs:207<br>crates/am-lifecycle/src/lifecycle/messages.rs:207 | bot_id, turn | godaemon/internal/lifecycle/messages/turn.go:41<br>godaemon/internal/lifecycle/messages/turn.go:41<br>godaemon/internal/lifecycle/messages/turn.go:41<br>godaemon/internal/lifecycle/messages/turn.go:41 …共20 | bot_id, turn | 有處理 |
| `update_chain_done` | daemon/src/update_chain.rs:187<br>daemon/src/update_chain.rs:187<br>daemon/src/update_chain.rs:187 | — | godaemon/internal/runners/updatechain/drive.go:200<br>godaemon/internal/runners/updatechain/drive.go:200<br>godaemon/internal/runners/updatechain/drive.go:200<br>godaemon/internal/runners/updatechain/drive.go:200 …共28 | — | 有處理 |
| `update_chain_progress` | daemon/src/update_chain.rs:164<br>daemon/src/update_chain.rs:304<br>daemon/src/update_chain.rs:356<br>daemon/src/update_chain.rs:164 …共9 | chain_id, members, phase | godaemon/internal/runners/updatechain/drive.go:181<br>godaemon/internal/runners/updatechain/drive.go:262<br>godaemon/internal/runners/updatechain/service.go:255<br>godaemon/internal/runners/updatechain/drive.go:181 …共84 | chain_id, members, phase | 有處理 |
| `update_restart_changed` | daemon/src/update_restart.rs:43<br>daemon/src/update_restart.rs:43<br>daemon/src/update_restart.rs:43 | bot_ids | godaemon/internal/api/cclass/update_restart.go:47<br>godaemon/internal/api/cclass/update_restart.go:47<br>godaemon/internal/api/cclass/update_restart.go:47<br>godaemon/internal/api/cclass/update_restart.go:47 …共5 | — | 有處理 |
| `upstream_update` | daemon/src/runners/upstream_update.rs:71<br>crates/am-base/src/upstream_update.rs:472<br>crates/am-base/src/upstream_update.rs:546<br>daemon/src/runners/upstream_update.rs:71 …共9 | — | godaemon/internal/upstreamupdate/watch.go:199<br>godaemon/internal/upstreamupdate/watch.go:307<br>godaemon/internal/upstreamupdate/auto.go:108<br>godaemon/internal/upstreamupdate/watch.go:199 …共75 | — | 有處理 |
### 7. 無法解析的發出處（需人工判斷）
#### Rust
- daemon/src/api_bot/adapter.rs:711 `failure`
- daemon/src/app_ports_p4.rs:461 `&event.kind`
- daemon/src/app_ports_p4.rs:461 `payload`
- daemon/src/internal_emit.rs:71 `&input.kind`
- daemon/src/internal_emit.rs:71 `input.payload`
- crates/am-base/src/golden_record.rs:829 `lines`
- crates/am-base/src/golden_record.rs:843 `&rest`
- crates/am-lifecycle/src/send_ports.rs:190 `kind`
- crates/am-lifecycle/src/send_ports.rs:193 `envelope`
- crates/am-lifecycle/src/session_ports.rs:95 `kind`
- crates/am-lifecycle/src/session_ports.rs:98 `envelope`
#### Go
- godaemon/cmd/agents-managerd-go/main.go:131 `os.Getenv("AM_GATEWAY_SECRET")`
- godaemon/cmd/agents-managerd-go/api.go:59 `e`
- godaemon/cmd/agents-managerd-go/main.go:131 `*upstream os.Getenv("AM_GATEWAY_SECRET")`
- godaemon/cmd/agents-managerd-go/shadow_api.go:153 `nil`
- godaemon/cmd/agents-managerd-go/shadow_api.go:161 `nil`
- godaemon/cmd/agents-managerd-go/wire_api_pending.go:57 `ctx`
- godaemon/cmd/agents-managerd-go/wire_api_pending.go:57 `bot`
- godaemon/cmd/agents-managerd-go/wire_api_recheck.go:159 `e`
- godaemon/cmd/agents-managerd-go/wire_lifecycle_turnerr.go:122 `string(bot)`
- godaemon/internal/agylive/agylive.go:141 `botID string`
- godaemon/internal/agylive/agylive.go:181 `bot.ID`
- godaemon/internal/agylive/agylive.go:210 `bot.ID`
- godaemon/internal/bgjobsobs/observe.go:40 `run.BotID`
- godaemon/internal/claudelive/observe.go:61 `botID string`
- godaemon/internal/claudelive/observe.go:156 `bot.ID`
- godaemon/internal/codexasync/observe.go:255 `run.BotID`
- godaemon/internal/groklive/groklive.go:40 `botID string`
- godaemon/internal/groklive/groklive.go:87 `bot.ID`
- godaemon/internal/lifecycle/blockedreason/blockedreason.go:125 `run.BotID`
- godaemon/internal/lifecycle/compaction/compaction.go:31 `bot ports.BotID`
- godaemon/internal/lifecycle/compaction/compaction.go:198 `bot.ID`
- godaemon/internal/lifecycle/dangerousrm/dangerousrm.go:37 `bot ports.BotID`
- godaemon/internal/lifecycle/dangerousrm/dangerousrm.go:219 `ports.BotID(run.BotID)`
- godaemon/internal/lifecycle/dangerousrm/dangerousrm.go:273 `ports.BotID(run.BotID)`
- godaemon/internal/lifecycle/hookproc/hookproc.go:368 `ports.BotID(bot)`
- godaemon/internal/lifecycle/livedebt/livedebt.go:38 `bot ports.BotID`
- godaemon/internal/lifecycle/livedebt/livedebt.go:168 `ports.BotID(committed.BotID)`
- godaemon/internal/lifecycle/livedebt/livedebt.go:181 `ports.BotID(run.BotID)`
- godaemon/internal/lifecycle/poller/fallback.go:55 `bot ports.BotID`
- godaemon/cmd/agents-managerd-go/wire_api_recheck.go:159 `botID`
- godaemon/internal/lifecycle/prompt/slash.go:76 `bot ports.BotID`
- godaemon/internal/lifecycle/prompt/slash.go:489 `ports.BotID(botID)`
- godaemon/internal/lifecycle/recheck/warnings.go:68 `bot string`
- godaemon/cmd/agents-managerd-go/wire_api_recheck.go:159 `bot`
- godaemon/internal/lifecycle/statuslinemodel/statuslinemodel.go:89 `ports.BotID(run.BotID)`
- godaemon/internal/lifecycle/turnclose/turnclose.go:16 `bot ports.BotID`
- godaemon/internal/lifecycle/turnerror/capture.go:22 `bot ports.BotID`
- godaemon/internal/lifecycle/turnerror/capture.go:149 `ports.BotID(botID)`
- godaemon/internal/runners/bgstuck/bgstuck.go:29 `bot ports.BotID`
- godaemon/internal/runners/bgstuck/bgstuck.go:76 `run.BotID`
- godaemon/internal/runners/cliupdate/muse.go:60 `run.BotID`
- godaemon/internal/runners/cliupdate/notices.go:297 `run.BotID`
- godaemon/internal/runners/codexmigration/codexmigration.go:275 `run.BotID`
- godaemon/internal/runners/codexmigration/codexmigration.go:289 `run.BotID`
- godaemon/internal/runners/codexmigration/codexmigration.go:360 `run.BotID`
- godaemon/internal/runners/events/statusdeps.go:38 `bot string`
- godaemon/internal/runners/events/statuspath.go:177 `run.BotID`
- godaemon/internal/runners/paneidentity/sync.go:48 `botID string`
- godaemon/internal/runners/paneidentity/sync.go:223 `bot.ID`
- godaemon/internal/runners/recheck/recheck.go:52 `bot string`
- godaemon/internal/runners/recheck/recheck.go:323 `bot.ID`
- godaemon/internal/runners/reconcile/bulk.go:615 `t.BotID`
- godaemon/internal/runners/reconcile/deps.go:33 `botID string`
- godaemon/internal/runners/reconcile/hostpass.go:122 `botID string`
- godaemon/internal/runners/reconcile/hostpass.go:609 `bot.ID`
- godaemon/internal/apibot/runner/completion.go:43 `bot string`
- godaemon/internal/apibot/runner/completion.go:169 `key.BotID`
- godaemon/internal/apibot/runner/completion.go:575 `key.BotID`
- godaemon/internal/apibot/runtime/adapters.go:14 `bot ports.BotID`
- godaemon/internal/lifecycle/compaction/compaction.go:28 `bot ports.BotID`
- godaemon/internal/lifecycle/compaction/compaction.go:192 `bot.ID`
- godaemon/internal/lifecycle/hookproc/agy.go:268 `ports.BotID(e.bot.ID)`
- godaemon/internal/lifecycle/hookproc/complete.go:233 `ports.BotID(e.bot.ID)`
- godaemon/internal/lifecycle/hookproc/complete.go:321 `ports.BotID(out.bot)`
- godaemon/cmd/agents-managerd-go/wire_api_relay.go:344 `bot`
- godaemon/internal/lifecycle/hookproc/events.go:608 `ports.BotID(toBot)`
- godaemon/internal/lifecycle/live/relaywatch.go:82 `botID string`
- godaemon/internal/lifecycle/live/relaywatch.go:283 `run.BotID`
- godaemon/internal/lifecycle/live/relaywatch.go:477 `w.BotID`
- godaemon/internal/lifecycle/observewire/transcript.go:30 `bot ports.BotID`
- godaemon/internal/lifecycle/agyinsert/insert.go:53 `bot ports.BotID`
- godaemon/internal/lifecycle/agyinsert/insert.go:588 `ports.BotID(bot)`
- godaemon/internal/lifecycle/agyinsert/insert.go:590 `ports.BotID(bot)`
- godaemon/internal/lifecycle/transcript/host.go:6 `botID string`
- godaemon/internal/lifecycle/transcript/import.go:63 `bot.ID`
- godaemon/internal/lifecycle/owed/owed.go:56 `bot ports.BotID`
- godaemon/internal/lifecycle/poller/external.go:40 `bot ports.BotID`
- godaemon/internal/lifecycle/poller/external.go:136 `run.BotID`
- godaemon/internal/lifecycle/poller/fallback.go:51 `bot ports.BotID`
- godaemon/cmd/agents-managerd-go/wire_api_relay.go:344 `botID`
- godaemon/internal/lifecycle/poller/hookless_capture.go:161 `run.BotID`
- godaemon/internal/lifecycle/poller/hookless_capture.go:173 `run.BotID`
- godaemon/internal/lifecycle/poller/resend.go:195 `st.bot`
- godaemon/internal/lifecycle/poller/stall.go:48 `bot ports.BotID`
- godaemon/internal/lifecycle/poller/stall.go:423 `st.bot`
- godaemon/internal/lifecycle/prompt/slash.go:44 `bot ports.BotID`
- godaemon/internal/lifecycle/prompt/slash.go:393 `ports.BotID(botID)`
- godaemon/internal/lifecycle/queue/revoke.go:117 `revoked.BotID`
- godaemon/internal/lifecycle/queue/service.go:17 `bot ports.BotID`
- godaemon/internal/lifecycle/resumegate/resumegate.go:42 `bot ports.BotID`
- godaemon/internal/lifecycle/resumegate/resumegate.go:157 `ports.BotID(bot.ID)`
- godaemon/internal/lifecycle/sendwire/ext.go:37 `bot ports.BotID`
- godaemon/internal/lifecycle/start/context.go:58 `bot.ID`
- godaemon/internal/lifecycle/start/service.go:17 `bot ports.BotID`
- godaemon/internal/lifecycle/stop/service.go:25 `bot ports.BotID`
- godaemon/internal/lifecycle/stuckturns/close.go:72 `bot.ID`
- godaemon/internal/lifecycle/stuckturns/close.go:161 `bot.ID`
- godaemon/internal/lifecycle/stuckturns/service.go:25 `bot ports.BotID`
- godaemon/internal/lifecycle/turnerror/capture.go:20 `bot ports.BotID`
- godaemon/internal/lifecycle/turnerror/capture.go:142 `ports.BotID(botID)`
- godaemon/internal/lifecycle/unsentdraft/unsentdraft.go:49 `bot ports.BotID`
- godaemon/internal/lifecycle/unsentdraft/unsentdraft.go:473 `ports.BotID(bot.ID)`
- godaemon/internal/apibot/runner/completion.go:43 `bot string`
- godaemon/internal/apibot/runner/completion.go:169 `key.BotID`
- godaemon/internal/apibot/runner/completion.go:575 `key.BotID`
- godaemon/internal/apibot/runtime/adapters.go:14 `bot ports.BotID`
- godaemon/internal/lifecycle/compaction/compaction.go:28 `bot ports.BotID`
- godaemon/internal/lifecycle/compaction/compaction.go:192 `bot.ID`
- godaemon/internal/lifecycle/hookproc/agy.go:268 `ports.BotID(e.bot.ID)`
- godaemon/internal/lifecycle/hookproc/complete.go:233 `ports.BotID(e.bot.ID)`
- godaemon/internal/lifecycle/hookproc/complete.go:321 `ports.BotID(out.bot)`
- godaemon/cmd/agents-managerd-go/wire_apibot.go:195 `bot`
- godaemon/internal/lifecycle/hookproc/events.go:608 `ports.BotID(toBot)`
- godaemon/internal/lifecycle/live/relaywatch.go:82 `botID string`
- godaemon/internal/lifecycle/live/relaywatch.go:283 `run.BotID`
- godaemon/internal/lifecycle/live/relaywatch.go:477 `w.BotID`
- godaemon/internal/lifecycle/observewire/transcript.go:30 `bot ports.BotID`
- godaemon/internal/lifecycle/agyinsert/insert.go:53 `bot ports.BotID`
- godaemon/internal/lifecycle/agyinsert/insert.go:588 `ports.BotID(bot)`
- godaemon/internal/lifecycle/agyinsert/insert.go:590 `ports.BotID(bot)`
- godaemon/internal/lifecycle/transcript/host.go:6 `botID string`
- godaemon/internal/lifecycle/transcript/import.go:63 `bot.ID`
- godaemon/internal/lifecycle/owed/owed.go:56 `bot ports.BotID`
- godaemon/internal/lifecycle/poller/external.go:40 `bot ports.BotID`
- godaemon/internal/lifecycle/poller/external.go:136 `run.BotID`
- godaemon/internal/lifecycle/poller/fallback.go:51 `bot ports.BotID`
- godaemon/cmd/agents-managerd-go/wire_apibot.go:195 `botID`
- godaemon/internal/lifecycle/poller/hookless_capture.go:161 `run.BotID`
- godaemon/internal/lifecycle/poller/hookless_capture.go:173 `run.BotID`
- godaemon/internal/lifecycle/poller/resend.go:195 `st.bot`
- godaemon/internal/lifecycle/poller/stall.go:48 `bot ports.BotID`
- godaemon/internal/lifecycle/poller/stall.go:423 `st.bot`
- godaemon/internal/lifecycle/prompt/slash.go:44 `bot ports.BotID`
- godaemon/internal/lifecycle/prompt/slash.go:393 `ports.BotID(botID)`
- godaemon/internal/lifecycle/queue/revoke.go:117 `revoked.BotID`
- godaemon/internal/lifecycle/queue/service.go:17 `bot ports.BotID`
- godaemon/internal/lifecycle/resumegate/resumegate.go:42 `bot ports.BotID`
- godaemon/internal/lifecycle/resumegate/resumegate.go:157 `ports.BotID(bot.ID)`
- godaemon/internal/lifecycle/sendwire/ext.go:37 `bot ports.BotID`
- godaemon/internal/lifecycle/start/context.go:58 `bot.ID`
- godaemon/internal/lifecycle/start/service.go:17 `bot ports.BotID`
- godaemon/internal/lifecycle/stop/service.go:25 `bot ports.BotID`
- godaemon/internal/lifecycle/stuckturns/close.go:72 `bot.ID`
- godaemon/internal/lifecycle/stuckturns/close.go:161 `bot.ID`
- godaemon/internal/lifecycle/stuckturns/service.go:25 `bot ports.BotID`
- godaemon/internal/lifecycle/turnerror/capture.go:20 `bot ports.BotID`
- godaemon/internal/lifecycle/turnerror/capture.go:142 `ports.BotID(botID)`
- godaemon/internal/lifecycle/unsentdraft/unsentdraft.go:49 `bot ports.BotID`
- godaemon/internal/lifecycle/unsentdraft/unsentdraft.go:473 `ports.BotID(bot.ID)`
- godaemon/cmd/agents-managerd-go/wire_apibot.go:223 `ctx event`
- godaemon/cmd/agents-managerd-go/wire_bgstuck.go:24 `ctx string(bot)`
- godaemon/cmd/agents-managerd-go/wire_events.go:226 `ctx kind payload`
- godaemon/cmd/agents-managerd-go/wire_events.go:513 `ctx`
- godaemon/cmd/agents-managerd-go/wire_events.go:513 `bot`
- godaemon/cmd/agents-managerd-go/wire_hosts.go:143 `ctx`
- godaemon/cmd/agents-managerd-go/wire_hosts.go:143 `kind`
- godaemon/cmd/agents-managerd-go/wire_hosts.go:143 `payload`
- godaemon/cmd/agents-managerd-go/wire_hosts.go:173 `kind`
- godaemon/cmd/agents-managerd-go/wire_hosts.go:173 `payload`
- godaemon/cmd/agents-managerd-go/wire_hosts.go:217 `ctx`
- godaemon/cmd/agents-managerd-go/wire_hosts.go:294 `ctx`
- godaemon/cmd/agents-managerd-go/wire_hosts_herdr.go:21 `ctx`
- godaemon/cmd/agents-managerd-go/wire_hosts_herdr.go:21 `kind`
- godaemon/cmd/agents-managerd-go/wire_hosts_herdr.go:21 `payload`
- godaemon/cmd/agents-managerd-go/wire_hosts_identity.go:17 `ctx`
- godaemon/cmd/agents-managerd-go/wire_hosts_identity.go:17 `kind`
- godaemon/cmd/agents-managerd-go/wire_hosts_identity.go:17 `payload`
- godaemon/cmd/agents-managerd-go/wire_hosts_login.go:31 `ctx`
- godaemon/cmd/agents-managerd-go/wire_hosts_login.go:31 `kind`
- godaemon/cmd/agents-managerd-go/wire_hosts_login.go:31 `payload`
- godaemon/cmd/agents-managerd-go/wire_hosts_login.go:41 `ctx`
- godaemon/cmd/agents-managerd-go/wire_hosts_login.go:41 `kind`
- godaemon/cmd/agents-managerd-go/wire_hosts_login.go:41 `payload`
- godaemon/cmd/agents-managerd-go/wire_hosts_services.go:218 `l`
- godaemon/cmd/agents-managerd-go/wire_lifecycle_turnerr.go:122 `string(bot)`
- godaemon/internal/agylive/agylive.go:141 `botID string`
- godaemon/internal/agylive/agylive.go:181 `bot.ID`
- godaemon/internal/agylive/agylive.go:210 `bot.ID`
- godaemon/internal/bgjobsobs/observe.go:40 `run.BotID`
- godaemon/internal/claudelive/observe.go:61 `botID string`
- godaemon/internal/claudelive/observe.go:156 `bot.ID`
- godaemon/internal/codexasync/observe.go:255 `run.BotID`
- godaemon/internal/groklive/groklive.go:40 `botID string`
- godaemon/internal/groklive/groklive.go:87 `bot.ID`
- godaemon/internal/lifecycle/blockedreason/blockedreason.go:125 `run.BotID`
- godaemon/internal/lifecycle/compaction/compaction.go:31 `bot ports.BotID`
- godaemon/internal/lifecycle/compaction/compaction.go:198 `bot.ID`
- godaemon/internal/lifecycle/dangerousrm/dangerousrm.go:37 `bot ports.BotID`
- godaemon/internal/lifecycle/dangerousrm/dangerousrm.go:219 `ports.BotID(run.BotID)`
- godaemon/internal/lifecycle/dangerousrm/dangerousrm.go:273 `ports.BotID(run.BotID)`
- godaemon/internal/lifecycle/hookproc/hookproc.go:368 `ports.BotID(bot)`
- godaemon/internal/lifecycle/livedebt/livedebt.go:38 `bot ports.BotID`
- godaemon/internal/lifecycle/livedebt/livedebt.go:168 `ports.BotID(committed.BotID)`
- godaemon/internal/lifecycle/livedebt/livedebt.go:181 `ports.BotID(run.BotID)`
- godaemon/internal/lifecycle/poller/fallback.go:55 `bot ports.BotID`
- godaemon/cmd/agents-managerd-go/wire_hosts_services.go:218 `botID`
- godaemon/internal/lifecycle/prompt/slash.go:76 `bot ports.BotID`
- godaemon/internal/lifecycle/prompt/slash.go:489 `ports.BotID(botID)`
- godaemon/internal/lifecycle/recheck/warnings.go:68 `bot string`
- godaemon/cmd/agents-managerd-go/wire_hosts_services.go:218 `bot`
- godaemon/internal/lifecycle/statuslinemodel/statuslinemodel.go:89 `ports.BotID(run.BotID)`
- godaemon/internal/lifecycle/turnclose/turnclose.go:16 `bot ports.BotID`
- godaemon/internal/lifecycle/turnerror/capture.go:22 `bot ports.BotID`
- godaemon/internal/lifecycle/turnerror/capture.go:149 `ports.BotID(botID)`
- godaemon/internal/runners/bgstuck/bgstuck.go:29 `bot ports.BotID`
- godaemon/internal/runners/bgstuck/bgstuck.go:76 `run.BotID`
- godaemon/internal/runners/cliupdate/muse.go:60 `run.BotID`
- godaemon/internal/runners/cliupdate/notices.go:297 `run.BotID`
- godaemon/internal/runners/codexmigration/codexmigration.go:275 `run.BotID`
- godaemon/internal/runners/codexmigration/codexmigration.go:289 `run.BotID`
- godaemon/internal/runners/codexmigration/codexmigration.go:360 `run.BotID`
- godaemon/internal/runners/events/statusdeps.go:38 `bot string`
- godaemon/internal/runners/events/statuspath.go:177 `run.BotID`
- godaemon/internal/runners/paneidentity/sync.go:48 `botID string`
- godaemon/internal/runners/paneidentity/sync.go:223 `bot.ID`
- godaemon/internal/runners/recheck/recheck.go:52 `bot string`
- godaemon/internal/runners/recheck/recheck.go:323 `bot.ID`
- godaemon/internal/runners/reconcile/bulk.go:615 `t.BotID`
- godaemon/internal/runners/reconcile/deps.go:33 `botID string`
- godaemon/internal/runners/reconcile/hostpass.go:122 `botID string`
- godaemon/internal/runners/reconcile/hostpass.go:609 `bot.ID`
- godaemon/cmd/agents-managerd-go/wire_lifecycle_poll.go:108 ``
- godaemon/cmd/agents-managerd-go/wire_lifecycle_poll_external.go:76 `ctx bot m`
- godaemon/cmd/agents-managerd-go/wire_lifecycle_poll_external.go:80 `ctx turn`
- godaemon/cmd/agents-managerd-go/wire_lifecycle_poll_fallback.go:61 `ctx bot`
- godaemon/cmd/agents-managerd-go/wire_lifecycle_poll_fallback.go:223 `ctx bot m`
- godaemon/cmd/agents-managerd-go/wire_lifecycle_poll_fallback.go:227 `ctx turn`
- godaemon/cmd/agents-managerd-go/wire_lifecycle_poll_fallback.go:232 `ctx bot`
- godaemon/cmd/agents-managerd-go/wire_lifecycle_poll_fallback.go:239 `ctx bot`
- godaemon/cmd/agents-managerd-go/wire_lifecycle_poll_house.go:23 `ctx turn`
- godaemon/cmd/agents-managerd-go/wire_lifecycle_poll_house.go:27 `ctx bot m`
- godaemon/cmd/agents-managerd-go/wire_lifecycle_poll_house.go:100 `ctx bot m`
- godaemon/cmd/agents-managerd-go/wire_lifecycle_poll_house.go:104 `ctx turn`
- godaemon/cmd/agents-managerd-go/wire_lifecycle_poll_stall.go:77 `ctx bot m`
- godaemon/cmd/agents-managerd-go/wire_lifecycle_poll_stall.go:81 `ctx turn`
- godaemon/cmd/agents-managerd-go/wire_lifecycle_sendrest.go:22 `ctx`
- godaemon/cmd/agents-managerd-go/wire_lifecycle_sendrest.go:22 `kind`
- godaemon/cmd/agents-managerd-go/wire_lifecycle_sendrest.go:22 `payload`
- godaemon/cmd/agents-managerd-go/wire_lifecycle_turn.go:451 `ctx event`
- godaemon/cmd/agents-managerd-go/wire_lifecycle_turnerr.go:113 `ctx bot m`
- godaemon/cmd/agents-managerd-go/wire_lifecycle_turnerr.go:122 `ctx string(bot)`
- godaemon/cmd/agents-managerd-go/wire_livesweep.go:85 `ports.EventEnvelope{Kind: kind, BotID: bot, PayloadJSON: string(body)}`
- godaemon/cmd/agents-managerd-go/wire_projects.go:75 `kind`
- godaemon/cmd/agents-managerd-go/wire_projects.go:75 `payload`
- godaemon/cmd/agents-managerd-go/wire_runners.go:76 `kind`
- godaemon/cmd/agents-managerd-go/wire_runners.go:76 `payload`
- godaemon/cmd/agents-managerd-go/wire_runners_quota.go:230 `id`
- godaemon/internal/lifecycle/live/codexruntime.go:27 `botID string`
- godaemon/internal/lifecycle/live/codexruntime.go:370 `run.BotID`
- godaemon/internal/lifecycle/live/codexruntime.go:434 `run.BotID`
- godaemon/internal/updatewatch/watch.go:493 `run.BotID`
- godaemon/cmd/agents-managerd-go/wire_lifecycle_turnerr.go:122 `string(bot)`
- godaemon/internal/agylive/agylive.go:141 `botID string`
- godaemon/internal/agylive/agylive.go:181 `bot.ID`
- godaemon/internal/agylive/agylive.go:210 `bot.ID`
- godaemon/internal/bgjobsobs/observe.go:40 `run.BotID`
- godaemon/internal/claudelive/observe.go:61 `botID string`
- godaemon/internal/claudelive/observe.go:156 `bot.ID`
- godaemon/internal/codexasync/observe.go:255 `run.BotID`
- godaemon/internal/groklive/groklive.go:40 `botID string`
- godaemon/internal/groklive/groklive.go:87 `bot.ID`
- godaemon/internal/lifecycle/blockedreason/blockedreason.go:125 `run.BotID`
- godaemon/internal/lifecycle/compaction/compaction.go:31 `bot ports.BotID`
- godaemon/internal/lifecycle/compaction/compaction.go:198 `bot.ID`
- godaemon/internal/lifecycle/dangerousrm/dangerousrm.go:37 `bot ports.BotID`
- godaemon/internal/lifecycle/dangerousrm/dangerousrm.go:219 `ports.BotID(run.BotID)`
- godaemon/internal/lifecycle/dangerousrm/dangerousrm.go:273 `ports.BotID(run.BotID)`
- godaemon/internal/lifecycle/hookproc/hookproc.go:368 `ports.BotID(bot)`
- godaemon/internal/lifecycle/livedebt/livedebt.go:38 `bot ports.BotID`
- godaemon/internal/lifecycle/livedebt/livedebt.go:168 `ports.BotID(committed.BotID)`
- godaemon/internal/lifecycle/livedebt/livedebt.go:181 `ports.BotID(run.BotID)`
- godaemon/internal/lifecycle/poller/fallback.go:55 `bot ports.BotID`
- godaemon/cmd/agents-managerd-go/wire_runners_reconcile.go:161 `botID`
- godaemon/internal/lifecycle/prompt/slash.go:76 `bot ports.BotID`
- godaemon/internal/lifecycle/prompt/slash.go:489 `ports.BotID(botID)`
- godaemon/internal/lifecycle/recheck/warnings.go:68 `bot string`
- godaemon/cmd/agents-managerd-go/wire_runners_reconcile.go:161 `bot`
- godaemon/internal/lifecycle/statuslinemodel/statuslinemodel.go:89 `ports.BotID(run.BotID)`
- godaemon/internal/lifecycle/turnclose/turnclose.go:16 `bot ports.BotID`
- godaemon/internal/lifecycle/turnerror/capture.go:22 `bot ports.BotID`
- godaemon/internal/lifecycle/turnerror/capture.go:149 `ports.BotID(botID)`
- godaemon/internal/runners/bgstuck/bgstuck.go:29 `bot ports.BotID`
- godaemon/internal/runners/bgstuck/bgstuck.go:76 `run.BotID`
- godaemon/internal/runners/cliupdate/muse.go:60 `run.BotID`
- godaemon/internal/runners/cliupdate/notices.go:297 `run.BotID`
- godaemon/internal/runners/codexmigration/codexmigration.go:275 `run.BotID`
- godaemon/internal/runners/codexmigration/codexmigration.go:289 `run.BotID`
- godaemon/internal/runners/codexmigration/codexmigration.go:360 `run.BotID`
- godaemon/internal/runners/events/statusdeps.go:38 `bot string`
- godaemon/internal/runners/events/statuspath.go:177 `run.BotID`
- godaemon/internal/runners/paneidentity/sync.go:48 `botID string`
- godaemon/internal/runners/paneidentity/sync.go:223 `bot.ID`
- godaemon/internal/runners/recheck/recheck.go:52 `bot string`
- godaemon/internal/runners/recheck/recheck.go:323 `bot.ID`
- godaemon/internal/runners/reconcile/bulk.go:615 `t.BotID`
- godaemon/internal/runners/reconcile/deps.go:33 `botID string`
- godaemon/internal/runners/reconcile/hostpass.go:122 `botID string`
- godaemon/internal/runners/reconcile/hostpass.go:609 `bot.ID`
- godaemon/internal/apibot/runner/completion.go:44 `turnID string`
- godaemon/internal/apibot/runner/completion.go:171 `key.TurnID`
- godaemon/internal/apibot/runtime/production.go:411 `key.TurnID`
- godaemon/internal/lifecycle/compaction/compaction.go:29 `turn ports.TurnID`
- godaemon/cmd/agents-managerd-go/wire_runners_reconcile.go:470 `closed`
- godaemon/internal/lifecycle/hookproc/agy.go:253 `ports.TurnID(matches[0].id)`
- godaemon/internal/lifecycle/hookproc/complete.go:324 `ports.TurnID(turn.ID)`
- godaemon/internal/lifecycle/hookproc/complete.go:519 `ports.TurnID(turn)`
- godaemon/internal/lifecycle/hookproc/complete.go:850 `ports.TurnID(turn.ID)`
- godaemon/internal/lifecycle/hookproc/complete.go:891 `ports.TurnID(id)`
- godaemon/internal/lifecycle/hookproc/events.go:54 `ports.TurnID(turn)`
- godaemon/internal/lifecycle/hookproc/events.go:168 `ports.TurnID(turn.ID)`
- godaemon/internal/lifecycle/hookproc/events.go:302 `ports.TurnID(turn.ID)`
- godaemon/internal/lifecycle/hookproc/muse_stops.go:242 `ports.TurnID(resultTurn)`
- godaemon/internal/lifecycle/hookproc/submit.go:54 `ports.TurnID(submitted.turn)`
- godaemon/internal/lifecycle/hookproc/submit.go:302 `ports.TurnID(turn.ID)`
- godaemon/internal/lifecycle/lateproof/service.go:25 `turn ports.TurnID`
- godaemon/internal/lifecycle/observewire/transcript.go:31 `turn ports.TurnID`
- godaemon/internal/lifecycle/transcript/host.go:7 `turnID string`
- godaemon/cmd/agents-managerd-go/wire_runners_reconcile.go:470 `turnID`
- godaemon/internal/lifecycle/transcript/settle.go:56 `turn.ID`
- godaemon/internal/lifecycle/owed/owed.go:55 `turn ports.TurnID`
- godaemon/internal/lifecycle/owed/owed.go:356 `e.turn`
- godaemon/internal/lifecycle/poller/external.go:41 `turn ports.TurnID`
- godaemon/cmd/agents-managerd-go/wire_runners_reconcile.go:470 `turn`
- godaemon/internal/lifecycle/poller/fallback.go:52 `turn ports.TurnID`
- godaemon/internal/lifecycle/poller/resend.go:196 `st.turn`
- godaemon/internal/lifecycle/poller/stall.go:49 `turn ports.TurnID`
- godaemon/internal/lifecycle/poller/stall.go:424 `st.turn`
- godaemon/internal/lifecycle/poller/usage_notices.go:22 `turn ports.TurnID`
- godaemon/internal/lifecycle/poller/usage_notices.go:155 `ports.TurnID(turn)`
- godaemon/internal/lifecycle/prompt/slash.go:45 `turn ports.TurnID`
- godaemon/internal/lifecycle/prompt/slash.go:1054 `ports.TurnID(tid)`
- godaemon/internal/lifecycle/queue/flush.go:251 `turn.ID`
- godaemon/internal/lifecycle/queue/flush.go:315 `turn.ID`
- godaemon/internal/lifecycle/queue/service.go:16 `turn ports.TurnID`
- godaemon/internal/lifecycle/sendwire/ext.go:38 `turnID ports.TurnID`
- godaemon/internal/lifecycle/start/service.go:18 `turn ports.TurnID`
- godaemon/cmd/agents-managerd-go/wire_runners_reconcile.go:470 `id`
- godaemon/internal/lifecycle/stop/interrupt.go:411 `t.ID`
- godaemon/internal/lifecycle/stop/interruption.go:381 `p.next.id`
- godaemon/internal/lifecycle/stop/interruption.go:383 `p.turnID`
- godaemon/internal/lifecycle/stop/service.go:24 `turn ports.TurnID`
- godaemon/internal/lifecycle/stuckturns/close.go:73 `turn.ID`
- godaemon/internal/lifecycle/stuckturns/close.go:163 `turn.ID`
- godaemon/internal/lifecycle/stuckturns/service.go:24 `turn ports.TurnID`
- godaemon/internal/lifecycle/unsentdraft/unsentdraft.go:50 `turn ports.TurnID`
- godaemon/internal/lifecycle/unsentdraft/unsentdraft.go:474 `ports.TurnID(turn.ID)`
- godaemon/internal/runners/reconcile/recovery.go:29 `turnID string`
- godaemon/internal/runners/reconcile/recovery.go:195 `turn.ID`
- godaemon/internal/schedules/host.go:22 `turnID string`
- godaemon/internal/schedules/live.go:34 `turn ports.TurnID`
- godaemon/internal/schedules/live.go:135 `ports.TurnID(turnID)`
- godaemon/internal/schedules/runner.go:607 `res.turnID`
- godaemon/cmd/agents-managerd-go/wire_supervisor.go:94 `kind`
- godaemon/cmd/agents-managerd-go/wire_supervisor.go:94 `payload`
- godaemon/cmd/agents-managerd-go/wire_supervisor_boot.go:50 `kind`
- godaemon/cmd/agents-managerd-go/wire_supervisor_boot.go:50 `payload`
- godaemon/cmd/agents-managerd-go/wire_ws.go:83 `&deps.Emitter{Local: func(ctx context.Context, kind string, payload an`
- godaemon/cmd/agents-managerd-go/wire_ws.go:87 `ctx`
- godaemon/cmd/agents-managerd-go/wire_ws.go:87 `kind`
- godaemon/cmd/agents-managerd-go/wire_ws.go:87 `payload`
- godaemon/internal/agylive/agylive.go:181 `bot.ID`
- godaemon/internal/agylive/agylive.go:210 `bot.ID`
- godaemon/cmd/agents-managerd-go/wire_lifecycle_turnerr.go:122 `string(bot)`
- godaemon/internal/agylive/agylive.go:141 `botID string`
- godaemon/internal/agylive/agylive.go:181 `bot.ID`
- godaemon/internal/agylive/agylive.go:210 `bot.ID`
- godaemon/internal/bgjobsobs/observe.go:40 `run.BotID`
- godaemon/internal/claudelive/observe.go:61 `botID string`
- godaemon/internal/claudelive/observe.go:156 `bot.ID`
- godaemon/internal/codexasync/observe.go:255 `run.BotID`
- godaemon/internal/groklive/groklive.go:40 `botID string`
- godaemon/internal/groklive/groklive.go:87 `bot.ID`
- godaemon/internal/lifecycle/blockedreason/blockedreason.go:125 `run.BotID`
- godaemon/internal/lifecycle/compaction/compaction.go:31 `bot ports.BotID`
- godaemon/internal/lifecycle/compaction/compaction.go:198 `bot.ID`
- godaemon/internal/lifecycle/dangerousrm/dangerousrm.go:37 `bot ports.BotID`
- godaemon/internal/lifecycle/dangerousrm/dangerousrm.go:219 `ports.BotID(run.BotID)`
- godaemon/internal/lifecycle/dangerousrm/dangerousrm.go:273 `ports.BotID(run.BotID)`
- godaemon/internal/lifecycle/hookproc/hookproc.go:368 `ports.BotID(bot)`
- godaemon/internal/lifecycle/livedebt/livedebt.go:38 `bot ports.BotID`
- godaemon/internal/lifecycle/livedebt/livedebt.go:168 `ports.BotID(committed.BotID)`
- godaemon/internal/lifecycle/livedebt/livedebt.go:181 `ports.BotID(run.BotID)`
- godaemon/internal/lifecycle/poller/fallback.go:55 `bot ports.BotID`
- godaemon/internal/agylive/store.go:69 `botID`
- godaemon/internal/lifecycle/prompt/slash.go:76 `bot ports.BotID`
- godaemon/internal/lifecycle/prompt/slash.go:489 `ports.BotID(botID)`
- godaemon/internal/lifecycle/recheck/warnings.go:68 `bot string`
- godaemon/internal/agylive/store.go:69 `bot`
- godaemon/internal/lifecycle/statuslinemodel/statuslinemodel.go:89 `ports.BotID(run.BotID)`
- godaemon/internal/lifecycle/turnclose/turnclose.go:16 `bot ports.BotID`
- godaemon/internal/lifecycle/turnerror/capture.go:22 `bot ports.BotID`
- godaemon/internal/lifecycle/turnerror/capture.go:149 `ports.BotID(botID)`
- godaemon/internal/runners/bgstuck/bgstuck.go:29 `bot ports.BotID`
- godaemon/internal/runners/bgstuck/bgstuck.go:76 `run.BotID`
- godaemon/internal/runners/cliupdate/muse.go:60 `run.BotID`
- godaemon/internal/runners/cliupdate/notices.go:297 `run.BotID`
- godaemon/internal/runners/codexmigration/codexmigration.go:275 `run.BotID`
- godaemon/internal/runners/codexmigration/codexmigration.go:289 `run.BotID`
- godaemon/internal/runners/codexmigration/codexmigration.go:360 `run.BotID`
- godaemon/internal/runners/events/statusdeps.go:38 `bot string`
- godaemon/internal/runners/events/statuspath.go:177 `run.BotID`
- godaemon/internal/runners/paneidentity/sync.go:48 `botID string`
- godaemon/internal/runners/paneidentity/sync.go:223 `bot.ID`
- godaemon/internal/runners/recheck/recheck.go:52 `bot string`
- godaemon/internal/runners/recheck/recheck.go:323 `bot.ID`
- godaemon/internal/runners/reconcile/bulk.go:615 `t.BotID`
- godaemon/internal/runners/reconcile/deps.go:33 `botID string`
- godaemon/internal/runners/reconcile/hostpass.go:122 `botID string`
- godaemon/internal/runners/reconcile/hostpass.go:609 `bot.ID`
- godaemon/internal/api/hostcrud/hostcrud.go:383 `ctx`
- godaemon/internal/api/prefs/handlers.go:127 `c.event`
- godaemon/internal/api/prefs/handlers.go:127 `c.payload`
- godaemon/internal/api/prefs/handlers.go:132 ``
- godaemon/internal/api/rewind/handler.go:65 `kind`
- godaemon/internal/api/rewind/handler.go:65 `payload`
- godaemon/internal/apibot/runner/completion.go:169 `key.BotID`
- godaemon/internal/apibot/runner/completion.go:171 `key.TurnID`
- godaemon/internal/apibot/runner/completion.go:575 `key.BotID`
- godaemon/internal/apibot/runner/completion.go:43 `bot string`
- godaemon/internal/apibot/runner/completion.go:169 `key.BotID`
- godaemon/internal/apibot/runner/completion.go:575 `key.BotID`
- godaemon/internal/apibot/runtime/adapters.go:14 `bot ports.BotID`
- godaemon/internal/lifecycle/compaction/compaction.go:28 `bot ports.BotID`
- godaemon/internal/lifecycle/compaction/compaction.go:192 `bot.ID`
- godaemon/internal/lifecycle/hookproc/agy.go:268 `ports.BotID(e.bot.ID)`
- godaemon/internal/lifecycle/hookproc/complete.go:233 `ports.BotID(e.bot.ID)`
- godaemon/internal/lifecycle/hookproc/complete.go:321 `ports.BotID(out.bot)`
- godaemon/internal/apibot/runtime/adapters.go:26 `bot`
- godaemon/internal/lifecycle/hookproc/events.go:608 `ports.BotID(toBot)`
- godaemon/internal/lifecycle/live/relaywatch.go:82 `botID string`
- godaemon/internal/lifecycle/live/relaywatch.go:283 `run.BotID`
- godaemon/internal/lifecycle/live/relaywatch.go:477 `w.BotID`
- godaemon/internal/lifecycle/observewire/transcript.go:30 `bot ports.BotID`
- godaemon/internal/lifecycle/agyinsert/insert.go:53 `bot ports.BotID`
- godaemon/internal/lifecycle/agyinsert/insert.go:588 `ports.BotID(bot)`
- godaemon/internal/lifecycle/agyinsert/insert.go:590 `ports.BotID(bot)`
- godaemon/internal/lifecycle/transcript/host.go:6 `botID string`
- godaemon/internal/lifecycle/transcript/import.go:63 `bot.ID`
- godaemon/internal/lifecycle/owed/owed.go:56 `bot ports.BotID`
- godaemon/internal/lifecycle/poller/external.go:40 `bot ports.BotID`
- godaemon/internal/lifecycle/poller/external.go:136 `run.BotID`
- godaemon/internal/lifecycle/poller/fallback.go:51 `bot ports.BotID`
- godaemon/internal/apibot/runtime/adapters.go:26 `botID`
- godaemon/internal/lifecycle/poller/hookless_capture.go:161 `run.BotID`
- godaemon/internal/lifecycle/poller/hookless_capture.go:173 `run.BotID`
- godaemon/internal/lifecycle/poller/resend.go:195 `st.bot`
- godaemon/internal/lifecycle/poller/stall.go:48 `bot ports.BotID`
- godaemon/internal/lifecycle/poller/stall.go:423 `st.bot`
- godaemon/internal/lifecycle/prompt/slash.go:44 `bot ports.BotID`
- godaemon/internal/lifecycle/prompt/slash.go:393 `ports.BotID(botID)`
- godaemon/internal/lifecycle/queue/revoke.go:117 `revoked.BotID`
- godaemon/internal/lifecycle/queue/service.go:17 `bot ports.BotID`
- godaemon/internal/lifecycle/resumegate/resumegate.go:42 `bot ports.BotID`
- godaemon/internal/lifecycle/resumegate/resumegate.go:157 `ports.BotID(bot.ID)`
- godaemon/internal/lifecycle/sendwire/ext.go:37 `bot ports.BotID`
- godaemon/internal/lifecycle/start/context.go:58 `bot.ID`
- godaemon/internal/lifecycle/start/service.go:17 `bot ports.BotID`
- godaemon/internal/lifecycle/stop/service.go:25 `bot ports.BotID`
- godaemon/internal/lifecycle/stuckturns/close.go:72 `bot.ID`
- godaemon/internal/lifecycle/stuckturns/close.go:161 `bot.ID`
- godaemon/internal/lifecycle/stuckturns/service.go:25 `bot ports.BotID`
- godaemon/internal/lifecycle/turnerror/capture.go:20 `bot ports.BotID`
- godaemon/internal/lifecycle/turnerror/capture.go:142 `ports.BotID(botID)`
- godaemon/internal/lifecycle/unsentdraft/unsentdraft.go:49 `bot ports.BotID`
- godaemon/internal/lifecycle/unsentdraft/unsentdraft.go:473 `ports.BotID(bot.ID)`
- godaemon/internal/apibot/runtime/owner.go:35 `env.Events`
- godaemon/internal/apibot/runtime/owner.go:35 `o.Key`
- godaemon/internal/apibot/runtime/owner.go:35 `settled.Committed`
- godaemon/internal/apibot/runtime/production.go:411 `key.TurnID`
- godaemon/internal/bgjobsobs/observe.go:40 `run.BotID`
- godaemon/internal/claudelive/observe.go:152 `bot.ID`
- godaemon/internal/claudelive/observe.go:156 `bot.ID`
- godaemon/cmd/agents-managerd-go/wire_lifecycle_turnerr.go:122 `string(bot)`
- godaemon/internal/agylive/agylive.go:141 `botID string`
- godaemon/internal/agylive/agylive.go:181 `bot.ID`
- godaemon/internal/agylive/agylive.go:210 `bot.ID`
- godaemon/internal/bgjobsobs/observe.go:40 `run.BotID`
- godaemon/internal/claudelive/observe.go:61 `botID string`
- godaemon/internal/claudelive/observe.go:156 `bot.ID`
- godaemon/internal/codexasync/observe.go:255 `run.BotID`
- godaemon/internal/groklive/groklive.go:40 `botID string`
- godaemon/internal/groklive/groklive.go:87 `bot.ID`
- godaemon/internal/lifecycle/blockedreason/blockedreason.go:125 `run.BotID`
- godaemon/internal/lifecycle/compaction/compaction.go:31 `bot ports.BotID`
- godaemon/internal/lifecycle/compaction/compaction.go:198 `bot.ID`
- godaemon/internal/lifecycle/dangerousrm/dangerousrm.go:37 `bot ports.BotID`
- godaemon/internal/lifecycle/dangerousrm/dangerousrm.go:219 `ports.BotID(run.BotID)`
- godaemon/internal/lifecycle/dangerousrm/dangerousrm.go:273 `ports.BotID(run.BotID)`
- godaemon/internal/lifecycle/hookproc/hookproc.go:368 `ports.BotID(bot)`
- godaemon/internal/lifecycle/livedebt/livedebt.go:38 `bot ports.BotID`
- godaemon/internal/lifecycle/livedebt/livedebt.go:168 `ports.BotID(committed.BotID)`
- godaemon/internal/lifecycle/livedebt/livedebt.go:181 `ports.BotID(run.BotID)`
- godaemon/internal/lifecycle/poller/fallback.go:55 `bot ports.BotID`
- godaemon/internal/claudelive/store.go:97 `botID`
- godaemon/internal/lifecycle/prompt/slash.go:76 `bot ports.BotID`
- godaemon/internal/lifecycle/prompt/slash.go:489 `ports.BotID(botID)`
- godaemon/internal/lifecycle/recheck/warnings.go:68 `bot string`
- godaemon/internal/claudelive/store.go:97 `bot`
- godaemon/internal/lifecycle/statuslinemodel/statuslinemodel.go:89 `ports.BotID(run.BotID)`
- godaemon/internal/lifecycle/turnclose/turnclose.go:16 `bot ports.BotID`
- godaemon/internal/lifecycle/turnerror/capture.go:22 `bot ports.BotID`
- godaemon/internal/lifecycle/turnerror/capture.go:149 `ports.BotID(botID)`
- godaemon/internal/runners/bgstuck/bgstuck.go:29 `bot ports.BotID`
- godaemon/internal/runners/bgstuck/bgstuck.go:76 `run.BotID`
- godaemon/internal/runners/cliupdate/muse.go:60 `run.BotID`
- godaemon/internal/runners/cliupdate/notices.go:297 `run.BotID`
- godaemon/internal/runners/codexmigration/codexmigration.go:275 `run.BotID`
- godaemon/internal/runners/codexmigration/codexmigration.go:289 `run.BotID`
- godaemon/internal/runners/codexmigration/codexmigration.go:360 `run.BotID`
- godaemon/internal/runners/events/statusdeps.go:38 `bot string`
- godaemon/internal/runners/events/statuspath.go:177 `run.BotID`
- godaemon/internal/runners/paneidentity/sync.go:48 `botID string`
- godaemon/internal/runners/paneidentity/sync.go:223 `bot.ID`
- godaemon/internal/runners/recheck/recheck.go:52 `bot string`
- godaemon/internal/runners/recheck/recheck.go:323 `bot.ID`
- godaemon/internal/runners/reconcile/bulk.go:615 `t.BotID`
- godaemon/internal/runners/reconcile/deps.go:33 `botID string`
- godaemon/internal/runners/reconcile/hostpass.go:122 `botID string`
- godaemon/internal/runners/reconcile/hostpass.go:609 `bot.ID`
- godaemon/internal/cmd/hook/hook.go:157 `d`
- godaemon/internal/cmd/hook/hook.go:162 `g.Decision`
- godaemon/internal/cmd/hook/hook.go:179 `out.Reply`
- godaemon/internal/cmd/remotecargo/cli.go:198 `newCallID()`
- godaemon/internal/cmd/remotecargo/flow.go:150 `remote.Host`
- godaemon/internal/cmd/remotecargo/flow.go:150 `l.obs.SharedWaitSec`
- godaemon/internal/cmd/remotecargo/flow.go:150 `l.obs.SlotWaitSec`
- godaemon/internal/codexasync/observe.go:255 `run.BotID`
- godaemon/internal/deploywait/deploywait.go:224 `eventKind`
- godaemon/internal/deploywait/deploywait.go:413 `eventKind`
- godaemon/internal/deploywait/deploywait.go:498 `eventKind`
- godaemon/internal/github/detect.go:365 `ctx map[string]any{}`
- godaemon/internal/github/detect.go:382 `ctx map[string]any{}`
- godaemon/internal/github/issues.go:326 `ctx map[string]any{"project_id": projectID}`
- godaemon/internal/groklive/groklive.go:87 `bot.ID`
- godaemon/cmd/agents-managerd-go/wire_lifecycle_turnerr.go:122 `string(bot)`
- godaemon/internal/agylive/agylive.go:141 `botID string`
- godaemon/internal/agylive/agylive.go:181 `bot.ID`
- godaemon/internal/agylive/agylive.go:210 `bot.ID`
- godaemon/internal/bgjobsobs/observe.go:40 `run.BotID`
- godaemon/internal/claudelive/observe.go:61 `botID string`
- godaemon/internal/claudelive/observe.go:156 `bot.ID`
- godaemon/internal/codexasync/observe.go:255 `run.BotID`
- godaemon/internal/groklive/groklive.go:40 `botID string`
- godaemon/internal/groklive/groklive.go:87 `bot.ID`
- godaemon/internal/lifecycle/blockedreason/blockedreason.go:125 `run.BotID`
- godaemon/internal/lifecycle/compaction/compaction.go:31 `bot ports.BotID`
- godaemon/internal/lifecycle/compaction/compaction.go:198 `bot.ID`
- godaemon/internal/lifecycle/dangerousrm/dangerousrm.go:37 `bot ports.BotID`
- godaemon/internal/lifecycle/dangerousrm/dangerousrm.go:219 `ports.BotID(run.BotID)`
- godaemon/internal/lifecycle/dangerousrm/dangerousrm.go:273 `ports.BotID(run.BotID)`
- godaemon/internal/lifecycle/hookproc/hookproc.go:368 `ports.BotID(bot)`
- godaemon/internal/lifecycle/livedebt/livedebt.go:38 `bot ports.BotID`
- godaemon/internal/lifecycle/livedebt/livedebt.go:168 `ports.BotID(committed.BotID)`
- godaemon/internal/lifecycle/livedebt/livedebt.go:181 `ports.BotID(run.BotID)`
- godaemon/internal/lifecycle/poller/fallback.go:55 `bot ports.BotID`
- godaemon/internal/groklive/store.go:64 `botID`
- godaemon/internal/lifecycle/prompt/slash.go:76 `bot ports.BotID`
- godaemon/internal/lifecycle/prompt/slash.go:489 `ports.BotID(botID)`
- godaemon/internal/lifecycle/recheck/warnings.go:68 `bot string`
- godaemon/internal/groklive/store.go:64 `bot`
- godaemon/internal/lifecycle/statuslinemodel/statuslinemodel.go:89 `ports.BotID(run.BotID)`
- godaemon/internal/lifecycle/turnclose/turnclose.go:16 `bot ports.BotID`
- godaemon/internal/lifecycle/turnerror/capture.go:22 `bot ports.BotID`
- godaemon/internal/lifecycle/turnerror/capture.go:149 `ports.BotID(botID)`
- godaemon/internal/runners/bgstuck/bgstuck.go:29 `bot ports.BotID`
- godaemon/internal/runners/bgstuck/bgstuck.go:76 `run.BotID`
- godaemon/internal/runners/cliupdate/muse.go:60 `run.BotID`
- godaemon/internal/runners/cliupdate/notices.go:297 `run.BotID`
- godaemon/internal/runners/codexmigration/codexmigration.go:275 `run.BotID`
- godaemon/internal/runners/codexmigration/codexmigration.go:289 `run.BotID`
- godaemon/internal/runners/codexmigration/codexmigration.go:360 `run.BotID`
- godaemon/internal/runners/events/statusdeps.go:38 `bot string`
- godaemon/internal/runners/events/statuspath.go:177 `run.BotID`
- godaemon/internal/runners/paneidentity/sync.go:48 `botID string`
- godaemon/internal/runners/paneidentity/sync.go:223 `bot.ID`
- godaemon/internal/runners/recheck/recheck.go:52 `bot string`
- godaemon/internal/runners/recheck/recheck.go:323 `bot.ID`
- godaemon/internal/runners/reconcile/bulk.go:615 `t.BotID`
- godaemon/internal/runners/reconcile/deps.go:33 `botID string`
- godaemon/internal/runners/reconcile/hostpass.go:122 `botID string`
- godaemon/internal/runners/reconcile/hostpass.go:609 `bot.ID`
- godaemon/internal/hostbaseline/service.go:180 `fence`
- godaemon/internal/lifecycle/agyimages/collect.go:223 `mark.BotID`
- godaemon/internal/lifecycle/agyimages/collect.go:223 `msg`
- godaemon/internal/lifecycle/blockedreason/blockedreason.go:125 `run.BotID`
- godaemon/internal/lifecycle/compaction/compaction.go:192 `bot.ID`
- godaemon/internal/lifecycle/compaction/compaction.go:195 `closed`
- godaemon/internal/lifecycle/compaction/compaction.go:198 `bot.ID`
- godaemon/internal/lifecycle/dangerousrm/dangerousrm.go:219 `ctx ports.BotID(run.BotID)`
- godaemon/internal/lifecycle/dangerousrm/dangerousrm.go:273 `ctx ports.BotID(run.BotID)`
- godaemon/internal/lifecycle/hookproc/agy.go:253 `ctx ports.TurnID(matches[0].id)`
- godaemon/internal/lifecycle/hookproc/agy.go:268 `ctx ports.BotID(e.bot.ID) *note`
- godaemon/internal/lifecycle/hookproc/complete.go:233 `ctx ports.BotID(e.bot.ID) *added`
- godaemon/internal/lifecycle/hookproc/complete.go:321 `ctx ports.BotID(out.bot) *out.message`
- godaemon/internal/lifecycle/hookproc/complete.go:324 `ctx ports.TurnID(turn.ID)`
- godaemon/internal/lifecycle/hookproc/complete.go:517 `m`
- godaemon/internal/lifecycle/hookproc/complete.go:519 `ctx ports.TurnID(turn)`
- godaemon/internal/lifecycle/hookproc/complete.go:727 `e.bot.ID`
- godaemon/internal/lifecycle/hookproc/complete.go:848 `bot`
- godaemon/internal/lifecycle/hookproc/complete.go:848 `m`
- godaemon/internal/lifecycle/hookproc/complete.go:850 `ctx ports.TurnID(turn.ID)`
- godaemon/internal/lifecycle/hookproc/complete.go:889 `bot`
- godaemon/internal/lifecycle/hookproc/complete.go:889 `m`
- godaemon/internal/lifecycle/hookproc/complete.go:891 `ctx ports.TurnID(id)`
- godaemon/internal/lifecycle/hookproc/events.go:54 `ctx ports.TurnID(turn)`
- godaemon/internal/lifecycle/hookproc/events.go:168 `ctx ports.TurnID(turn.ID)`
- godaemon/internal/lifecycle/hookproc/events.go:301 `bot`
- godaemon/internal/lifecycle/hookproc/events.go:301 `message`
- godaemon/internal/lifecycle/hookproc/events.go:302 `ctx ports.TurnID(turn.ID)`
- godaemon/internal/lifecycle/hookproc/events.go:391 `e.bot.ID`
- godaemon/internal/lifecycle/hookproc/events.go:457 `e.bot.ID`
- godaemon/internal/lifecycle/hookproc/events.go:490 `e.bot.ID`
- godaemon/internal/lifecycle/hookproc/events.go:608 `ctx ports.BotID(toBot) *message`
- godaemon/internal/lifecycle/hookproc/events.go:698 `e.bot.ID`
- godaemon/internal/lifecycle/hookproc/hookproc.go:368 `ctx ports.BotID(bot)`
- godaemon/internal/lifecycle/hookproc/hookproc.go:475 `e.bot.ID`
- godaemon/internal/lifecycle/hookproc/muse_stops.go:241 `ctx bot *updated`
- godaemon/internal/lifecycle/hookproc/muse_stops.go:242 `ctx ports.TurnID(resultTurn)`
- godaemon/internal/lifecycle/hookproc/submit.go:50 `bot`
- godaemon/internal/lifecycle/hookproc/submit.go:53 `e.bot.ID`
- godaemon/internal/lifecycle/hookproc/submit.go:54 `ctx ports.TurnID(submitted.turn)`
- godaemon/internal/lifecycle/hookproc/submit.go:301 `ctx bot *added`
- godaemon/internal/lifecycle/hookproc/submit.go:302 `ctx ports.TurnID(turn.ID)`
- godaemon/internal/lifecycle/hookproc/submit.go:339 `e.bot.ID`
- godaemon/internal/lifecycle/judge/ask_option_flow.go:285 `AskEvent`
- godaemon/internal/lifecycle/lateproof/watch.go:155 `ctx turn`
- godaemon/internal/lifecycle/lcaux/default_session.go:435 `ports.EventEnvelope{
		Kind:        kind,
		BotID:       botID,
		PayloadJSON: raw,
	}`
- godaemon/internal/lifecycle/live/relaywatch.go:283 `run.BotID`
- godaemon/internal/lifecycle/live/relaywatch.go:283 `m`
- godaemon/internal/lifecycle/live/relaywatch.go:477 `w.BotID`
- godaemon/internal/lifecycle/livedebt/livedebt.go:168 `ctx ports.BotID(committed.BotID)`
- godaemon/internal/lifecycle/livedebt/livedebt.go:181 `ctx ports.BotID(run.BotID)`
- godaemon/internal/lifecycle/messages/messages.go:94 `bot`
- godaemon/internal/lifecycle/messages/messages.go:94 `out`
- godaemon/internal/lifecycle/messages/messages.go:134 `bot`
- godaemon/internal/lifecycle/messages/messages.go:134 `out`
- godaemon/internal/lifecycle/messages/turn.go:58 `ctx turnID`
- godaemon/internal/lifecycle/messages/turn.go:109 `ctx`
- godaemon/internal/lifecycle/observewire/hook.go:118 `ctx bot m`
- godaemon/internal/lifecycle/observewire/hook.go:121 `ctx turn`
- godaemon/internal/lifecycle/observewire/hook.go:132 `ports.EventEnvelope{Kind: event, PayloadJSON: raw}`
- godaemon/internal/lifecycle/agyinsert/insert.go:53 `bot ports.BotID`
- godaemon/internal/lifecycle/agyinsert/insert.go:588 `ports.BotID(bot)`
- godaemon/internal/lifecycle/agyinsert/insert.go:590 `ports.BotID(bot)`
- godaemon/internal/lifecycle/transcript/host.go:6 `botID string`
- godaemon/internal/lifecycle/transcript/import.go:63 `bot.ID`
- godaemon/internal/lifecycle/transcript/host.go:7 `turnID string`
- godaemon/internal/lifecycle/observewire/transcript.go:132 `turnID`
- godaemon/internal/lifecycle/transcript/settle.go:56 `turn.ID`
- godaemon/internal/lifecycle/owed/owed.go:337 `ctx bot *added`
- godaemon/internal/lifecycle/owed/owed.go:356 `e.turn`
- godaemon/internal/lifecycle/poller/external.go:136 `run.BotID`
- godaemon/internal/lifecycle/poller/external.go:136 `m`
- godaemon/internal/lifecycle/poller/external.go:139 `turn`
- godaemon/internal/lifecycle/poller/fallback.go:523 `botID`
- godaemon/internal/lifecycle/poller/fallback.go:523 `m`
- godaemon/internal/lifecycle/poller/fallback.go:527 `turnID`
- godaemon/internal/lifecycle/poller/fallback.go:529 `botID`
- godaemon/internal/lifecycle/poller/fallback.go:544 `turnID`
- godaemon/internal/lifecycle/poller/fallback.go:548 `turnID`
- godaemon/internal/lifecycle/poller/fallback.go:554 `turnID`
- godaemon/internal/lifecycle/poller/hookless_capture.go:161 `run.BotID`
- godaemon/internal/lifecycle/poller/hookless_capture.go:161 `m`
- godaemon/internal/lifecycle/poller/hookless_capture.go:173 `run.BotID`
- godaemon/internal/lifecycle/poller/hookless_capture.go:173 `added`
- godaemon/internal/lifecycle/poller/hookless_capture.go:177 `turn`
- godaemon/internal/lifecycle/poller/progress.go:83 ``
- godaemon/internal/lifecycle/poller/resend.go:195 `st.bot`
- godaemon/internal/lifecycle/poller/resend.go:196 `st.turn`
- godaemon/internal/lifecycle/poller/stall.go:423 `st.bot`
- godaemon/internal/lifecycle/poller/stall.go:424 `st.turn`
- godaemon/internal/lifecycle/poller/usage_notices.go:155 `ctx ports.TurnID(turn)`
- godaemon/internal/lifecycle/prompt/promptstore.go:115 `messageID`
- godaemon/internal/lifecycle/prompt/promptstore.go:115 `msgID`
- godaemon/internal/lifecycle/start/accept.go:41 `messageID string`
- godaemon/internal/schedules/live.go:38 `messageID string`
- godaemon/internal/schedules/host.go:21 `messageID string`
- godaemon/internal/schedules/runner.go:606 `res.msgID`
- godaemon/internal/lifecycle/prompt/promptstore.go:418 `botID`
- godaemon/internal/lifecycle/prompt/promptstore.go:418 `messageID`
- godaemon/internal/lifecycle/prompt/slash.go:393 `out`
- godaemon/internal/lifecycle/prompt/slash.go:489 `ctx ports.BotID(botID)`
- godaemon/internal/lifecycle/prompt/slash.go:1054 `ctx ports.TurnID(tid)`
- godaemon/internal/lifecycle/prompt/suggestion.go:198 `ctx botID`
- godaemon/internal/lifecycle/prompt/suggestion.go:203 `ctx botID`
- godaemon/internal/lifecycle/prompt/suggestion.go:220 `ctx botID`
- godaemon/internal/lifecycle/queue/flush.go:251 `turn.ID`
- godaemon/internal/lifecycle/queue/flush.go:315 `turn.ID`
- godaemon/internal/lifecycle/queue/putback.go:58 `ctx bot *d.gaveUp`
- godaemon/internal/lifecycle/queue/revoke.go:117 `revoked.BotID`
- godaemon/internal/lifecycle/queue/revoke.go:117 `revoked.Message`
- godaemon/internal/lifecycle/queue/revoke.go:118 `ctx turn`
- godaemon/internal/lifecycle/recheck/warnings.go:83 `bot`
- godaemon/internal/lifecycle/resumegate/resumegate.go:157 `ctx ports.BotID(bot.ID) *msg`
- godaemon/internal/lifecycle/runwire/base.go:62 `ports.EventEnvelope{Kind: kind, BotID: bot, PayloadJSON: string(raw)}`
- godaemon/internal/lifecycle/runwire/lateports.go:199 `ctx event`
- godaemon/internal/lifecycle/runwire/start.go:20 `ctx bot m`
- godaemon/internal/lifecycle/runwire/start.go:26 `ctx turn`
- godaemon/internal/lifecycle/sendwire/aux.go:74 `ctx bot m`
- godaemon/internal/lifecycle/sendwire/aux.go:77 `ctx turn`
- godaemon/internal/lifecycle/sendwire/prompt.go:77 `ctx bot msg`
- godaemon/internal/lifecycle/sendwire/prompt.go:85 `ctx turn`
- godaemon/internal/lifecycle/start/accept.go:207 `turnID`
- godaemon/internal/lifecycle/start/context.go:58 `bot.ID`
- godaemon/internal/lifecycle/start/context.go:58 `msg`
- godaemon/internal/lifecycle/start/waiting.go:71 `id`
- godaemon/internal/lifecycle/statuslinemodel/statuslinemodel.go:89 `ctx ports.BotID(run.BotID)`
- godaemon/internal/lifecycle/stop/abandon.go:79 `bot`
- godaemon/internal/lifecycle/stop/abandon.go:79 `note`
- godaemon/internal/lifecycle/stop/abandon.go:81 `ctx turn`
- godaemon/internal/lifecycle/stop/interrupt.go:405 `ctx botID *note`
- godaemon/internal/lifecycle/stop/interrupt.go:411 `t.ID`
- godaemon/internal/lifecycle/stop/interruption.go:375 `m`
- godaemon/internal/lifecycle/stop/interruption.go:381 `p.next.id`
- godaemon/internal/lifecycle/stop/interruption.go:383 `p.turnID`
- godaemon/internal/lifecycle/stop/interruption.go:554 `bot`
- godaemon/internal/lifecycle/stop/interruption.go:555 `ctx turn`
- godaemon/internal/lifecycle/stuckturns/close.go:72 `bot.ID`
- godaemon/internal/lifecycle/stuckturns/close.go:72 `msg`
- godaemon/internal/lifecycle/stuckturns/close.go:73 `turn.ID`
- godaemon/internal/lifecycle/stuckturns/close.go:161 `bot.ID`
- godaemon/internal/lifecycle/stuckturns/close.go:163 `turn.ID`
- godaemon/internal/lifecycle/turnclose/turnclose.go:21 `ctx bot`
- godaemon/internal/lifecycle/turnerror/capture.go:142 `m`
- godaemon/internal/lifecycle/turnerror/capture.go:149 `ctx ports.BotID(botID)`
- godaemon/internal/lifecycle/turnerror/clear.go:28 `ctx bot`
- godaemon/internal/lifecycle/unsentdraft/unsentdraft.go:473 `m`
- godaemon/internal/lifecycle/unsentdraft/unsentdraft.go:474 `ctx ports.TurnID(turn.ID)`
- godaemon/internal/memproc/adapters.go:76 `snap`
- godaemon/internal/memproc/service.go:154 `ctx s.Sample(ctx)`
- godaemon/internal/memproc/service.go:258 `snap`
- godaemon/internal/preview/live.go:186 `ports.EventEnvelope{Kind: kind, PayloadJSON: payload}`
- godaemon/internal/preview/service.go:655 `r`
- godaemon/internal/preview/service.go:724 `r`
- godaemon/internal/preview/service.go:756 `off`
- godaemon/internal/preview/service.go:1078 `updated`
- godaemon/internal/preview/service.go:1185 `ctx updated`
- godaemon/internal/preview/service.go:1199 `off`
- godaemon/internal/promptsuggestion/store.go:106 `run.BotID`
- godaemon/internal/promptsuggestion/store.go:113 `run.BotID`
- godaemon/internal/quota/claude_rules.go:168 `q.Host`
- godaemon/internal/quota/claude_rules.go:168 `key`
- godaemon/internal/quota/claude_rules.go:168 `q`
- godaemon/internal/quota/claude_rules.go:168 `stale`
- godaemon/internal/quota/store.go:259 `key`
- godaemon/internal/quota/store.go:259 `false`
- godaemon/internal/quota/store.go:384 `key`
- godaemon/internal/quota/store.go:384 `out`
- godaemon/internal/quota/store.go:384 `stale`
- godaemon/internal/quota/store.go:415 `key`
- godaemon/internal/quota/store.go:415 `out`
- godaemon/internal/quota/store.go:415 `stale`
- godaemon/internal/quota/store.go:457 `key`
- godaemon/internal/quota/store.go:457 `out`
- godaemon/internal/quota/store.go:457 `stale`
- godaemon/internal/quota/store.go:482 `key`
- godaemon/internal/quota/store.go:482 `out`
- godaemon/internal/quota/store.go:482 `stale`
- godaemon/internal/runners/agyauth/agyauth.go:87 `ctx fence`
- godaemon/internal/runners/bgstuck/bgstuck.go:76 `run.BotID`
- godaemon/internal/runners/cliupdate/muse.go:60 `run.BotID`
- godaemon/internal/runners/cliupdate/notices.go:297 `run.BotID`
- godaemon/internal/runners/codexmigration/codexmigration.go:275 `run.BotID`
- godaemon/internal/runners/codexmigration/codexmigration.go:289 `run.BotID`
- godaemon/internal/runners/codexmigration/codexmigration.go:360 `run.BotID`
- godaemon/internal/runners/events/sessionpause.go:123 `run.BotID`
- godaemon/internal/runners/events/sessionpause.go:147 `run.BotID`
- godaemon/internal/runners/events/statuspath.go:177 `run.BotID`
- godaemon/internal/runners/herdrupgrade/flow.go:100 `kind`
- godaemon/internal/runners/herdrupgrade/flow.go:100 `payload`
- godaemon/internal/runners/paneidentity/sync.go:223 `bot.ID`
- godaemon/internal/runners/quota/agy_poller.go:161 `ctx fence`
- godaemon/internal/runners/quota/agy_poller.go:358 `ctx fence`
- godaemon/internal/runners/quota/agykickstart_run.go:471 `ctx map[string]any{"host": host, "identity": identity, "quota_key": ke`
- godaemon/internal/runners/quota/agykickstart_run.go:477 `ctx map[string]any{"host": host, "identity": identity, "quota_key": ke`
- godaemon/internal/runners/quota/agylogout.go:138 `fence`
- godaemon/internal/runners/quota/claude_probe.go:254 `fence`
- godaemon/internal/runners/quota/claude_probe.go:309 `fence`
- godaemon/internal/runners/quota/claudeexpiry_refresh.go:244 `ctx fence`
- godaemon/internal/runners/recheck/recheck.go:323 `bot.ID`
- godaemon/internal/runners/reconcile/bulk.go:615 `t.BotID`
- godaemon/internal/runners/reconcile/childadopt.go:118 `botID`
- godaemon/internal/runners/reconcile/hostpass.go:609 `bot.ID`
- godaemon/internal/runners/reconcile/recovery.go:195 `turn.ID`
- godaemon/internal/runners/relay/announce.go:186 ``
- godaemon/internal/runners/supapi/assign.go:134 `rt.Emit`
- godaemon/internal/schedules/live.go:135 `ctx ports.TurnID(turnID)`
- godaemon/internal/schedules/runner.go:607 `res.turnID`
- godaemon/internal/shadow/env.go:64 `event.Kind`
- godaemon/internal/shadow/env.go:64 `payload`
- godaemon/internal/shadow/env.go:64 `event.Kind`
- godaemon/internal/shadow/p2driver.go:95 `msg.Kind`
- godaemon/internal/shadow/p2driver.go:95 `msg.Kind`
- godaemon/internal/shadow/p2driver.go:95 `msg.Payload`
- godaemon/internal/shadow/p2driver.go:102 `d.emitSrv.URL`
- godaemon/internal/shadow/p2driver.go:102 `secret`
- godaemon/internal/shadow/p2driver.go:108 `emitter`
- godaemon/internal/shadow/p2driver.go:150 `nil`
- godaemon/internal/supervisor/patrol/assign.go:222 `s.d.Emit`
- godaemon/internal/supervisor/supwire/build.go:158 `cfg.Emit`
- godaemon/internal/supervisor/supwire/build.go:175 `cfg.Emit`
- godaemon/internal/supervisor/supwire/build.go:206 `cfg.Emit`

## 附錄 B：重跑腳本（存成 go_live_events.py）

用法：`python3 go_live_events.py <repo根目錄> [輸出檔]`；不給輸出檔就印到 stdout。只讀原始碼，不建置、不執行被掃描的程式。

```python
import os, re, sys, glob

ROOT = os.path.abspath(sys.argv[1] if len(sys.argv) > 1 else ".")
OUT = sys.argv[2] if len(sys.argv) > 2 else "-"


def files(patterns, exclude):
    seen = []
    for pat in patterns:
        for p in sorted(glob.glob(os.path.join(ROOT, pat), recursive=True)):
            if os.path.isfile(p) and not exclude(p) and p not in seen:
                seen.append(p)
    return seen


def read(p):
    with open(p, encoding="utf-8", errors="replace") as f:
        return f.read()


def rel(p):
    return os.path.relpath(p, ROOT)


def lineno(text, idx):
    return text.count("\n", 0, idx) + 1


def skip_string(text, k):
    q = text[k]
    k += 1
    while k < len(text):
        if text[k] == "\\":
            k += 2
            continue
        if text[k] == q:
            return k + 1
        k += 1
    return k


def call_args(text, open_idx):
    depth, k = 0, open_idx
    while k < len(text):
        c = text[k]
        if c == '"':
            k = skip_string(text, k)
            continue
        if c in "([{":
            depth += 1
        elif c in ")]}":
            depth -= 1
            if depth == 0:
                return text[open_idx + 1:k]
        k += 1
    return text[open_idx + 1:]


def top_level_split(args):
    parts, depth, cur, k = [], 0, [], 0
    while k < len(args):
        c = args[k]
        if c == '"':
            e = skip_string(args, k)
            cur.append(args[k:e])
            k = e
            continue
        if c in "([{":
            depth += 1
        elif c in ")]}":
            depth -= 1
        if c == "," and depth == 0:
            parts.append("".join(cur).strip())
            cur = []
        else:
            cur.append(c)
        k += 1
    tail = "".join(cur).strip()
    if tail:
        parts.append(tail)
    return parts


def keys_in(text):
    return sorted(set(re.findall(r'"([A-Za-z_][A-Za-z0-9_]*)"\s*:', text)))


def strip_rust_tests(text):
    out, i = [], 0
    marker = "#[cfg(test)]"
    while True:
        j = text.find(marker, i)
        if j < 0:
            out.append(text[i:])
            break
        out.append(text[i:j])
        b = text.find("{", j)
        s = text.find(";", j)
        if b < 0 or (0 <= s < b):
            i = j + len(marker)
            continue
        depth, k = 0, b
        while k < len(text):
            if text[k] == "{":
                depth += 1
            elif text[k] == "}":
                depth -= 1
                if depth == 0:
                    break
            k += 1
        i = k + 1
    return "".join(out)


RUST_EXCLUDE = lambda p: bool(re.search(r"(_tests?\.rs$|/tests?/|test)", rel(p)))
GO_EXCLUDE = lambda p: p.endswith("_test.go") or "/testdata/" in p
WEB_EXCLUDE = lambda p: bool(re.search(r"(\.test\.|mock|/__tests__/)", p))

rust_src = {p: strip_rust_tests(read(p)) for p in files(["daemon/src/**/*.rs", "crates/**/*.rs"], RUST_EXCLUDE)}
rust_consts = {}
for _t in rust_src.values():
    for name, val in re.findall(r"const\s+([A-Z_][A-Z0-9_]*)\s*:\s*&(?:'static\s+)?str\s*=\s*\"([^\"]+)\"", _t):
        rust_consts.setdefault(name, val)

go_src = {p: read(p) for p in files(["godaemon/**/*.go"], GO_EXCLUDE) if "/vendor/" not in p}
go_consts = {}
_pkg_lit = {}
_pkg_alias = {}
for _p in go_src:
    _d = os.path.dirname(_p)
    for name, val in re.findall(r'(?<![A-Za-z0-9_.])((?:Event|Kind)\w*)\s*(?:string\s*)?=\s*"([a-z][a-z0-9_]*)"', go_src[_p]):
        _pkg_lit[(_d, name)] = val
    for name, kname in re.findall(r'(?<![A-Za-z0-9_.])((?:Event|Kind)\w*)\s*=\s*(?:eventbus\.)?(Kind\w+)\b', go_src[_p]):
        _pkg_alias[(_d, name)] = kname
_eb_dir = next((os.path.dirname(q) for q in go_src if q.endswith("/eventbus/event.go")), None)
_glob_vals = {}
for (d, name), val in _pkg_lit.items():
    _glob_vals.setdefault(name, set()).add(val)
for (d, name), kname in list(_pkg_alias.items()):
    if _eb_dir and (_eb_dir, kname) in _pkg_lit:
        _pkg_lit[(d, name)] = _pkg_lit[(_eb_dir, kname)]
for name, vals in _glob_vals.items():
    if len(vals) == 1:
        go_consts[name] = next(iter(vals))


def go_const_in(dirpath, name):
    if (dirpath, name) in _pkg_lit:
        return _pkg_lit[(dirpath, name)]
    return go_consts.get(name)


def resolve_arg(a, lang, dirpath=None):
    if a.startswith('"'):
        return a.strip('"'), "literal"
    if lang == "rust" and a in rust_consts:
        return rust_consts[a], "const"
    if lang == "go":
        mm = re.fullmatch(r"(?:[a-z][A-Za-z0-9_]*\.)?((?:Event|Kind)\w*)", a)
        if mm and go_const_in(dirpath or "", mm.group(1)):
            return go_const_in(dirpath or "", mm.group(1)), "const"
        mm = re.search(r"Kind:\s*(?:\"([a-z][a-z0-9_]*)\"|((?:[a-z][A-Za-z0-9_]*\.)?(?:Event|Kind)\w*))", a)
        if mm:
            if mm.group(1):
                return mm.group(1), "literal"
            if go_const_in(dirpath or "", mm.group(2).split(".")[-1]):
                return go_const_in(dirpath or "", mm.group(2).split(".")[-1]), "const"
    return None, None


_CALL_INDEX = {}


def call_index(sources):
    key = id(sources)
    if key in _CALL_INDEX:
        return _CALL_INDEX[key]
    idx = {}
    pat = re.compile(r"([A-Za-z_][A-Za-z0-9_]*)\s*\(")
    for p, t in sources.items():
        for m in pat.finditer(t):
            idx.setdefault(m.group(1), []).append((p, t, m))
    _CALL_INDEX[key] = idx
    return idx


_FN_INDEX = {}


def fn_index(text, lang):
    key = (id(text), lang)
    if key in _FN_INDEX:
        return _FN_INDEX[key]
    if lang == "rust":
        pat = re.compile(r"\bfn\s+([A-Za-z_][A-Za-z0-9_]*)\s*(?:<[^>]*>)?\s*\(")
    else:
        pat = re.compile(r"\bfunc\s+(?:\([^)]*\)\s*)?([A-Za-z_][A-Za-z0-9_]*)\s*(?:\[[^\]]*\])?\s*\(")
    entries = []
    for m in pat.finditer(text):
        names = []
        for pr in top_level_split(call_args(text, m.end() - 1)):
            if not pr:
                continue
            if lang == "rust":
                if ":" not in pr:
                    continue
                head, typ = pr.split(":", 1)
                names.append((head.replace("mut ", "").strip(), typ.strip()))
            else:
                parts = pr.split(None, 1)
                names.append((parts[0], parts[1] if len(parts) > 1 else ""))
        entries.append((m.start(), m.group(1), names))
    _FN_INDEX[key] = entries
    return entries


def enclosing_fn(text, idx, lang):
    import bisect
    entries = fn_index(text, lang)
    pos = bisect.bisect_right([e[0] for e in entries], idx - 1) - 1
    if pos < 0:
        return None, []
    return entries[pos][1], entries[pos][2]


_RES_CACHE = {}


def resolve_expr(text, idx, expr, lang, sources, depth=0):
    owner, names = enclosing_fn(text, idx, lang)
    param = expr.lstrip("&").strip()
    pnames = [n for n, _ in names]
    if owner is None or param not in pnames or depth > 4:
        return [(None, None, None, None, None, "unresolved", expr)]
    k = pnames.index(param)
    if not re.search(r"str|Kind", names[k][1]):
        return []
    key = (owner, k, lang)
    if key in _RES_CACHE:
        return _RES_CACHE[key]
    _RES_CACHE[key] = []
    res = []
    for p, t, m in call_index(sources).get(owner, []):
        if re.search(r"\b(fn|func)\s+(\([^)]*\)\s*)?$", t[max(0, m.start() - 40):m.start()]):
            continue
        args = top_level_split(call_args(t, m.end() - 1))
        if len(args) != len(names) or len(args) <= k:
            continue
        a = args[k]
        kind, how = resolve_arg(a, lang, os.path.dirname(p))
        if kind is not None:
            res.append((rel(p), lineno(t, m.start()), kind, how, keys_in(" ".join(args[k + 1:])), "via " + owner))
        elif re.fullmatch(r"&?[A-Za-z_][A-Za-z0-9_]*", a):
            for r in resolve_expr(t, m.start(), a, lang, sources, depth + 1):
                if r[2] is not None:
                    res.append((r[0], r[1], r[2], r[3], r[4] if r[4] else keys_in(" ".join(args[k + 1:])), r[5] + " <- " + owner))
                else:
                    res.append(r)
        else:
            res.append((rel(p), lineno(t, m.start()), None, None, None, "unresolved", a[:60]))
    seen, uniq = set(), []
    for r in res:
        h = tuple(tuple(x) if isinstance(x, list) else x for x in r)
        if h not in seen:
            seen.add(h)
            uniq.append(r)
    _RES_CACHE[key] = uniq
    return uniq


def scan(sources, lang):
    events, dynamic = {}, []
    if lang == "rust":
        emit_re = re.compile(r"(?<![A-Za-z0-9_])\.?(emit|emit_object)\(")
    else:
        emit_re = re.compile(r"(?<![A-Za-z0-9_])[A-Za-z_]*[Ee]mit[A-Za-z]*\(")
    for p, t in sources.items():
        for m in emit_re.finditer(t):
            before = t[max(0, m.start() - 40):m.start()]
            if re.search(r"\bfn\s+$", before) or re.search(r"\bfunc\s+(\([^)]*\)\s*)?$", before):
                continue
            if "canemit" in m.group(0).lower():
                continue
            args = top_level_split(call_args(t, m.end() - 1))
            if any(re.fullmatch(r"[A-Za-z_]\w*\s+[\w.*\[\]]+", a) for a in args):
                continue
            kind, how, idx = None, None, None
            for i, a in enumerate(args):
                kind, how = resolve_arg(a, lang, os.path.dirname(p))
                if kind is not None:
                    idx = i
                    break
            if kind is not None:
                events.setdefault(kind, []).append((rel(p), lineno(t, m.start()), how, keys_in(" ".join(args[idx + 1:])), ""))
                continue
            cands = [a for a in args if re.fullmatch(r"&?[A-Za-z_][A-Za-z0-9_.]*", a) or "Kind:" in a]
            got, bad = [], []
            for expr in cands:
                for r in resolve_expr(t, m.start(), expr, lang, sources):
                    (bad if r[2] is None else got).append(r)
            if not got:
                if bad:
                    for r in bad:
                        dynamic.append((r[0] or rel(p), r[1] or lineno(t, m.start()), str(r[6])))
                else:
                    dynamic.append((rel(p), lineno(t, m.start()), " ".join(args)[:70]))
                continue
            for r in got:
                events.setdefault(r[2], []).append((r[0], r[1], r[3], r[4] or [], r[5]))
    return events, dynamic


rust_events, rust_dyn = scan(rust_src, "rust")
go_events, go_dyn = scan(go_src, "go")

web_cases = {}
for p in files(["web/src/**/*.ts", "web/src/**/*.tsx"], WEB_EXCLUDE):
    t = read(p)
    start = t.find("export function handleFrame")
    if start < 0:
        continue
    sw = t.find("switch (frame.type)", start)
    if sw < 0:
        continue
    end = t.find("\nexport ", sw)
    body = t[sw:end if end > 0 else len(t)]
    cases = list(re.finditer(r"case\s+'([a-z_]+)'\s*:", body))
    for i, m in enumerate(cases):
        nxt = cases[i + 1].start() if i + 1 < len(cases) else len(body)
        block = body[m.end():nxt]
        fields = sorted(set(re.findall(r"pick\(\s*data\s*,\s*'([A-Za-z_][A-Za-z0-9_]*)'", block)))
        web_cases.setdefault(m.group(1), []).append((rel(p), lineno(t, sw + m.start()), fields))

frame_only = {}
for p in files(["web/src/**/*.ts", "web/src/**/*.tsx"], WEB_EXCLUDE):
    t = read(p)
    for m in re.finditer(r"frame\.type\s*===\s*'([a-z_]+)'", t):
        frame_only.setdefault(m.group(1), set()).add(rel(p))

WIRE_ONLY = {"ping"}
rust_kinds = set(rust_events)
go_kinds = set(go_events)
web_kinds = (set(web_cases) | set(frame_only)) - WIRE_ONLY

buf = []


def out(line=""):
    buf.append(line)


def fmt_sites(sites):
    return "<br>".join(f"{a}:{b}" for a, b, *_ in sites[:4]) + (f" …共{len(sites)}" if len(sites) > 4 else "")


out("# Go 即時事件對照（機器產生）")
out("")
out("重跑：`python3 go_live_events.py <repo根目錄>`")
out("")
out(f"- Rust 送出的事件種類：{len(rust_kinds)}（無法解析的發出處 {len(rust_dyn)}）")
out(f"- Go 送出的事件種類：{len(go_kinds)}（無法解析的發出處 {len(go_dyn)}）")
out(f"- 前端 handleFrame 處理的種類：{len(web_cases)}；另有以 frame.type 比對的：{len(frame_only)}")
out("")
out("## 1. Rust 有、Go 沒有送出的種類")
for k in sorted(rust_kinds - go_kinds):
    s = rust_events[k]
    out(f"- `{k}`（Rust {len(s)} 處，例：{s[0][0]}:{s[0][1]}）")
out("")
out("## 2. Go 有、Rust 沒有的種類")
for k in sorted(go_kinds - rust_kinds):
    s = go_events[k]
    out(f"- `{k}`（Go {len(s)} 處，例：{s[0][0]}:{s[0][1]}）")
out("")
out("## 3. 前端在處理、但 Go 沒送出的種類")
for k in sorted(web_kinds - go_kinds):
    where = sorted(set(w for w, _, _ in web_cases.get(k, []))) or sorted(frame_only.get(k, []))
    src = "Rust 有" if k in rust_kinds else "Rust 也沒有"
    out(f"- `{k}`（{src}；前端：{', '.join(where[:2])}）")
out("")
out("## 4. 兩邊都有、欄位不同的種類")
for k in sorted(rust_kinds & go_kinds):
    rk = set(x for _, _, _, ks, _ in rust_events[k] for x in ks)
    gk = set(x for _, _, _, ks, _ in go_events[k] for x in ks)
    if rk == gk:
        continue
    out(f"- `{k}`：只有 Rust 的欄位 {sorted(rk - gk)}；只有 Go 的欄位 {sorted(gk - rk)}")
out("")
out("## 5. 前端讀的欄位，Go 沒給")
for k in sorted(web_cases):
    if k not in go_kinds:
        continue
    gk = set(x for _, _, _, ks, _ in go_events[k] for x in ks)
    need = set(f for _, _, fs in web_cases[k] for f in fs)
    miss = sorted(need - gk)
    if miss:
        out(f"- `{k}`：前端讀 {miss}；Go 送出的欄位 {sorted(gk)}")
out("")
out("## 6. 逐種類明細")
out("| 種類 | Rust 發出處 | Rust 欄位 | Go 發出處 | Go 欄位 | 前端讀的欄位 |")
out("|---|---|---|---|---|---|")
for k in sorted(rust_kinds | go_kinds | set(web_cases)):
    r = rust_events.get(k, [])
    g = go_events.get(k, [])
    rk = sorted(set(x for _, _, _, ks, _ in r for x in ks))
    gk = sorted(set(x for _, _, _, ks, _ in g for x in ks))
    wf = sorted(set(f for _, _, fs in web_cases.get(k, []) for f in fs))
    out(f"| `{k}` | {fmt_sites(r) or '—'} | {', '.join(rk) or '—'} | {fmt_sites(g) or '—'} | {', '.join(gk) or '—'} | {', '.join(wf) or ('有處理' if k in web_cases or k in frame_only else '—')} |")
out("")
out("## 7. 無法解析的發出處（需人工判斷）")
out("### Rust")
for f, l, e in rust_dyn:
    out(f"- {f}:{l} `{e}`")
out("### Go")
for f, l, e in go_dyn:
    out(f"- {f}:{l} `{e}`")

text = "\n".join(buf) + "\n"
if OUT == "-":
    sys.stdout.write(text)
else:
    with open(OUT, "w", encoding="utf-8") as f:
        f.write(text)
```
