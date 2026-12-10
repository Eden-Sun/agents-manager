# go-p3 影子驗收報告（P3-6c）

由 `scripts/go-p3-shadow-report.sh` 產生，重跑會整份覆寫。產生時間 2026-12-10T15:05:28Z（UTC），模式 integration，基底 `origin/main`（main `a52fafb3a`）。

## 總覽

| 項目 | 數字 |
| --- | --- |
| pendingPorts 剩餘 | 21 |
| pendingEventInputs 剩餘 | 41 |
| Wiring.Missing() 剩餘（去重） | 0 |
| 未移植計數 | 0 |
| Go 已接手路由 | 56 |
| pending 路由 | 620 |
| 6a 權限矩陣 | scope=skip ws=skip |
| 6b 零差異情境 | 0/13 |
| 6b diff_rate | — |
| 3g supervisor 場景通過 | 6/6 |
| 登記迴圈／knownLoops | 5/55 |
| 復原步驟 | 4 |
| Gate 2 通過項 | 0/3 |
| 合併衝突分支 | 4 |
| 編譯不過而排除的分支 | 3 |

## Gate 2 門檻

| 門檻 | 狀態 | 說明 |
| --- | --- | --- |
| 1 權限矩陣（bot_scope_matrix＋WS/SSE 0 差異） | ❌ 未達 | 未執行：需 Rust 測試二進位（run-p2-contract.sh RUN=TestP3 -json，結果以 AM_P3_MATRIX_LOG 餵入） |
| 2 全套影子回放 DB 終態 0 差異（或已簽核非決定性差異 < 0.5%） | ❌ 未達 | 情境 13：no_bundle 1、pending 12；無 diff_rate（none） |
| 3 1 小時隔離壓測：無 goroutine 洩漏、無死鎖、記憶體穩定 | ❌ 未達 | 尚無壓測產出（P3-6c 後續段） |

### 就緒檢核（Gate 2 的前置）

| 項目 | 狀態 | 說明 |
| --- | --- | --- |
| RuntimeSet ports 全接 | ❌ 未達 | 剩 21 |
| events 輸入全接 | ❌ 未達 | 剩 41 |
| 各領域 Wiring.Missing() 清空 | ✅ 通過 | 剩 0 |
| P3 路由全由 Go 接手 | ❌ 未達 | Go 56／共 676，pending 620 |
| 3g supervisor 六場景 | ✅ 通過 | 6/6 通過 |
| --shadow-db／--shadow-run 起關 | ✅ 通過 | 迴圈 5/55、復原步驟 4、denyPort 呼叫 0 |

⚠️ 整合樹缺 7 條分支（origin/go/2519、origin/go/2520、origin/go/2521、origin/go/2525、origin/go/2529、origin/go/2535、origin/go/2539），上表與下文的接線數字不含它們；「通過」可能只是那些分支的缺口沒被量到。

## 整合樹

| 分支 | commit | 結果 | 衝突檔 |
| --- | --- | --- | --- |
| origin/go/2517 | eca46e7e3 | merged | — |
| origin/go/2518 | 94959e76b | merged | — |
| origin/go/2519 | 76f83d67c | conflict | docs/GO-DAEMON.md、godaemon/cmd/agents-managerd-go/wire_events.go |
| origin/go/2520 | 61eabe4f7 | conflict | godaemon/cmd/agents-managerd-go/wire_events.go、godaemon/cmd/agents-managerd-go/wire_events_test.go、godaemon/internal/runners/reconcile/childadopt.go、godaemon/internal/runners/reconcile/hostnames.go、godaemon/internal/runners/reconcile/hostpass_guard_test.go |
| origin/go/2521 | 844d80048 | build_break | — |
| origin/go/2523 | 71154bf22 | merged | — |
| origin/go/2525 | c054a6d6a | conflict | docs/GO-DAEMON.md、godaemon/cmd/agents-managerd-go/wire_ports.go |
| origin/go/2526 | c6c6a31bb | merged | — |
| origin/go/2527 | 4b8755fb6 | merged | — |
| origin/go/2528 | 1ab783a2c | merged | — |
| origin/go/2529 | f2cbe7a8e | build_break | — |
| origin/go/2530 | e569096a8 | merged | — |
| origin/go/2535 | 05c401f5c | conflict | docs/GO-DAEMON.md、godaemon/cmd/agents-managerd-go/wire_schedules.go、godaemon/internal/api/schedules/handler.go、godaemon/internal/api/schedules/placeholder_host_test.go |
| origin/go/2538 | defa347a5 | merged | — |
| origin/go/2539 | 2fc21bb6c | build_break | — |
| origin/go/2505 | 044ae70a1 | merged | — |

`merged_union`：衝突只在非 Go 檔，以 union 自動解；`conflict`：動到 Go 檔，整條略過；`build_break`：合得進但整合樹編譯不過（基底與 main 語意衝突），第二輪排除。這兩種分支的數字都不在報告內。Go 測試結束碼 0。

第一輪整合樹的編譯錯誤（觸發排除）：

| 套件 | 錯誤數 | 前幾行 |
| --- | --- | --- |
| internal/runners/reconcile | 2 | internal/runners/reconcile/childadopt.go:578:10: cannot use &p (value of type **int64) as *int64 value in assignment ⏎ internal/runners/reconcile/hostnames.go:135:72: cannot use p.Command (value of type func() string) as string value in argument to strings.Fields |

