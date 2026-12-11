# go-p3 影子驗收報告（P3-6c）

由 `scripts/go-p3-shadow-report.sh` 產生，重跑會整份覆寫。產生時間 2026-12-11T03:31:21Z（UTC），模式 integration，基底 `origin/main`＝`0afca584bc6344db29e6a516fad60dd3a14e098b`（main `0afca584bc6344db29e6a516fad60dd3a14e098b`）。

## 總覽

| 項目 | 數字 |
| --- | --- |
| pendingPorts 剩餘 | 24 |
| pendingEventInputs 剩餘 | 38 |
| Wiring.Missing() 剩餘（去重） | 0 |
| 未移植計數（Go 符號掃描） | 0 |
| #2544 未移植 Rust 邏輯 | 16/19 列未關 |
| Go 已接手路由 | 56 |
| pending 路由 | 620 |
| 6a 權限矩陣 | scope=skip ws=skip sse=not_run |
| 6b 零差異情境 | 0/0 |
| 6b diff_rate | — |
| 3g supervisor 場景通過 | 6/6 |
| 登記迴圈／knownLoops | 0/55 |
| 復原步驟 | 0 |
| 1 小時壓測 | 不計分（60 分） |
| Gate 2 通過項 | 0/5 |
| P4 風險未解 | 7 |
| 合併衝突分支 | 1 |
| 編譯不過而排除的分支 | 0 |

## Gate 2 門檻

| 門檻 | 狀態 | 說明 |
| --- | --- | --- |
| 1a 權限矩陣：bot_scope_matrix | ⚪ 未量測 | 未執行：需 Rust 測試二進位，產法見 (3) |
| 1b 權限矩陣：WS 0 差異 | ⚪ 未量測 | 未執行：需 Rust 測試二進位，產法見 (3) |
| 1c 權限矩陣：分享 SSE 0 差異 | ⚪ 未量測 | 分享 SSE 仍待接（TestP3SharePortalSSEIsStillPending 通過），SSE 矩陣尚未實測 |
| 2 全套影子回放 DB 終態 0 差異（或已簽核非決定性差異 < 0.5%） | ❌ 未達 | 情境 0：；無 diff_rate（none） |
| 3 1 小時隔離壓測：無 goroutine 洩漏、無死鎖、記憶體穩定 | ❌ 未達 | 壓測 60 分、請求 1294343、基底 f9fa671d1；不計分：origin/go/2526 版本不同（壓測 c8506de73、報告 c8506de7345b）；合流佇列分支 origin/go/2526 沒以同一 SHA 進壓測樹；壓測 JSON 沒有受測程式樹指紋；壓測基底 SHA 不是完整 40 碼：f9fa671d1；壓測整合樹有分支沒合進或 SHA 不完整 |

### 就緒檢核（Gate 2 的前置）

| 項目 | 狀態 | 說明 |
| --- | --- | --- |
| RuntimeSet ports 全接 | ❌ 未達 | 剩 24 |
| events 輸入全接 | ❌ 未達 | 剩 38 |
| 各領域 Wiring.Missing() 清空 | ✅ 通過 | 剩 0 |
| #2544 未移植 Rust 邏輯清空 | ❌ 未達 | 未關 16/19 列（約 66 項），負責單 #2511、#2520、#2525、#2529、#2530、#2531、#2532、#2534、#2535、#2536、#2538、#2539、#2540、#2541、#2542、#2543 |
| P3 路由全由 Go 接手 | ❌ 未達 | Go 56／共 676，pending 620 |
| 3g supervisor 六場景 | ✅ 通過 | 6/6 通過 |
| --shadow-db／--shadow-run 起關 | ✅ 通過 | 迴圈 0/55、復原步驟 0、shutdown 殘留 0、denyPort 呼叫 0 |
| 零核心表寫入（起關） | ✅ 通過 | shadow_source 79 表、變動 0；live 79 表、變動 0 |
| 零核心表寫入（1 小時壓測） | ⚪ 未量測 | 壓測版本與報告樹不符，不採信：origin/go/2526 版本不同（壓測 c8506de73、報告 c8506de7345b）；合流佇列分支 origin/go/2526 沒以同一 SHA 進壓測樹；壓測 JSON 沒有受測程式樹指紋；壓測基底 SHA 不是完整 40 碼：f9fa671d1；壓測整合樹有分支沒合進或 SHA 不完整 |

