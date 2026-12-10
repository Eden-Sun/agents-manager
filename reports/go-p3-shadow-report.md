# go-p3 影子驗收報告（P3-6c）

由 `scripts/go-p3-shadow-report.sh` 產生，重跑會整份覆寫。產生時間 2026-12-10T17:06:22Z（UTC），模式 integration，基底 `origin/main`（main `15b274bf1`）。

## 總覽

| 項目 | 數字 |
| --- | --- |
| pendingPorts 剩餘 | 26 |
| pendingEventInputs 剩餘 | 未量測 |
| Wiring.Missing() 剩餘（去重） | 0 |
| 未移植計數 | 0 |
| Go 已接手路由 | 56 |
| pending 路由 | 620 |
| 6a 權限矩陣 | scope=skip ws=skip |
| 6b 零差異情境 | 0/17 |
| 6b diff_rate | — |
| 3g supervisor 場景通過 | 6/6 |
| 登記迴圈／knownLoops | 0/55 |
| 復原步驟 | 0 |
| soak | 通過（60 分） |
| Gate 2 通過項 | 1/3 |
| 合併衝突分支 | 0 |
| 編譯不過而排除的分支 | 0 |

## Gate 2 門檻

| 門檻 | 狀態 | 說明 |
| --- | --- | --- |
| 1 權限矩陣（bot_scope_matrix＋WS/SSE 0 差異） | ❌ 未達 | 未執行：需 Rust 測試二進位，產法見 (3) |
| 2 全套影子回放 DB 終態 0 差異（或已簽核非決定性差異 < 0.5%） | ❌ 未達 | 情境 17：no_bundle 1、pending 16；無 diff_rate（none） |
| 3 1 小時隔離壓測：無 goroutine 洩漏、無死鎖、記憶體穩定 | ✅ 通過 | 壓測 60 分、請求 1917151、各項門檻都過 |

### 就緒檢核（Gate 2 的前置）

| 項目 | 狀態 | 說明 |
| --- | --- | --- |
| RuntimeSet ports 全接 | ❌ 未達 | 剩 26 |
| events 輸入全接 | ⚪ 未量測 | 整合樹的 wire_events.go 還沒有 pendingEventInputs |
| 各領域 Wiring.Missing() 清空 | ✅ 通過 | 剩 0 |
| P3 路由全由 Go 接手 | ❌ 未達 | Go 56／共 676，pending 620 |
| 3g supervisor 六場景 | ✅ 通過 | 6/6 通過 |
| --shadow-db／--shadow-run 起關 | ✅ 通過 | 迴圈 0/55、復原步驟 0、denyPort 呼叫 0 |

## 合流佇列（issue #2517）

| 分支 | 單號 | 接線 | 狀態 |
| --- | --- | --- | --- |
| origin/go/2517 | #2517 | W0 | next |
| origin/go/2526 | #2526 | W8 | waiting |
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
| origin/go/2517 | 3ec28d7d6 | merged | — |
| origin/go/2505 | 044ae70a1 | merged | — |
| origin/go/2528 | 1cf584091 | merged_union | docs/GO-DAEMON.md |

`merged_union`：衝突只在非 Go 檔，以 union 自動解；`conflict`：動到 Go 檔，整條略過；`build_break`：合得進但整合樹編譯不過（基底與 main 語意衝突），第二輪排除。這兩種分支的數字都不在報告內。Go 測試結束碼 0。

整合樹與 supervisor 樹都編譯成功。

## (1) 接線缺口

### pendingPorts（`wire_ports.go`）剩 26

| 負責單 | 數量 | ports |
| --- | --- | --- |
| W1A | 1 | CaptureParser |
| W1C | 1 | Transcripts |
| W1D | 1 | SystemMessages |
| W1E | 2 | TurnClose、TurnControl |
| W2 | 1 | QuotaAccess |
| W3 | 10 | Maintenance、SupervisorTurnOps、SupervisorQuotaOps、JudgeOps、HostProbes、LocalAccountView、IncidentState、BotLamp、ControllerRuntime、CandidateSwitch |
| W6 | 8 | ConfigReader、HostRuntime、RunPaneReader、StyledPaneReader、PaneProbe、KindProbe、DaemonConnection、ConfigProjection |
| W8 | 2 | EventSink、TurnEvents |

### pendingEventInputs（`wire_events.go`）剩 0

| 負責單 | 數量 | 輸入 |
| --- | --- | --- |

### Wiring.Missing() 剩 0（去重）

無。

### 未移植計數

無。

allowedNil：無。validate()：無問題。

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

產法（要排時間跑，會建 Rust 測試二進位）：

1. `git worktree add <臨時目錄> origin/go/2505（2505 進 main 後改用 origin/main）`
2. `cd <臨時目錄> && RUN='TestP3(ScopeMatrix|WebSocketMatrix)Agrees' godaemon/contract/run-p2-contract.sh -json > <log 路徑，放 repo 外>`
3. `AM_P3_MATRIX_LOG=<log 路徑> scripts/go-p3-shadow-report.sh`
4. `run-p2-contract.sh 會 cargo build agents-managerd 的測試二進位（要有 Rust target 的磁碟空間），跑完移除臨時 worktree`

## (4) 6b 影子回放

來源 none（沒有 AM_P3_SHADOW_REPORT，也沒有 AM_P3_SHADOW_BUNDLES：無錄製）；回放 0，單位 0/0，diff_rate —。