整合樹與 supervisor 樹都編譯成功。

## (1) 接線缺口

### pendingPorts（`wire_ports.go`）剩 21

| 負責單 | 數量 | ports |
| --- | --- | --- |
| W1C | 1 | Transcripts |
| W1D | 1 | SystemMessages |
| W2 | 1 | QuotaAccess |
| W3 | 10 | Maintenance、SupervisorTurnOps、SupervisorQuotaOps、JudgeOps、HostProbes、LocalAccountView、IncidentState、BotLamp、ControllerRuntime、CandidateSwitch |
| W6 | 8 | ConfigReader、HostRuntime、RunPaneReader、StyledPaneReader、PaneProbe、KindProbe、DaemonConnection、ConfigProjection |

### pendingEventInputs（`wire_events.go`）剩 41

| 負責單 | 數量 | 輸入 |
| --- | --- | --- |
| W1A #2518 | 2 | DefaultIsUp、IdentityConfigDir |
| W1B #2519 | 5 | Nudge、CodexNotice、Prompt、Composer、Queue |
| W1C #2520 | 8 | HookProcessor、StatusProcessor、Receipt、DangerousRm、DangerousBlock、FalseBlocked、ExternalTurns、Transcript |
| W1D #2529 | 6 | TurnChanged、Stall、RemoteDrain、Fallback、WantsReconcile、PollTitles |
| W2 #2521 | 4 | SessionPause、Reconcile、ReconcileAndAutostart、RequestImmediatePass |
| W3 #2522 | 1 | Observers |
| W6 #2525 | 9 | Sessions、Restart、RunSessions、MainSession、MainConnected、RefreshHerdrVersion、Hosts、HostFence、ClaudeIdentities |
| 地基缺口 | 6 | BotStatus、Survey、CodexMigration、BlockedReasons、CodexQuestions、RecoverAfterReconnect |

### Wiring.Missing() 剩 0（去重）

無。

### 未移植計數

無。

allowedNil：events.runtime。validate()：無問題。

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

來源 integration；scope 矩陣 `skip`、WS 矩陣 `skip`。

- p3_matrix_linux_test.go:67: AM_P2_RUST_BIN / AM_P2_GO_BIN / AM_P2_DAEMON_DIR unset; see run-p2-contract.sh
- p3_matrix_linux_test.go:203: AM_P2_RUST_BIN / AM_P2_GO_BIN / AM_P2_DAEMON_DIR unset; see run-p2-contract.sh

## (4) 6b 影子回放

來源 none（沒有 AM_P3_SHADOW_REPORT，也沒有 AM_P3_SHADOW_BUNDLES：無錄製）；回放 0，單位 0/0，diff_rate —。

| 情境 | 狀態 | 可回放 | 等待 |
| --- | --- | --- | --- |
| p2-http | no_bundle | 是 | — |
| claude-turn | pending | 否 | W0 #2517、W1A #2518、W1B #2519、W1C #2520、W7 #2527、W8 #2526 |
| codex-turn | pending | 否 | W0 #2517、W1A #2518、W1B #2519、W1C #2520、W7 #2527、W8 #2526 |
| agy-turn | pending | 否 | W0 #2517、W1A #2518、W1B #2519、W1C #2520、W7 #2527、W8 #2526 |
| grok-turn | pending | 否 | W0 #2517、W1A #2518、W1B #2519、W1C #2520、W7 #2527、W8 #2526 |
| hookless-fallback | pending | 否 | W0 #2517、W1A #2518、W1B #2519、W1C #2520、W7 #2527、W8 #2526 |
| interrupt | pending | 否 | W0 #2517、W1A #2518、W1B #2519、W1C #2520、W7 #2527、W8 #2526 |
| compact | pending | 否 | W0 #2517、W1A #2518、W1B #2519、W1C #2520、W7 #2527、W8 #2526 |
| keep-warm | pending | 否 | W0 #2517、W1A #2518、W1B #2519、W1C #2520、W7 #2527、W8 #2526、W2 #2521 |
| supervisor-tick | pending | 否 | W0 #2517、W1A #2518、W1B #2519、W1C #2520、W7 #2527、W8 #2526、W2 #2521、W3 #2522 |
| apibot-sse-tool-turn | pending | 否 | W0 #2517、W4 #2523、W7 #2527、W8 #2526、rec-gap: golden_record 沒有錄上游 LLM 的請求與 SSE 回應，需新增 trace kind 才能餵 ReplayLLM／APIHTTP |
| share-sse | pending | 否 | W0 #2517、W5 #2524、W8 #2526、rec-gap: Rust 錄製端 chore/2528-recorder-sse（分享入口掛 golden middleware、SSE 逐塊記成 sse_out）尚未合併 |
| schedule-trigger | pending | 否 | W0 #2517、W1A #2518、W1B #2519、W1C #2520、W7 #2527、W8 #2526、P3-5f #2459 |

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

buildCore 成功；start 完成（0.002 秒）；shutdown 剩 0 個未結束；denyPort 呼叫 0。

登記迴圈 5／knownLoops 55：bot-trash-gc（W1A）、keep-warm（W1E）、late-proof-sweep（W1E）、apibot-retention（W4）、apibot-sweeper（W4）。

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

復原步驟 4：20 apibot-startup-barrier、70 keepwarm rearm_windows、110 lateproof recover、140 purge_deleted_bot_dirs。