⚠️ 整合樹缺 1 條分支（origin/go/2528），上表與下文的接線數字不含它們；「通過」可能只是那些分支的缺口沒被量到。

## 合流佇列（issue #2517）

| 分支 | 單號 | 接線 | 狀態 |
| --- | --- | --- | --- |
| origin/go/2517 | #2517 | W0 | in_main |
| origin/go/2526 | #2526 | W8 | next |
| origin/go/2518 | #2518 | W1A | waiting |
| origin/go/2519 | #2519 | W1B | waiting |
| origin/go/2530 | #2530 | W1E | waiting |
| origin/go/2535 | #2535 | W9 | waiting |
| origin/go/2523 | #2523 | W4 | waiting |
| origin/go/2520 | #2520 | W1C | waiting |
| origin/go/2529 | #2529 | W1D | waiting |
| origin/go/2525 | #2525 | W6 | waiting |
| origin/go/2537 | #2537 | - | waiting |
| origin/go/2527 | #2527 | W7 | waiting |
| origin/go/2521 | #2521 | W2 | waiting |
| origin/go/2522 | #2522 | W3 | waiting |
| origin/go/2524 | #2524 | W5 | waiting |

`next` 才合進整合樹；`in_main` 已在 main；`waiting` 排在後面，數字不含。

## 整合樹

| 分支 | commit | 結果 | 衝突檔 |
| --- | --- | --- | --- |
| origin/go/2526 | c8506de7345bb9cf22cab4f10d47ab9c9f6ef01a | merged | — |
| origin/go/2505 | d06c93bf722fda4cadaf7035518cc57b011de37a | merged | — |
| origin/go/2528 | b07f46283c4173bae4aa0b52873ea7c3561977b3 | conflict | docs/GO-DAEMON.md、godaemon/cmd/agents-managerd-go/main.go、godaemon/cmd/agents-managerd-go/wire.go、godaemon/cmd/agents-managerd-go/wire_events.go、godaemon/cmd/agents-managerd-go/wire_ports.go、godaemon/cmd/agents-managerd-go/wire_test.go、godaemon/contract/p3_matrix_linux_test.go、godaemon/contract/p3_matrix_test.go、godaemon/contract/p3_routes_test.go、godaemon/contract/run-p2-contract.sh、reports/go-p3-2505-test-mapping.tsv |

`merged_union`：衝突只在非 Go 檔，以 union 自動解；`conflict`：動到 Go 檔，整條略過；`build_break`：合得進但整合樹編譯不過（基底與 main 語意衝突），第二輪排除。這兩種分支的數字都不在報告內。Go 測試結束碼 0。

整合樹與 supervisor 樹都編譯成功。

## (1) 接線缺口

### pendingPorts（`wire_ports.go`）剩 24

| 負責單 | 數量 | ports |
| --- | --- | --- |
| W1A | 1 | CaptureParser |
| W1C | 1 | Transcripts |
| W1D | 1 | SystemMessages |
| W1E | 2 | TurnClose、TurnControl |
| W2 | 1 | QuotaAccess |
| W3 | 10 | Maintenance、SupervisorTurnOps、SupervisorQuotaOps、JudgeOps、HostProbes、LocalAccountView、IncidentState、BotLamp、ControllerRuntime、CandidateSwitch |
| W6 | 8 | ConfigReader、HostRuntime、RunPaneReader、StyledPaneReader、PaneProbe、KindProbe、DaemonConnection、ConfigProjection |

### pendingEventInputs（`wire_events.go`）剩 38