| 情境 | 狀態 | 可回放 | 等待 |
| --- | --- | --- | --- |
| p2-http | no_bundle | 是 | — |
| claude-hooks | pending | 否 | — |
| codex-hooks | pending | 否 | — |
| agy-hooks | pending | 否 | — |
| grok-hooks | pending | 否 | — |
| claude-turn | pending | 否 | W0 #2517、W1A #2518、W1B #2519、W1C #2520、W7 #2527、W8 #2526、rec-gap: 真 CLI 畫面層要隔離環境的真 herdr 與已登入的 CLI 帳號 |
| codex-turn | pending | 否 | W0 #2517、W1A #2518、W1B #2519、W1C #2520、W7 #2527、W8 #2526、rec-gap: 真 CLI 畫面層要隔離環境的真 herdr 與已登入的 CLI 帳號 |
| agy-turn | pending | 否 | W0 #2517、W1A #2518、W1B #2519、W1C #2520、W7 #2527、W8 #2526、rec-gap: 真 CLI 畫面層要隔離環境的真 herdr 與已登入的 CLI 帳號 |
| grok-turn | pending | 否 | W0 #2517、W1A #2518、W1B #2519、W1C #2520、W7 #2527、W8 #2526、rec-gap: 真 CLI 畫面層要隔離環境的真 herdr 與已登入的 CLI 帳號 |
| hookless-fallback | pending | 否 | W0 #2517、W1A #2518、W1B #2519、W1C #2520、W7 #2527、W8 #2526、rec-gap: 真 CLI 畫面層要隔離環境的真 herdr 與已登入的 CLI 帳號 |
| interrupt | pending | 否 | W0 #2517、W1A #2518、W1B #2519、W1C #2520、W7 #2527、W8 #2526、rec-gap: 真 CLI 畫面層要隔離環境的真 herdr 與已登入的 CLI 帳號 |
| compact | pending | 否 | W0 #2517、W1A #2518、W1B #2519、W1C #2520、W7 #2527、W8 #2526、rec-gap: 真 CLI 畫面層要隔離環境的真 herdr 與已登入的 CLI 帳號 |
| keep-warm | pending | 否 | W0 #2517、W1A #2518、W1B #2519、W1C #2520、W7 #2527、W8 #2526、W2 #2521、rec-gap: 真 CLI 畫面層要隔離環境的真 herdr 與已登入的 CLI 帳號 |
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

buildCore 成功；start 完成（0.001 秒）；shutdown 剩 0 個未結束；denyPort 呼叫 0。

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

## (8) 1 小時隔離壓測（Gate 2 第 3 項）

時長 60 分（暖機 5 分不計）；錄製 shadow/hooks，每輪重放 35 個請求、跑了 16410 輪；並發讀取路由 17 條；總請求 1917151（轉給假 Rust 上游 653356），狀態碼 200×1105819、400×78987、403×78989、418×653356；關機 0 秒。

| 檢查 | 數值 | 門檻 | 結果 | 規則 |
| --- | --- | --- | --- | --- |
| goroutine 成長 | 0 個 | 50 個 | ✅ | 暖機後最後 10% 樣本中位數 − 最前 10% 中位數 ≤ 50 |
| 關機後殘留 goroutine | 2 個 | 10 個 | ✅ | shutdown 後 goroutine 數 − 啟動前 ≤ 10 |
| RSS 成長 | 1.16 MiB | 42.47 MiB | ✅ | 最後 10% 中位數 − 最前 10% 中位數 ≤ 基準 25% + 32 MiB |
| fd 成長 | -3 個 | 16 個 | ✅ | 最後 10% 最大值 − 最前 10% 最大值 ≤ 16 |
| shadow DB 成長 | 0 MiB | 64 MiB | ✅ | DB＋WAL 最後 10% 中位數 − 最前 10% 中位數 ≤ 64 MiB |
| 請求錯誤 | 0 次 | 0 次 | ✅ | 連線錯誤與 Go 自己回的 5xx（502／503 以外）＝ 0 |
| 卡住（疑似死鎖） | 0 次 | 0 次 | ✅ | 單一請求超過 30 秒沒回 ＝ 0，且關機在 60 秒內結束 |
| 負載有跑 | 1917151 次 | 1 次 | ✅ | 總請求數 ≥ 1（≥ 判定） |

時間序列（抽樣）：

| 秒 | goroutine | RSS MiB | heap MiB | fd | DB MiB | 請求 | 錯誤 | 卡住 |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 0 | 32 | 33 | 4 | 26 | 2.1 | 9 | 0 | 0 |
| 310 | 31 | 42 | 7 | 33 | 2.1 | 165284 | 0 | 0 |
| 620 | 31 | 42 | 7 | 33 | 2.1 | 329674 | 0 | 0 |
| 930 | 31 | 43 | 7 | 33 | 2.1 | 493523 | 0 | 0 |
| 1240 | 31 | 42 | 8 | 33 | 2.1 | 658087 | 0 | 0 |
| 1550 | 31 | 42 | 8 | 34 | 2.1 | 823024 | 0 | 0 |
| 1860 | 31 | 43 | 8 | 34 | 2.1 | 987743 | 0 | 0 |
| 2170 | 31 | 43 | 8 | 34 | 2.1 | 1152422 | 0 | 0 |
| 2480 | 31 | 43 | 7 | 34 | 2.1 | 1317553 | 0 | 0 |
| 2790 | 31 | 44 | 9 | 34 | 2.1 | 1483740 | 0 | 0 |
| 3100 | 32 | 43 | 8 | 34 | 2.1 | 1651397 | 0 | 0 |
| 3410 | 31 | 43 | 7 | 34 | 2.1 | 1816080 | 0 | 0 |