| 負責單 | 數量 | 輸入 |
| --- | --- | --- |
| #2537 已在 main | 1 | RecoverAfterReconnect |
| W1A #2518 | 8 | Survey、ChildAlerts、CodexMigration、BlockedReasons、CodexQuestions、Exits、DefaultConnected、SyncDefault |
| W1B #2519 | 5 | Nudge、CodexNotice、Prompt、Composer、Queue |
| W1C #2520 | 8 | HookProcessor、StatusProcessor、Receipt、DangerousRm、DangerousBlock、FalseBlocked、ExternalTurns、Transcript |
| W1D #2529 | 5 | TurnChanged、Stall、RemoteDrain、Fallback、WantsReconcile |
| W2 #2521 | 4 | SessionPause、Reconcile、ReconcileAndAutostart、RequestImmediatePass |
| W3 #2522 | 1 | Observers |
| W6 #2525 | 6 | Sessions、Restart、RunSessions、MainSession、MainConnected、RefreshHerdrVersion |

### Wiring.Missing() 剩 0（去重）

無。

### 未移植計數（Go 符號掃描）

Go 原始碼沒有 `*Unported*` 方法或 `Err*Unported` 哨兵；這個數字只代表 Go 端的佔位，Rust 邏輯清冊見下節。

### #2544 未移植 Rust 邏輯清冊

來源 issue #2544；未關 16/19 列（約 66 項）。

| 缺口 | 負責單 | 負責人 | 項數 | 狀態 |
| --- | --- | --- | --- | --- |
| try_fallback、unsent_draft::before_idle_close／read_screen、agy busy hold、stall watchdog、judge key readiness、pending_question、poller 效果（capture_codex_usage_notices、low_priority::observe_screen）、child_alerts::sweep、dismiss_codex_completion、CodexHistoryHost、codex cwd prompt、compacting 以外的 poll 領域 | #2539 | opu-M-clau-13 | 12 | 未關 |
| ask_answers.after_turn_end、background_hook.on_stop、api_error_nudge、turn_error 全套件（含 clear、claude／agy 撞限）、quota 的 try_limit_hit_for_bot／clear_limit_hit_for_bot、adopt_statusline_model、observe_claude_permission_notification、child_runtime::follow、遠端 codex rollout 讀取 | #2540 | fab-M-clau-12 | 9 | 未關 |
| transcript roots（observewire.RootDeps）、compacting／sessionpaused／agy Compactions | #2520 | fab-M-clau-12 | 2 | 未關 |
| login_prompt、login_needed、cacheclock | #2530 | opu-M-clau-15 | 3 | 未關 |
| bot_status 投影、herdr 重連復原 | #2537 | fab-M-clau-11 | 2 | 已關 |
| title poller、update watcher、upstream update、claude session watch | #2538 | fab-M-clau-13 | 4 | 未關 |
| Views（state 檢視）、Relocator、ProjectHooks | #2541 | opu-M-clau-11 | 3 | 未關 |
| relay_auth、bot_requests::intercept、attach::resolve、ensure_relay_member_ready、api_native_start、child_done::parent_lock、origin_request_for、expect_result 建單 | #2542 | opu-M-clau-3 | 8 | 未關 |
| recheck runner 本體、composer warning、agy dialog／images／model unlisted 偵測 | #2543 | opu-M-clau-19 | 3 | 未關 |
| live apply debt、codex-live 迴圈、deferred live、recover_live_apply_debts、resume_gate、supervisor_owned、grok pretrust、dangerous_rm 通知、ledger ingest、agentrelay、ports.HerdrPort 的 agent.prompt、HerdrPaneRead.Revision | 本表下方新單 | fab-M-clau-2 | 12 | 未關 |
| idle sleep wake | #2480（go/2480m） | fab-M-clau-16 | 1 | 已關 |
| schedules.Host 正式實作 | #2535 | opu-M-clau-20 | 1 | 未關 |
| share admin ConnIO、SVG 內嵌 | #2531、#2511 | opu-M-clau-20、opu-M-clau-21 | 2 | 未關 |
| hostauth 只讀快取 home | #2525 | opu-M-clau-9 | 1 | 未關 |
| config 尚無型別的設定段（含 [agy] context_window_tokens） | #2534 | opu-M-clau-6 | 1 | 未關 |
| config projects／bots 型別與投影 | #2510 | fab-M-clau-14 | 1 | 已關 |
| suggestion | #2536 | opu-M-clau-17 | 1 | 未關 |
| expert_cluster、relay_title（已推，待審） | #2532 | opu-M-clau-6 | 2 | 未關 |
| HerdrPaneRead.Truncated、poller.TurnEchoTexts（已在 go/2529） | #2529 | opu-M-clau-13 | 2 | 未關 |

allowedNil：events.project、events.runtime。validate()：無問題。

## (2) 路由

Go 已接手 56／共 676，pending 620（`TestP3PendingListCoversEveryUnportedRoute`）。

| 單號 | 剩餘路由 |
| --- | --- |
| P3-4m #2492 | 119 |
| P3-4n-a #2501 | 111 |
| rust-405 | 103 |
| P3-4n-b #2502 | 87 |
| unassigned | 61 |
| P3-5k #2499 | 28 |
| P3-5b #2481 | 24 |
| P3-5i #2469 | 23 |
| P3-4f #2482 | 20 |
| P3-5d #2493 | 10 |
| P3-5f #2459 | 10 |
| P3-5j #2494 | 10 |
| P3-4i #2486 | 5 |
| P3-4k #2450 | 4 |
| P3-5a #2473 | 2 |
| P3-2o #2447 | 1 |
| go-404 | 1 |
| go-webui | 1 |

## (3) 6a 權限矩陣

來源 integration；scope 矩陣 `skip`、WS 矩陣 `skip`、分享 SSE 矩陣 `not_run`（待接標記 `pass`）。SSE 沒有實測通過前，Gate 2 第 1 項不算 0 差異。

- p3_matrix_linux_test.go:96: AM_P2_RUST_BIN / AM_P2_GO_BIN / AM_P2_DAEMON_DIR unset; see run-p2-contract.sh
- p3_matrix_linux_test.go:232: AM_P2_RUST_BIN / AM_P2_GO_BIN / AM_P2_DAEMON_DIR unset; see run-p2-contract.sh

產法（要排時間跑，會建 Rust 測試二進位）：

1. `git worktree add <臨時目錄> origin/go/2505（2505 進 main 後改用 origin/main）`
2. `cd <臨時目錄> && RUN='TestP3(ScopeMatrix|WebSocketMatrix|SSEMatrix)Agrees|TestP3SharePortalSSEIsStillPending' godaemon/contract/run-p2-contract.sh -json > <log 路徑，放 repo 外>`
3. `AM_P3_MATRIX_LOG=<log 路徑> scripts/go-p3-shadow-report.sh`
4. `run-p2-contract.sh 會 cargo build agents-managerd 的測試二進位（要有 Rust target 的磁碟空間），跑完移除臨時 worktree`

## (4) 6b 影子回放

來源 none（沒有 AM_P3_SHADOW_REPORT，也沒有 AM_P3_SHADOW_BUNDLES：無錄製）；回放 0，差異單位／總單位 0/0，diff_rate 未量測。

整合樹沒有情境表（go/2528）。

`no_bundle`：可回放但無錄製；`pending`：等接線。

## (5) 3g supervisor 六場景

在 `origin/go/2506` 自己的樹跑（結束碼 0）。

| 測試 | 結果 |
| --- | --- |
| TestShadowReplayACompletedTurnSettlesLikeRust | pass |
| TestShadowReplayADispatchIntoAnExhaustedIdentityParksLikeRust | pass |
| TestShadowReplayAParkedAssignmentPastItsTimeIsResentLikeRust | pass |
| TestShadowReplayAnUnackedNotificationIsGivenUpOnceLikeRust | pass |
| TestShadowReplayStaleApprovalsMoveToPatrolLikeRust | pass |
| TestShadowReplayTheConflictFuseAndAPlainDeferMatchRust | pass |

## (6) --shadow-db／--shadow-run 起關

buildCore 成功；start 完成（0 秒）；shutdown 剩 0 個未結束；denyPort 呼叫 0。

登記迴圈 0／knownLoops 55：無。

| knownLoops 負責單 | 數量 |
| --- | --- |
| W1A | 4 |
| W1B | 1 |
| W1C | 1 |
| W1D | 2 |
| W1E | 2 |
| W2 | 21 |
| W3 | 4 |
| W4 | 2 |
| W5 | 4 |
| W6 | 6 |
| W8 | 7 |
| W9 | 1 |

復原步驟 0：無。

## (7) 零核心表寫入

shadow 來源快照與 live 資料目錄 DB，在啟動前與關機後逐表比對 rowcount、max(rowid) 與內容雜湊（逐列序列化後排序取 SHA-256），同大小的更新也會被檢出。私有工作副本是 Go 自己的讀寫副本，不在此列。

- 起關（TestP3ReportSnapshot）：shadow_source 79 表、變動 0；live 79 表、變動 0
- 1 小時壓測（TestP3Soak）：shadow_source 79 表、變動 0；live 79 表、變動 0

## P4 風險清單

| 風險 | 狀態 | 證據 | 負責單 |
| --- | --- | --- | --- |
| 權限矩陣未全量：scope／WS／分享 SSE | 未量測 | 1a 權限矩陣：bot_scope_matrix：未量測；1b 權限矩陣：WS 0 差異：未量測；1c 權限矩陣：分享 SSE 0 差異：未量測 | #2505 |
| 影子回放未達 0 差異、或只量到可回放情境（假綠） | 未解 | 0/0 零差異；pending 0、無錄製 0 | #2528 |
| 壓測結果未綁定受測版本或未過 | 未解 | 壓測 60 分、請求 1294343、基底 f9fa671d1；不計分：origin/go/2526 版本不同（壓測 c8506de73、報告 c8506de7345b）；合流佇列分支 origin/go/2526 沒以同一 SHA 進壓測樹；壓測 JSON 沒有受測程式樹指紋；壓測基底 SHA 不是完整 40 碼：f9fa671d1；壓測整合樹有分支沒合進或 SHA 不完整 | #2546 |
| RuntimeSet 接線缺口 | 未解 | W1A 1、W1C 1、W1D 1、W1E 2、W2 1、W3 10、W6 8 | 各接線單 |
| 未移植 Rust 邏輯（#2544） | 未解 | 未關 16/19 列（約 66 項），負責單 #2511、#2520、#2525、#2529、#2530、#2531、#2532、#2534、#2535、#2536、#2538、#2539、#2540、#2541、#2542、#2543 | #2544 |
| shadow 期間寫入核心表 | 未量測 | shadow_source 79 表、變動 0；live 79 表、變動 0；壓測版本與報告樹不符，不採信：origin/go/2526 版本不同（壓測 c8506de73、報告 c8506de7345b）；合流佇列分支 origin/go/2526 沒以同一 SHA 進壓測樹；壓測 JSON 沒有受測程式樹指紋；壓測基底 SHA 不是完整 40 碼：f9fa671d1；壓測整合樹有分支沒合進或 SHA 不完整 | #2517 |
| 整合樹缺分支，數字不含其缺口 | 未解 | origin/go/2528 | #2517 合流佇列 |
| supervisor 六場景未全過 | 已解 | 6/6 通過 | #2506 |

## (8) 1 小時隔離壓測（Gate 2 第 3 項）

判定：不計分：origin/go/2526 版本不同（壓測 c8506de73、報告 c8506de7345b）；合流佇列分支 origin/go/2526 沒以同一 SHA 進壓測樹；壓測 JSON 沒有受測程式樹指紋；壓測基底 SHA 不是完整 40 碼：f9fa671d1；壓測整合樹有分支沒合進或 SHA 不完整。

受測版本（壓測樹）：基底 `origin/main`＝`f9fa671d1`，程式樹指紋 `未記錄`，錄製來源 `origin/go/2504`，go test 結束碼 0。

| 壓測樹分支 | commit | 結果 |
| --- | --- | --- |
| origin/go/2526 | c8506de73 | merged |
| origin/go/2504 | d75da3e32 | merged |

報告樹：基底 `origin/main`＝`0afca584bc6344db29e6a516fad60dd3a14e098b`，程式樹指紋 `849f2c803a69c6fef3221eeeceb6cfc87d5299b24304d1417e0bf574fc391e4d`。

| 報告樹分支 | commit | 結果 |
| --- | --- | --- |
| origin/go/2526 | c8506de7345bb9cf22cab4f10d47ab9c9f6ef01a | merged |
| origin/go/2505 | d06c93bf722fda4cadaf7035518cc57b011de37a | merged |
| origin/go/2528 | b07f46283c4173bae4aa0b52873ea7c3561977b3 | conflict |

基底須是同一個完整 SHA，且受測程式樹（godaemon 下排除 *_test.go 與 testdata 的所有檔案）指紋相同才計分；任何一邊疊加了帶執行期程式的分支，指紋就不同。

時長 60 分（暖機 5 分不計）；錄製 shadow/hooks，每輪重放 36 個請求、跑了 8884 輪；並發讀取路由 17 條；總請求 1294343（轉給假 Rust 上游 0），狀態碼 503×1294343；關機 0 秒。

| 檢查 | 數值 | 門檻 | 結果 | 規則 |
| --- | --- | --- | --- | --- |
| goroutine 成長 | 0 個 | 50 個 | ✅ | 暖機後最後 10% 樣本中位數 − 最前 10% 中位數 ≤ 50 |
| 關機後殘留 goroutine | 1 個 | 10 個 | ✅ | shutdown 後 goroutine 數 − 啟動前 ≤ 10 |
| RSS 成長 | 0.22 MiB | 41.34 MiB | ✅ | 最後 10% 中位數 − 最前 10% 中位數 ≤ 基準 25% + 32 MiB |
| fd 成長 | -6 個 | 16 個 | ✅ | 最後 10% 最大值 − 最前 10% 最大值 ≤ 16 |
| shadow DB 成長 | 0 MiB | 64 MiB | ✅ | DB＋WAL 最後 10% 中位數 − 最前 10% 中位數 ≤ 64 MiB |
| 請求錯誤 | 0 次 | 0 次 | ✅ | 連線錯誤與 Go 自己回的 5xx（502／503 以外）＝ 0 |
| 卡住（疑似死鎖） | 0 次 | 0 次 | ✅ | 單一請求超過 30 秒沒回 ＝ 0，且關機在 60 秒內結束 |
| 核心表零寫入 | 0 表 | 0 表 | ✅ | shadow 來源快照與 live 資料目錄 DB 逐表 rowcount＋max(rowid)＋內容雜湊，啟動前與關機後相同（量不到算 1） |
| 負載有跑 | 1294343 次 | 1 次 | ✅ | 總請求數 ≥ 1（≥ 判定） |

時間序列（抽樣）：

| 秒 | goroutine | RSS MiB | heap MiB | fd | DB MiB | 請求 | 錯誤 | 卡住 |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 0 | 18 | 31 | 4 | 16 | 2.1 | 0 | 0 | 0 |
| 310 | 24 | 38 | 8 | 20 | 2.1 | 111990 | 0 | 0 |
| 620 | 24 | 38 | 7 | 20 | 2.1 | 221549 | 0 | 0 |
| 930 | 25 | 38 | 8 | 20 | 2.1 | 312163 | 0 | 0 |
| 1240 | 24 | 38 | 7 | 20 | 2.1 | 415294 | 0 | 0 |
| 1550 | 24 | 37 | 7 | 20 | 2.1 | 521796 | 0 | 0 |
| 1860 | 24 | 38 | 7 | 20 | 2.1 | 623570 | 0 | 0 |
| 2170 | 24 | 37 | 7 | 20 | 2.1 | 720804 | 0 | 0 |
| 2480 | 24 | 38 | 6 | 20 | 2.1 | 820847 | 0 | 0 |
| 2790 | 24 | 39 | 7 | 20 | 2.1 | 953458 | 0 | 0 |
| 3100 | 24 | 38 | 8 | 20 | 2.1 | 1080912 | 0 | 0 |
| 3410 | 24 | 38 | 7 | 20 | 2.1 | 1215131 | 0 | 0 |

