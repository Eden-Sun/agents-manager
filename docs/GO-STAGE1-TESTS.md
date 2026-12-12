# go/stage1 階段測試清單

整理自 #2564 的留言與 `go/stage1` 的 commit 訊息（到 b5c080a21）。已有 Go 測試的項目剔除，同義的合併。一列就是一張可以單獨派出去的測試單。

## 怎麼用

- **建議**欄：`ember`＝跨檔、要脈絡，派 `bot:cluster:muse-ember-1.1`；`haiku`＝單一套件、範圍明確，派 `bot:cluster:haiku`。
- **風險**：高＝資料遺失、權限、花錢、重複送件；中＝功能錯或狀態錯，但救得回來；低＝文字、診斷。
- **順序**：0（編不過的先修）→ 1（四組優先）→ 各領域的高 → 中 → 低。
- 路徑縮寫：

| 縮寫 | 路徑 |
|---|---|
| `I/` | `godaemon/internal/` |
| `C/` | `godaemon/cmd/agents-managerd-go/` |
| `D/` | `daemon/src/` |
| `B/` | `crates/am-base/src/` |
| `L/` | `crates/am-lifecycle/src/` |
| `CF/` | `crates/am-config/src/` |
| `SH/` | `crates/am-share/src/share/` |

### 每張單都適用的規則

1. 「對照 Rust」欄有測試名的，把那條 Rust 測試的情境與斷言翻成 Go；只有檔名的，讀該檔原始碼決定預期。Go 測試名用完整英文句子，照套件內既有寫法。
2. 只寫測試。測出產品碼錯誤時不要順手改，也不要把預期改成錯的結果：在回報寫「輸入、實際、Rust 的行為、位置」，由領域負責人派修。
3. 每條測試要改壞產品碼驗一次紅（例如拿掉那個判斷），驗完還原，回報寫改壞哪一行。
4. 不用固定 `sleep`：時鐘、等待、外部呼叫用 `I/ports/portstest` 的替身。真檔案只放 `t.TempDir()`，不碰家目錄、正式 DB、正式 herdr 與外部網路。
5. `C/` 的測試用 `shadowCore(t, nil)`（`C/wire_test.go`）建 core；`I/api/core` 的測試用 `harness_test.go`。
6. 只跑自己的套件：`cd godaemon && go test -race ./<套件>`，推之前 `go vet ./<套件>`。
7. 讀 Rust 原始檔當對照的 Go 測試，要在 `scripts/ci-rules.tsv` 補對照列。
8. 「刻意不同」的項目（第 10 節）照 Go 現況寫，不要改成 Rust 的行為。

## 0. 測試檔編不過，先修

`go vet ./...` 在 fb050836e 只剩這 4 個套件。vet 每個套件只報第一個錯，修完要再跑一次。

| 編號 | 領域 | 要做什麼 | 位置 | 風險 | 建議 |
|---|---|---|---|---|---|
| F-1 | misc | `t.Cleanup(Reset)` 的 `Reset` 現在要收 `*Assembled`，改成 `t.Cleanup(func() { Reset(a) })` 並傳測試自己裝的那一份 | `I/api/preview/handler_test.go:74` | 中 | haiku |
| F-2 | misc | `apipreview.Assemble` 已不存在，改用 `I/api/preview/handler.go` 現行的組裝函式；測試斷言不變 | `I/hosts/mgr/preview_e2e_test.go:138` | 中 | ember |
| F-3 | misc | `PID` 改成 `*int64`，測試傳指標 | `I/runners/reconcile/hostpass_adopt_test.go:29` | 低 | haiku |
| F-4 | misc | `fileName` 已不存在，改用 `I/resetsnooze` 現行的檔名來源 | `I/resetsnooze/resetsnooze_test.go:114` | 低 | haiku |
| F-5 | 共用 | F-1～F-4 修完後跑一次 `cd godaemon && go test -race ./...`，把紅的逐條分成「舊期望過時」（併入第 9 節）與「真的壞了」（回報領域），交一份清單，不改碼 | `godaemon/` | 高 | ember |

## 1. 優先：W7、promote、換身份搬對話檔、bot prompt

### 1.1 W7：`api/core` 的組裝（#2527，從未完整審過）

`wireAPI` 把各領域的實作塞進 `apicore.Runtime`。缺依賴時要在寫 DB 或送鍵之前拒絕，這一塊錯了會寫一半或繞過守門。既有測試：`C/wire_api_core_test.go`、`C/wire_api_routes_test.go`。

| 編號 | 要測什麼 | Go 位置 | 對照 Rust | 風險 | 建議 |
|---|---|---|---|---|---|
| W7-1 | 逐欄檢查 `c.api.runtime`：每個介面欄位都不是 nil；config-writer 合入後允許清單應為空。用 reflect 走訪含內嵌 struct，日後新增欄位沒接要紅 | `C/wire_api.go`、`C/wire_dom_bots.go`、`I/api/core` 的 `Runtime` | `D/api.rs` | 高 | ember |
| W7-2 | 寫入路由缺依賴：stop、withdraw、abandon、prompt、draft、送鍵、compact、login、low-priority 各抽掉一個依賴，回 503 `not_wired`，且 `turns`／`messages` 列數不變、`ReplayHerdr` 沒有收到任何送鍵 | `C/wire_api.go`、`C/wire_api_botstart.go`、`I/api/core/runs_stop.go` | `D/api.rs` | 高 | ember |
| W7-3 | start／restart：`apiBotStartGate` 逐項抽掉依賴都要擋，擋下時沒有新的 `runs` 列、沒有開 pane；全部接齊時放行 | `C/wire_api_lifecycle.go` | `L/lifecycle/start.rs` | 高 | ember |
| W7-4 | 單一實例：`c.lcTurn` 的 keep-warm、`c.lcPoll.judge`、`c.bgCounts`、`c.run.quotaStore`、`c.pending.codexAsync`，與 api runtime、observe、supervisor 拿到的是同一個指標。每一項各一條 | `C/wire_api.go`、`C/wire_lifecycle_turn.go`、`C/wire_supervisor_judge.go` | — | 高 | ember |
| W7-5 | 經 `detach.go` 的四件工作（刪 bot、刪專案、start、restart）：呼叫端取消後工作仍做完；工作 panic 時呼叫端拿到 502 `upstream`，行程不結束；先回覆與先完成兩種順序都不漏 goroutine | `I/api/core/detach.go` | `D/api/delete_bot_tests.rs` | 高 | ember |
| W7-6 | `/api/state`：補齊全部來源回 200；抽掉任一個回 503，`what` 等於缺的那個名字；bot 身分的檢視同樣 | `C/wire_api_state.go` | `D/api/state_query_count_tests.rs` | 中 | ember |
| W7-7 | `/api/state` 的值來自 core 那一顆：`wireAPI` 之後才指派的 quota、restart batch、herdr updates、deploy_wait 也要反映在下一次讀取 | `C/wire_api_state.go` | `D/state_limit_hit_tests.rs` | 中 | ember |
| W7-8 | statusline 在 `events.runtime` 建好前後各送一次：建好前記 warn 丟棄，建好後進同一顆 runtime，不重複 | `C/wire_api.go` 的 `apiHookSink` | `D/runners/hookrecv.rs` | 中 | haiku |
| W7-9 | `AgentsFresh`：`ConfigReader` 讀檔失敗時，引用回覆回錯，不退回預設時區；時區名解析失敗才用 Asia/Taipei | `C/wire_api.go` 的 `apiAgents`、`I/api/core` | `D/api/reply_quote_route_tests.rs` | 低 | haiku |
| W7-10 | recheck：bot 不存在先回 404 再看依賴；判成 idle 後真的送出佇列一次；送達依賴缺時 503 且沒有寫 `turns`；同一顆 bot 同時兩個請求只判一次 | `C/wire_api_recheck.go`、`I/runners/recheck/recheck.go` | `D/api/recheck_status_tests.rs` 25 條 | 高 | ember |
| W7-11 | 建議句接受與輸入框警示：接受時送的是目前那一則，run 換掉後要拒絕；結束的 run 的記錄會被清掉 | `C/wire_api_suggest.go`、`C/wire_lifecycle_finish.go` | `D/runners/prompt_suggestion.rs` | 中 | ember |
| W7-12 | `/api/session` 與 `/api/healthz`：六個機器憑證 header 各自 403；遠端位址、偽造的 gateway header、沒經過 `access.Guard` 的請求都拿不到 token；token 或 port 缺時 503；DB 池佔滿時 2 秒內回 503 | `I/api/core/session.go` | `D/api/session_principal_tests.rs`、`D/api/healthz_tests.rs` | 高 | ember |
| W7-13 | api-usage／api-timeline：bot 與 child 身分被拒（把規則改成開放要紅）；`denom` 為 0 不除零；50 筆上限；`iterations` 只有一項；設定讀不到回 502；`stuck` 有值、沒值各一條 | `I/api/core/api_usage.go`、`I/apibot/turncost/`、`C/wire_api_usage.go` | `D/api_bot_turn_cost.rs` | 中 | haiku |

### 1.2 promote：子 agent 升級成頂層 bot（#2515）

本體的流程與各段回收已有測試（`I/runners/promote/*_test.go`、`I/runners/reconcile/promoteintents_test.go`）。沒測的是組裝、關機與權限，從未實際執行過。

| 編號 | 要測什麼 | Go 位置 | 對照 Rust | 風險 | 建議 |
|---|---|---|---|---|---|
| PR-1 | 用真 SQLite 的 shadow core 走完整流程：child 停掉、新 bot 進 config 與 DB、舊 child 退休、intent 完成、`bot_changed` 兩次與 `project_changed` 一次 | `C/wire_hosts_promote.go` 的 `promoteDeps` | `D/promote.rs`：`a_child_becomes_a_top_level_bot_on_the_same_session` | 高 | ember |
| PR-2 | 關機打斷（`Halting` 回 true）：checkpoint 失敗、停止失敗、建立失敗、啟動失敗、退休失敗五處都不回收複本、不放棄 intent；`Halting` 為 false 時照常回收 | `I/runners/promote/service.go` 的 `leaveToRecovery` | Go 獨有，見第 10 節 | 高 | ember |
| PR-3 | 請求中斷：child 停掉之後取消呼叫端 context，promote 仍跑完；工作 panic 時回 502 且 intent 留著 | `C/wire_hosts_promote.go` 的 `trackedPromoter`、`I/api/cclass/promote.go` | `D/promote.rs`：`a_promote_whose_handler_is_dropped_after_the_child_is_stopped_still_finishes` | 高 | ember |
| PR-4 | 權限與前置：bot、child、service 憑證都不能 promote；已移交專案在複製任何檔之前回 409 `handed_off`；查移交狀態時 DB 出錯要拒絕 | `I/api/cclass/promote.go` | `D/promote.rs`：`a_bot_token_cannot_promote_a_child`、`a_promote_in_a_handed_off_project_is_refused_before_anything_is_copied_or_written` | 高 | haiku |
| PR-5 | 寫檔守門：`Allow` 沒接或拒絕時，`destDir` 不建立、不寫 intent；開機補完的 `FinalizeStagedTranscript` 與 `RemoveCreated` 遇到不允許的路徑也不動檔案。影子模式只准影子目錄內，含目的地是指到外面的 symlink | `I/runners/promote/service.go`、`I/runners/promote/live_unix.go`、`C/wire_hosts_promote.go` | — | 高 | ember |
| PR-6 | 找 session：同一個 pane 多個 pid 指到同一 session 算一個、指到不同 session 拒絕；pid ≤ 0、讀不到環境變數的略過；`sessions/<pid>.json` 內 pid 不符不採用 | `I/runners/promote/live_unix.go`、`I/runners/promote/transcript_unix.go` | `D/promote.rs` 的 locate 段 | 高 | haiku |
| PR-7 | herdr 回 `pane_not_found` 是 pane 不見的拒絕；其他 RPC 錯、沒有連線是 502；run 沒有 `pane_id` 時不呼叫 herdr | `C/wire_hosts_promote.go` 的 `paneProcesses` | `D/promote.rs`：`a_child_whose_pane_is_gone_is_refused_not_an_upstream_error`、`other_herdr_failures_on_process_info_stay_upstream` | 中 | haiku |
| PR-8 | 開機補完只在 `ModeLive` 執行：replay 模式下 `recoverPromoteIntents` 不碰任何 intent 列 | `C/wire_hosts_promote.go` | `D/promote_intents.rs` | 高 | haiku |
| PR-9 | 建立時身份剛好被刪：`identityStillExists` 失敗就不寫 config；與刪身份同時進行時，兩邊其中一邊必須看到對方 | `C/wire_hosts_promote.go`、`I/identityfence` | `D/api/delete_identity_tests.rs`：`a_bot_created_while_its_identity_is_deleted_is_refused` | 中 | ember |

### 1.3 換身份搬對話檔（#2490 L9）

`I/transcriptstage` 沒有任何測試，會寫使用者的 `projects/<cwd>/<id>.jsonl`。

| 編號 | 要測什麼 | Go 位置 | 對照 Rust | 風險 | 建議 |
|---|---|---|---|---|---|
| TS-1 | `StageFile` 的四種結果：目的地不存在→複製；內容相同或同一個 inode→`Unchanged`；目的地較長且以來源開頭→`KeptLongerDestination` 不覆蓋；來源較長且以目的地開頭→換成來源、不留舊檔；內容分歧→舊檔改名 `.replaced-…` 留在旁邊，`SetAside` 指到它。每種都比對最後的檔案內容與目錄清單，不可留下 `.stage-*` | `I/transcriptstage/stage_unix.go` | `D/lifecycle_tests/transcript_stage.rs` | 高 | haiku |
| TS-2 | 拒絕：來源或目的地是 hard link；`projects` 是 symlink；來源 cwd 目錄是 symlink；目的地 cwd 目錄是 symlink（指到的目錄不可多出檔案）；路徑含 `..`；副檔名不是 `.jsonl` | `I/transcriptstage/stage_unix.go`、`I/fsbound` | 同檔：`hard_linked_sources_and_destinations_are_rejected`、`a_projects_root_symlink_is_not_a_transcript_source`、`a_source_cwd_symlink_is_not_followed`、`a_destination_cwd_symlink_is_rejected_without_writing_through_it` | 高 | haiku |
| TS-3 | 中途失敗的還原：複製失敗時原檔不動、暫存檔刪掉；就位撞名（別人先建好）時採用對方那份並清掉自己的暫存與備份；就位因其他錯誤失敗時備份搬回原名 | `I/transcriptstage/stage_unix.go`、`I/fsbound/write.go` | 同檔：`concurrent_first_stagers_both_accept_the_winning_copy` | 高 | ember |
| TS-4 | 目錄權限：建立缺少的 `projects/<cwd>` 為 0700、檔案 0600；既有目錄的權限不改 | `I/transcriptstage/stage_unix.go` | 同檔：`staging_creates_a_missing_identity_root_privately` | 中 | haiku |
| TS-5 | `CopyDirPrivate`：附屬目錄內的 symlink 不複製、也不跟過去；目的地已有的檔不覆蓋；失敗時主對話檔仍算成功、只記 warn | `I/transcriptstage/stage_unix.go`、`I/transcriptstage/identity.go` | `L/lifecycle/transcript_stage.rs` | 中 | haiku |
| TS-6 | `SwitchIdentity`：新舊 `projects` 是同一個真實目錄（含 symlink 別名）回空字串、不複製；來源不存在、`Allow` 沒接或拒絕、複製失敗都回 `transcript_missing`，不建立目錄 | `I/transcriptstage/identity.go`、`I/lifecycle/runwire/startdeps_transcripts.go` | `L/lifecycle/transcript_stage.rs` | 高 | haiku |
| TS-7 | 端到端：bot 從身份 A 換到 B 再啟動，接回同一個 session；換之前排隊的派工重啟後只送一次；暫停派工遇到讀不到的額度紀錄不放行 | `I/lifecycle/start`、`I/lifecycle/runwire/startdeps_transcripts.go`、`I/lifecycle/queue` | `D/lifecycle_tests/identity_switch_tests.rs` 9 條 | 高 | ember |
| TS-8 | `RewindAnchor`：錨點在影子目錄外不寫；查不到、讀不到、`Allow` 沒接時只記 warn，啟動照常 | `I/lifecycle/runwire/startdeps_transcripts.go` | `B/rewind/anchor.daemon-tests-tests.rs` | 中 | haiku |
| TS-9 | 換憑證（`credential/rotate`）：換 token 與 restart intent 在同一個交易；重啟失敗、重試、intent 讀不到時舊憑證都不可復活；child 正在開或還有 pane 時拒絕；回應、log、事件搜不到憑證字串 | `I/api/botops/rotate.go` | `D/child_credentials.rs`、`D/bot_scope_matrix.rs`（`credential/rotate`） | 高 | ember |

### 1.4 bot prompt：bot 送給 bot 的派工（#2542）

路由本身的判斷已有測試（`I/api/core/messages_prompt_bot_test.go`、`relay_member_test.go`）。`C/wire_api_botprompt.go` 的組裝沒有。

| 編號 | 要測什麼 | Go 位置 | 對照 Rust | 風險 | 建議 |
|---|---|---|---|---|---|
| BP-1 | 七個 port 逐一抽掉（含具型別的 nil、`RouteGap` 不為空）：整個請求原樣轉上游、body 與 header 完整、`relay_requests`／`turns`／`messages` 零列、沒送鍵。用 shadow core 的真組裝 | `C/wire_api_botprompt.go`、`I/api/core/messages_prompt_bot.go` 的 `botPromptGap` | `D/api/prompt_route_tests.rs` | 高 | ember |
| BP-2 | 重送：同一個 `client_request_id` 在「已派」「已通知」「已換新對話」「目標已改派」四種狀態重送，都回原本那一筆，不多送一次、不多一列 | `I/api/core/messages_prompt_bot.go` 的 `expectResult`、`I/relay/expectreq` | `D/api/relay_result_api_tests.rs`：`replay_notified_request_after_new_conversation_does_not_deliver_again`、`retrying_a_cluster_request_after_it_moved_returns_the_original` | 高 | ember |
| BP-3 | 兩個請求同時用同一個 id：只有一筆進佇列；清掃同時在跑時不會把終態改回去 | `I/relay/expectreq/expectreq.go` | 同檔：`first_request_holds_lock_during_sweep_and_respects_terminal_state` | 高 | ember |
| BP-4 | API bot 的額度：總額到上限時不啟動、不送、請求標 failed 並帶上限與已花金額；設定檔不存在、空白、壞掉都拒絕（502，Rust 沒有這條），且拒絕時請求狀態不會卡在 pending | `C/wire_apibot_ports.go`、`I/api/core/messages_prompt_bot.go` 的 `deliverAPI` | `D/api/claude_api_advisor_relay_tests.rs`：`claude_api_advisor_total_cap_error_fails_relay_request` | 高 | ember |
| BP-5 | API bot 恢復前（啟動閘未開）送件：不送出、留 pending；閘開後背景對帳只送一次 | `C/wire_apibot_ports.go`、`I/runners/relay` | 同檔：`claude_api_advisor_busy_queues_and_reconciles_when_idle`；`D/api_bot/startup_gate_tests.rs` | 高 | ember |
| BP-6 | 憑證：壞 token、空 token、只有 id 沒有 token 都不可降級成使用者；`relay_from` 與憑證不符時零寫入 | `I/relayauth/relayauth.go`、`I/api/core/messages_prompt_bot.go` | `D/api/relay_from_auth_tests.rs` 10 條（剔除已翻的） | 高 | haiku |
| BP-7 | 代為啟動停著的成員：等 25 秒到期不會再啟動第二次；呼叫端斷線後啟動照跑；啟動時 panic 回 `member_start_failed`、行程不結束；關機時等待迴圈結束、還沒開始的不啟動；失敗訊息是 `Ok(Ok(Err("…")))` 那一層 | `I/api/core/relay_member.go` 的 `startAndWait`、`C/wire_api_botprompt.go` | `D/api/relay_autostart_tests.rs` | 中 | haiku |
| BP-8 | 使用者帶 `relay_from` 給 API 類 bot：母子模式與專家模式的專案各一條，錯誤碼照 `APIBotConsultable` | `I/api/core/messages_prompt_bot.go` 的 `apiAdvisor` | 同檔：`parent_child_top_level_bots_can_consult_an_api_bot` | 中 | haiku |

## 2. life：生命週期

| 編號 | 要測什麼 | Go 位置 | 對照 Rust | 風險 | 建議 |
|---|---|---|---|---|---|
| L-1 | 卡住的送達重送：同一則不可送兩次。額度認領只成功一次；畫面、草稿、run 世代、回合狀態任一不符就不送；重送後證明不了時由 late proof 接手 | `I/lifecycle/poller/resend.go`、`I/lifecycle/poller/stall.go`、`C/wire_lifecycle_poll_stall.go` | `L/lifecycle/unsent_draft_tests.rs`、`D/lifecycle_tests/delivery.rs` | 高 | ember |
| L-2 | 補 Enter：框裡是使用者自己打的字、字尾被改過、讀畫面後內容又變，三種都不送 Enter；讀到被截斷的畫面當成讀取失敗續等 | `I/lifecycle/poller/stall.go`、`I/lifecycle/live/relaywatch.go` | `D/lifecycle_tests/relay_watch.rs`：`what_the_user_typed_is_never_submitted`、`nr1913_zero_revision_nudge_rechecks_screen_and_run_before_enter` | 高 | ember |
| L-3 | keep-warm 走到鎖內送出：計時到期與使用者送件同時發生只送一個；keep-warm 那一則不可送兩次；late proof 的綁定與欠單只有一個擁有者 | `C/wire_lifecycle_turn.go`、`I/lifecycle/sendwire`、`I/lifecycle/lateproof` | `B/primary_keep_warm.daemon-tests-tests.rs` | 高 | ember |
| L-4 | 盯梢的組裝：開機與主機重連都會重掛，連續重連兩次同一回合只有一條；重啟後 90 秒內續算原期限，超過的只補 Enter、不判失敗；關機會收掉 | `C/wire_lifecycle_relaywatch.go`（核心 `I/lifecycle/live/relaywatch.go` 已測） | `D/lifecycle_tests/relay_watch.rs`：`rearming_a_host_twice_does_not_double_watch_a_turn` | 高 | ember |
| L-5 | 恢復中的 bot 送不出：resume gate 擋住時直接送的回拒絕、排隊的留著；確認後佇列只放行一次；過期時寫 `unverified` 失敗仍放行；`started_at` 解析不了視為過期 | `I/lifecycle/resumegate/resumegate.go`、`C/wire_lifecycle_sendrest.go` | `D/lifecycle_tests/resume_gate.rs`：`a_queued_prompt_waits_until_the_resumed_session_is_confirmed` 起 8 條 | 高 | ember |
| L-6 | hook 端持 bot 鎖呼叫停止服務的 `*Locked` 入口：真的 bot 鎖下不死鎖、有界時間內完成。清單：`StopTurns`、AskUserQuestion 收尾、背景備援計時的 `CaptureLocked` | `C/wire_lifecycle_observe_bind.go`、`I/lifecycle/stop`、`I/lifecycle/poller/fallback_timers.go` | `L/hookrecv.rs` | 高 | ember |
| L-7 | 外部起的回合：只收進目前的 run；pane 已換人、session 不同、回合已關時零寫入；沒有提示字的外部回合不重存上一則回覆 | `I/lifecycle/poller/external.go`、`C/wire_lifecycle_poll_external.go` | `D/lifecycle_tests/hookrecv/external_claim_tests.rs` | 高 | ember |
| L-8 | 沒有 hook 的 pane 擷取：同一畫面不存兩次；讀不到最後回覆不當成「沒有回覆」；有 hook 的 run 不擷取；已有訊息的對話不種子；三次寫入中途失敗後下一輪補齊、不重複 | `I/lifecycle/poller/hookless_capture.go` | `D/lifecycle_tests/poller/hookless_capture_tests.rs` 8 條 | 高 | haiku |
| L-9 | 死 pane 清掃的組裝：只有 `PaneGet` 明確回沒有、或 pane 編號被別的 session 重用，才把 run 標成 exited；沒連線、查詢失敗、維護窗口開著或讀不到都不動 | `C/wire_lifecycle_poll_house.go`、`I/lifecycle/stuckturns` | `D/lifecycle_tests/dead_panes.rs` 10 條、`D/lifecycle_tests/relay_watch.rs`：`the_sweep_ends_only_runs_whose_pane_herdr_says_is_gone` | 高 | ember |
| L-10 | 備援計時收回合的組裝：只收排程當下已送達的那一個回合；世代換了、已不在 working／blocked、又有新回合時不動 | `C/wire_lifecycle_poll_fallback.go` | `L/lifecycle/poller.rs` | 高 | ember |
| L-11 | 誤報 blocked 的校正：畫面證明沒有對話框才改 `agent_status`；herdr 又報較新的狀態時不覆寫；run 換掉不寫 | `I/lifecycle/observed/false_blocked.go` | `L/lifecycle/observed_status.rs` | 中 | haiku |
| L-12 | 續行提示：同一次停工只排一則；使用者中斷、佇列已有東西、run 換掉時不送；關機後放棄，重啟不重送 | `I/lifecycle/apierrnudge`、`C/wire_lifecycle_turnerr.go` | `D/lifecycle_tests/resume_nudge.rs`、`L/lifecycle/api_error_nudge.rs` | 高 | ember |
| L-13 | 畫面擷取把回合收成 failed：`Messages` 或 `TurnChanged` 缺一個就不寫 DB；引用撞限字樣的正常回覆不收成 failed | `I/lifecycle/turnerror/capture.go`、`C/wire_lifecycle_turnerr.go` | `L/lifecycle/poller_tests/codex_limit_quote_tests.rs`、`D/lifecycle_tests/poller/grok_limit_screen_tests.rs` | 高 | haiku |
| L-14 | 撞限標記：寫進 `quota` 成功而 `StampQueued` 失敗時仍記欠帳、下次補蓋；新的 claude 5 小時撞限只送一次 `/low-priority`，設定讀不到不送，`auto_low_priority` 關掉不送 | `I/lifecycle/turnerror/limithit.go`、`I/lifecycle/turnerror/owed.go`、`I/lowpriority/lpops` | `D/low_priority_ops.rs`、`D/lifecycle_tests/owed_delivery.rs` | 中 | ember |
| L-15 | claude 成功回合清掉較早撞限：撞限後送出的清；跨過撞限的、回覆本身是撞限橫幅的不清；遠端 claude 也清 | `I/lifecycle/hookproc/complete.go` | `D/lifecycle_tests/hookrecv/grok_limit_hit_success_tests.rs`：`a_claude_turn_sent_after_the_hit_and_answered_clears_it` | 中 | haiku |
| L-16 | 自動按鍵：問卷送 `0` 前再讀一次，對話框、pane、session、run 任一換掉就不按；使用者打的字不刪；退格次數有上限；Resume 選單與 codex cwd 提示只在同一畫面才確認；主機換代不按 | `I/lifecycle/tuiprompts`、`I/lifecycle/surveydismiss`、`C/wire_lifecycle_prompts.go` | `D/lifecycle_tests/tui_prompts.rs` 26 條、`D/lifecycle_tests/claude_resume_menu.rs` 24 條 | 高 | ember |
| L-17 | dangerous rm：只通知一次、標 blocked、自動拒絕後還原；herdr 後來自己報 blocked 的不還原；同一警告但指令不同要再通知；全程零按鍵 | `I/lifecycle/dangerousrm` | `D/lifecycle_tests/dangerous_rm.rs` 9 條 | 中 | haiku |
| L-18 | blocked 原因：每種對話框各自的代碼；不再 blocked 時清掉；run 結束清帳 | `I/lifecycle/blockedreason` | `D/lifecycle_tests/blocked_reason.rs` 4 條 | 低 | haiku |
| L-19 | 停 bot 後 registry 沒有該 pane 的 watcher，其他 pane 的不受影響；持 bot 鎖時 `Unwatch` 不死鎖 | `C/wire_runners_peers.go`、`I/runners/events/panewatch.go` | `D/runners/events.rs` | 中 | haiku |
| L-20 | 子 agent 完成通知：同一次完成只送一則，重啟後也不重送；背景工作數讀不到照樣送；parent 回合中改成排隊；`parent` 已用 `--expect-result` 等結果的不另外通知 | `C/wire_relay_sweep.go`、`I/runners/relay/childdone.go` | `D/lifecycle_tests/child_done.rs` 55 條（剔除已翻的） | 高 | ember |
| L-21 | 主機重連重放 hook：同一則 spool 重放兩次只開一個回合；另一顆 bot 的行略過；讀不到 bot 清單時重試到排空 | `C/wire_lifecycle_finish.go`、`I/lifecycle/spoolreplay` | `L/lifecycle/mod.rs`、`D/runners/hook_inbox.rs` | 高 | ember |
| L-22 | 清帳：六種 per-run 帳與 per-bot 帳只清結束的，還在跑的 run 的紀錄留著；DB 讀不到時一筆都不清 | `C/wire_livesweep.go`、`C/wire_lifecycle_finish.go`、`C/wire_events_inputs.go` | `D/runners/update_watch.rs` | 中 | ember |
| L-23 | Launcher 的受限 bot：本機與遠端的環境變數與旗標順序照 Rust 逐字；HOME 或遠端站台取不到時拒絕啟動；身份的 HOME／CONFIG_DIR 覆蓋順序 | `I/lifecycle/runwire/start_launcher_cage.go`、`I/lifecycle/runwire/start_launcher.go`、`I/lifecycle/start/launcher.go` | `SH/cage.rs`、`D/share_tests/remote_cage.rs` 16 條 | 高 | ember |
| L-24 | 指定的身份查不到就拒絕啟動；但身份偵測還沒完成時的開機自動啟動要重試，不可當成永久失敗 | `I/lifecycle/runwire/startdeps_identities.go`、`I/runners/reconcile/revive.go` | `L/lifecycle/start.rs`（刻意不同，見第 10 節） | 高 | ember |
| L-25 | 主機換代：`agent.start` 在 `RunIfCurrent` 內執行時有 writer 等待不可死鎖；舊 fence 不執行；開到一半換代要清掉剛開的 pane | `I/lifecycle/runwire/startdeps_herdr.go` | `D/lifecycle_tests/start/run_state_commit_tests.rs` | 高 | ember |
| L-26 | 子 agent 原 pane 重啟：pane 換人回 `pane_reused`、主機換代回 `host_changed`，兩者都零按鍵 | `I/lifecycle/runwire/startdeps_child.go` | `D/lifecycle_tests/start/child_restart_tests.rs` 4 條 | 高 | haiku |
| L-27 | 重啟合併：領頭失敗或 panic 都放開等待者；等待者自己取消後離開，不接手重啟；兩個呼叫端拿到同一個結果 | `C/wire_api_lifecycle.go`、`I/lifecycle/restartcoalesce` | `B/restart_coalesce.rs` | 中 | haiku |
| L-28 | 信任設定寫入（本機）：claude／codex／grok／agy 四種合併保留其他欄位與註解、已信任時不重寫、檔案看不懂就拒絕、symlink 保留、權限不變、並行寫入不互相蓋掉 | `I/trust` | `B/trust.daemon-tests-tests.rs` 18 條 | 高 | haiku |
| L-29 | 信任設定寫入（遠端）：校驗碼不符時不覆寫；讀到截斷內容是錯誤不是空檔；rename 前中斷不留暫存檔；連不上只警告、不超過時間上限 | `I/trust/remote.go` | `B/trust.daemon-tests-remote_tests.rs` 11 條 | 高 | ember |
| L-30 | 遠端 hook 安裝：codex 與 agy 的設定檔先備份再寫、只動自己的區塊、移除時使用者的 hook 與信任鍵留著、主機換代不寫 | `I/lifecycle/clihooks/codex_remote.go`、`I/lifecycle/clihooks/remote.go`、`I/agy/hookcfg.go` | `B/codex_hook.rs`、`B/agy_remote.rs` | 高 | ember |
| L-31 | 受限分享工作區進回收區：`folders_root` 讀不到不搬；影子模式拒絕資料目錄以外的路徑；還原時原位置已有東西不覆蓋；附件清理遇到主機權限沒接時保留那一列 | `I/bottrash`、`I/attachsweep/sweep.go` | `B/bot_trash.daemon-tests-tests.rs`、`B/attach.daemon-tests-tests.rs`（剔除已翻的） | 高 | haiku |
| L-32 | 內嵌副本不漂移：`kill_guard.sh`、agy 的兩支 python 與 Rust 那份逐位元組相同；agy 分派腳本從 Rust 的 `dispatch_sh` 還原後逐位元組比對（muse 包裝移到 R-7） | `I/killguard`、`I/agy` | `B/kill_guard.sh`、`B/agy_remote.rs` | 高 | haiku |
| L-33 | 守門熱更新：主機連上後對該主機每顆跑著的 bot 各做一次；設定讀不到要重試；影子模式不寫遠端 | `I/lifecycle/setup/guardrefresh.go`、`I/lifecycle/runwire/guardrefresh.go` | `L/lifecycle/guard_refresh.rs` | 中 | haiku |
| L-34 | `fork`：同一個 `client_request_id` 在 planned、created、started 重送只有一顆；參數不同回不符；config 寫入後啟動失敗時保留 bot 與原因；撞名改名；請求中斷仍開完 | `I/api/botops/fork.go`、`I/api/botops/forkops.go` | `D/fork.rs` 20 條 | 高 | ember |
| L-35 | `restore`：同名活 bot、專案或 parent 已刪要拒絕；`deleted_cfg_json` 解不開退回 DB 欄位；config 寫入失敗時 bot 仍是已刪 | `I/api/botops/restore.go`、`I/api/botops/restore_files.go` | `D/api/child_restore_tests.rs`、`D/api/handoff_restore_tests.rs`、`D/api/bot_restore_cfg.rs` | 高 | haiku |
| L-36 | `pane/move-to-tab`：舊分頁只在空了才關；影子模式回 502 且 `tab_id` 不變；搬完 DB 失敗時的紀錄 | `I/api/botops/move_pane.go` | `D/api.rs` | 中 | haiku |
| L-37 | `PUT role`：缺 `Config`／`Patching`／`Creation` 整條轉上游；只有使用者能設 specialist 與 track；交易失敗設定不變 | `I/api/botops/role.go` | `D/api/specialist_role_tests.rs`、`D/api/manager_role_scope_tests.rs` | 高 | haiku |
| L-38 | `pane-authorize`：每個拒絕分支各一條；自己的 child 與 shell 放行；選擇器解析到別人的 pane、run 的主機或 session 與專案不同、重連後的舊 fence 都拒絕；查詢失敗拒絕 | `I/api/panes/authority.go` | `D/pane_authority.rs` | 高 | haiku |
| L-39 | `panes` 的 close／adopt／focus／alias：執行中 agent 的 pane 拒絕；無法驗證時要 confirm；關不掉保留紀錄；別的 bot 不能把使用者的 pane 變成可清 | `I/api/panes/handlers.go`、`C/wire_api_panes.go` | `D/panes.rs` 37 條中 API 部分、`D/runners/panes.rs` 3 條 | 高 | ember |
| L-40 | agy 收圖：交易失敗與提交結果不明時，附件列在就保留檔案、確定沒有才刪；重啟不重複貼；清理只刪自己登記過的檔；影子模式不刪真檔；遠端抓圖的大小與時間上限 | `I/lifecycle/agyimages/collect.go`、`I/lifecycle/agyimages/site.go`、`C/wire_lifecycle_agyimages.go` | `D/lifecycle_tests/agy_images.rs` 3 條、`B/agy_images.rs` | 高 | ember |
| L-41 | 附件帶檔送出：只限 bot 所在專案；別的專案的附件拒絕；綁定失敗時佇列那筆一起回滾 | `C/wire_lifecycle_send_peers.go`、`I/attach/resolve.go` | `D/api/prompt_route_tests.rs`：`a_failed_attachment_binding_rolls_back_the_busy_queue_admission` | 高 | haiku |
| L-42 | `BindAgySession`：bot 已刪或主機不同時回錯、不綁 | `C/wire_lifecycle_sendrest.go` | `L/lifecycle/agy_session.rs` | 中 | haiku |
| L-43 | 觀察端寫 DB：`runs.runtime_model` 只校正現行 run；`bots.model`／`effort` 只改 `managed_by='child'`；提問答案只寫一次 | `I/lifecycle/statuslinemodel`、`I/lifecycle/childruntime`、`I/lifecycle/askanswers`（補組裝層 `C/wire_lifecycle_observe_bind.go`） | `B/child_runtime.rs`、`L/ask_answers.rs` | 中 | haiku |
| L-44 | 背景工作計數：hook 說有、畫面說沒有，與相反情況；重啟後沒有計數時從畫面補；判斷「仍有背景工作」的三個呼叫端一致 | `I/lifecycle/backgroundhook`、`C/wire_lifecycle_finish.go` | `D/lifecycle_tests/background_jobs.rs`、`D/runners/background_tracking_tests.rs` 23 條 | 中 | ember |
| L-45 | Session paused：只在現行 run 以 CAS 改狀態、觸發一次排隊送出、5 秒後收回合，不按任何鍵 | `I/runners/events/sessionpause.go` | `D/runners/session_paused.rs` | 中 | haiku |
| L-46 | agy 登入失效：對話框只標 blocked 不按鍵；舊世代的失敗不改現在的登入狀態；只標 bot 自己的身份；限流或 API 錯不算登出 | `I/runners/agyauth`、`I/agyscreen/dialog.go` | `D/runners/agy_auth/tests.rs` 10 條 | 中 | haiku |
| L-47 | `rewind` 路由：影子模式不送鍵；缺依賴不送鍵；第一則、上一個 session 的目標拒絕 | `I/api/rewind` | `D/runners/rewind/tests.rs` 7 條 | 中 | haiku |
| L-48 | recheck 關機時取消：已開始的 DB 寫入不是整筆完成就是整筆回滾，不留半套；還沒開始的寫入不再開始；重開機後再 recheck 一次結果正確、佇列不重送。在「讀完畫面」「交易中」「提交後、發事件前」三點各取消一次 | `I/runners/recheck`、`C/wire_api_recheck.go` | 刻意不同，見第 10 節 | 高 | ember |
| L-49 | 送鍵途中請求斷線（prompt、建議句、草稿、text、送鍵、compact、login、low-priority）：在「等 bot 鎖」「剛拿到鎖」「打完字、Enter 之前」「Enter 之後」四點各取消一次。前兩點零送鍵、零記帳並放鎖；後兩點 Enter 送出、記帳做完、只送一次。low-priority 等鎖時斷線再按一次，`/low-priority` 只送出一次 | `I/lifecycle/prompt/slash.go` 的 `detachAfterLock`、`I/lifecycle/prompt/orchestrate.go`、`I/lowpriority/lpops/press.go` | 刻意不同，見第 10 節 | 高 | ember |

## 3. bots：API 核心

| 編號 | 要測什麼 | Go 位置 | 對照 Rust | 風險 | 建議 |
|---|---|---|---|---|---|
| B-1 | child 憑證：混帶 UI token 或 bot token、憑證不完整、過期、撤銷、主機或 session 不符，各自的狀態碼；child 不可被當成使用者 | `I/auth/child.go`、`I/auth/principal.go` | `D/child_credentials.rs`：`child_scope_expiry_and_revocation_are_enforced_by_router` | 高 | ember |
| B-2 | `childRules` 每一列：可用、拒絕、轉上游各一條；沒列到的 GET 轉上游、沒列到的 `/api` 寫入 403。用表驅動，新增一列沒補測試要紅 | `I/deps/child.go` | `D/bot_scope_matrix.rs` 的 child 段 | 高 | haiku |
| B-3 | child 只看得到自己範圍的 state、peers、ledger、lineage、schedules；範圍讀 DB 失敗回 503 | `I/deps/child.go`、`C/wire_api_child.go` | 同 B-1 | 高 | ember |
| B-4 | API session 退役（不可逆）：交易回滾失敗回 502 `api_retire_unconfirmed` 且隔離保留；fence 不符 409；找不到 404；預查後 generation 變了在交易內擋下；停止用的依賴沒接回 503 且沒進核心 | `I/api/core/api_retire.go`、`C/wire_api_retire.go` | `D/api_bot_retire_route.rs` | 高 | ember |
| B-5 | 刪 bot／刪專案：讀不到守門狀態時拒絕；沒有 confirm 刪 AGM 角色的 bot 被 `supervisorowned` 擋下；刪到一半失敗留下 intent | `I/api/core/deletes.go`、`I/supervisorowned` | `D/api/delete_bot_tests.rs`、`D/supervisor_owned.rs` | 高 | ember |
| B-6 | `/relay/spawn/*`、`/relay/announce` 的表單解析：缺欄、重複欄、空字串、非 UTF-8、Content-Type 大小寫與參數，各自的狀態碼與原文 | `I/api/core/relay_member.go` 同套件的 relay 路由、`I/api/axumjson` | `D/api/relay_announce_tests.rs`、`D/api/extractor_rejection_tests.rs` | 中 | haiku |
| B-7 | spawn 三步（begin、finish、abort）同進退：抽掉任一依賴三條都轉上游；`core` 與 `botops` 兩個群組沒有同時開時三條也轉上游，`credential/rotate` 用同一道守門；begin 之後中斷會被 abort 或清掃收掉 | `C/wire_api_relay.go`、`C/wire_api_spawnfence.go`、`I/runners/relay` | `D/runners/relay_requests.rs` | 高 | ember |
| B-8 | `/relay/kids`：回應含 statusline 來源時與沒有時；bot 自己的 token 才能讀（別人的 403）；受限分享 bot 403。補組裝層：`c.lcTurn.ledger` 是空的時候 | `C/wire_api_relay.go`、`I/kidscache` | `D/lifecycle_tests/child_alerts.rs`、`B/kids_cache.rs` | 中 | haiku |
| B-9 | 附件上傳：名額在讀 body 之前取、失敗要放；影子樹或真專案的 `.agents-manager` 是 symlink 或一般檔時拒絕；列先 `staging` 再 `ready`；寫檔失敗標 failed | `I/api/core/attachments.go`、`I/api/core/attachments_shadow.go` | `D/api/upload_concurrency_tests.rs`、`B/attach.daemon-tests-tests.rs`：`an_upload_never_writes_through_a_symlinked_attachment_dir` | 高 | haiku |
| B-10 | login／low-priority：送字失敗回錯且不記已啟用；動作在送指令前就決定；讀 bot 失敗 502；取不到 herdr client 不 panic | `I/api/core` 的 login、low-priority handler、`I/lowpriority/lpops/press.go` | `D/low_priority_ops.rs` | 中 | haiku |
| B-11 | 遠端 pending-question：請求斷線不寫共用快取；讀取 panic 當成讀不到且等待的人立刻醒；claude 與 codex 各一條 | `I/pendingquestion/remote.go`、`I/lifecycle/remoterollout/pending.go` | `D/runners/pending_question_remote.rs` | 中 | haiku |
| B-12 | codex 快取鍵含主機：專案搬到另一台主機而 generation 相同時，不可拿到前一台的題目；時間從讀完或逾時起算 | `I/lifecycle/remoterollout/pending.go` | `D/runners/codex_async_question_remote.rs` | 中 | haiku |
| B-13 | pending-question 轉上游時帶齊 RuntimeIdentity、Identity、HerdrSession；漏一個要紅 | `C/wire_api_pending.go` | 同上 | 中 | haiku |
| B-14 | `I/api/axumjson` 與 serde_json 的錯誤原文：語法錯、型別錯、缺欄、重複欄、陣列形式、行列位置、欄位路徑各一組固定輸入與預期字串；多餘欄位照收；415、413（純文字）、空 body；讀 body 中斷時保留已讀部分 | `I/api/axumjson` | `D/api/extractor_rejection_tests.rs`；第 11 節補黃金檔 | 中 | ember |
| B-15 | 八個改用 `axumjson` 的套件各一條：400／415／422／413 與空 body；授權失敗先於 body 錯誤，body 錯誤先於 404 | `I/api/aitext`、`I/api/drafts`、`I/api/prefs`、`I/api/readmarks`、`I/api/ledger`、`I/api/lineage`、`I/api/projgit`、`I/api/schedules` | 各路由的 Rust handler | 中 | haiku |
| B-16 | `/api/state` 的 `limit_hit` 用批次版：查詢次數不隨 bot 數增加；順序與長度對得上 bot；低優先權放行中的 bot 仍回撞限；欠帳寫不進去時 5 秒內不重試；child 一律 null；查詢失敗是 null 不整包失敗 | `C/wire_api_state.go`、`I/stateview` | `D/state_limit_hit_tests.rs` 10 條 | 低 | haiku |
| B-17 | 開機驗證 `validate()`：全部依賴接齊的 core 通過；待接清單多一列或少一列都要紅 | `C/wire_required.go`、`C/wire.go` | — | 中 | haiku |
| B-18 | `relay_requests` 的時間視窗：`AM_RELAY_FOLLOWUP_SEC` 負值（含 i64 最小值）採預設 7200 秒，回 200；正值大到溢位或超出日期範圍，或 `notified_at` 靠近日期上限致溢位時，回 500、記一行 log、不 panic、不轉 Rust；正常視窗照舊 | `I/api/core/relay_requests.go`、`I/runners/relay/requests.go` 的 `ShiftSecs` | `D/runners/relay_requests.rs` 的 `FollowCfg`（負值採預設；日期溢位時 Rust 會 panic） | 低 | haiku |

## 4. host：主機、身份、安裝與更新

| 編號 | 要測什麼 | Go 位置 | 對照 Rust | 風險 | 建議 |
|---|---|---|---|---|---|
| H-1 | config.toml 樹狀合併（從沒執行過，會改使用者設定檔）。fixture：`projects = []`↔`[[projects]]`、`bots = []` 互換、dotted key、BOM、inline `server`、空的 `runtime_override` 表頭、`role_policy` 刪單鍵與陣列表、巢狀陣列與日期、整份預設設定。每個都驗：改一個欄位後，其他鍵、註解、順序逐位元組不變 | `I/tomltext/tree.go`、`I/tomltext/tree_merge.go`、`I/config/render.go` | `CF/lib.rs`：`a_write_keeps_hand_written_comments_and_unknown_keys`、`noop_update_leaves_the_file_byte_identical` 等 | 高 | ember |
| H-2 | undo：檔尾沒有換行且要補回兩個以上 project；並行改了同一欄要拒絕；別的表的修改留著 | `I/config/store.go`、`I/tomltext` | `CF/config_undo.rs` 5 條、`CF/lib.rs`：`an_undo_after_a_concurrent_edit_puts_back_the_original_tables` | 高 | haiku |
| H-3 | 拒收與拒寫：`runtime_override` 不是表、浮點欄位寫超過 2^53 的整數時載入失敗並留著上一份；含 `nan` 時拒寫、檔案不變 | `I/config`、`I/tomltext/encode.go` | 刻意不同，見第 10 節 | 高 | haiku |
| H-4 | 主機管理路由改成 `UserAndBot` 後 bot 打不進去：主機新增／刪除／重連、gh login、cli-update、登入登出、安裝、herdr 更新、integration、update-chain、身份增刪與同步，逐條用 bot、child、service 憑證打，全部 403 且零副作用 | `I/api/hostcrud`、`I/api/hostgh`、`I/api/hostupdate`、`I/api/hostlogin`、`I/api/hostherdr`、`I/api/hostchain`、`I/api/hostidentity` | `D/api/per_principal_auth_tests.rs`：`host_management_and_shell_read_endpoints_are_user_only` | 高 | haiku |
| H-5 | cli-update：同一台同 CLI 只有一個在裝；裝完版本沒變或讀不到不重啟；失敗原因進列；寫終態失敗會重試且不重跑安裝 | `I/runners/cliupdate` | `D/cli_update.rs` 67 條，先翻安裝與終態兩段 | 高 | ember |
| H-6 | cli-update 恢復：只接手上一顆 daemon 的 `running` 列；欠著的通知改寫補做；恢復兩次不重複安裝 | `I/runners/cliupdate/recover.go` | 同檔：`recovery_keeps_its_durable_debt_until_mark_installed_succeeds` 等 | 高 | ember |
| H-7 | update-chain：成功時每個範圍重啟一次、只替忙的 bot 排程；安裝失敗不重啟；重啟途中 daemon 換掉只續做一次；超過上限回 `chain_timeout`；同一條不會有兩個 drive | `I/runners/updatechain` | `D/update_chain.rs` 10 條 | 高 | ember |
| H-8 | herdr 一鍵更新：雜湊不符不執行；版本不對回滾；第二個檔換失敗還原第一個；重啟失敗兩個都回滾；忙碌 bot 不動；換檔前取消乾淨退出；進行中擋下新的送件 | `I/runners/herdrupgrade` | `D/herdr_upgrade.rs` 28 條、`D/herdr_upgrade/real.rs` 5 條 | 高 | ember |
| H-9 | herdr integration：只裝登入過且沒裝的 grok／agy；失敗釋放名額；同主機第二個 409；自動安裝每台每家只試一次；關機不開始下一家 | `I/runners/herdrintegration` | `D/herdr_integration.rs` 14 條 | 中 | haiku |
| H-10 | agy 安裝：雜湊不符、版本不符、解壓後沒有 binary 都不換掉現有的；主機忙回 busy；主機換代回 `superseded` | `I/runners/agyinstall` | `D/agy_install/tests.rs` 19 條 | 高 | haiku |
| H-11 | gh 登入：token 遮蔽（單字元複製一次、Unicode 邊界、字尾）；裝置碼輪詢的暫時錯誤退避、明確錯誤停止；並行登入不掛錯 session；取消後不再輪詢；`redactguard` 登記 ghauth 的憑證型別 | `I/runners/ghauth`、`I/apibot/redactguard` | `D/gh_auth.rs` 17 條 | 高 | haiku |
| H-12 | 身份登入／登出：遠端 HOME 讀不到時不開 shell；送字失敗時 pane 關掉、名額放掉；登出只刪自己身份的憑證檔；重新檢查的結果屬於舊世代不寫 | `I/runners/identitylogin`、`I/api/hostlogin` | `D/api/identity_auth_error_tests.rs`、`D/api/kind_logout_route_tests.rs`、`D/api/agy_logout_route_tests.rs` | 高 | ember |
| H-13 | 身份新增／刪除：被 bot 使用中拒絕；沒寫主機的身份在遠端仍有 bot 靠它時拒絕；刪除清掉額度與模型快取；與建 bot 競爭時其中一邊看到對方；設定寫成後中斷仍送事件 | `I/api/hostidentity/identities.go` | `D/api/delete_identity_tests.rs` 11 條 | 高 | ember |
| H-14 | 身份同步到遠端：只同步七種 alias；拒絕 `..`；先備份 rc 檔；不寫任何憑證；腳本在假家目錄用真 `sh` 跑一次 | `I/runners/identitysync` | `D/identity_sync.rs` 7 條 | 高 | haiku |
| H-15 | 身份跨 kind 清理：只刪別的 kind 的身份與殘留額度鍵；沒有偵測結果或設定讀不到時不動手 | `I/runners/identitykind`、`C/wire_hosts_cleanup.go` | `D/identity_kind.rs` 2 條 | 中 | haiku |
| H-16 | 工具安裝：同主機同 kind 一個；逾時不關還在跑的安裝；重連後補發 superseded 並放名額；舊結果不可放掉新請求 | `I/runners/toolinstall` | `D/tool_install_shell.rs` 9 條 | 中 | haiku |
| H-17 | 遠端 shim 補版：只換已存在的舊檔、原子換檔、腳本被截斷不改任何東西、失敗留紀錄；影子模式不寫遠端 | `I/runners/shimrefresh`、`I/lifecycle/runwire/shimrefresh.go` | `B/shim_refresh.daemon-tests-tests.rs` 18 條 | 中 | haiku |
| H-18 | baseline 套用與還原：套用前先備份；還原回原內容與權限；舊 fence 回 `host_superseded`；關機取消不記成失敗；自動補齊重試有上限 | `I/hosts/baseline`、`I/hostbaseline/service.go` | `B/host_baseline/apply.rs` 28 條、`B/host_baseline/auto.rs` 9 條、`D/api/baseline_apply_route_tests.rs` | 高 | ember |
| H-19 | baseline 內嵌檔不漂移：`I/hosts/baseline/assets/` 與 `ops/host-baseline/` 逐位元組相同；組出的 apply／restore／探測腳本與固定黃金字串相同 | `I/hosts/baseline` | `B/host_baseline.rs` | 高 | haiku |
| H-20 | `MainConnected` 與 `DefaultConnected` 的寫入端：主連線與預設 session 各自斷線、重連後，`/api/state` 與 supervisor 的健康同時反映 | `C/wire_hosts_conns.go`、`I/hostwire/sessions.go` | `D/runners/events.rs`、`D/runners/default_session.rs` | 中 | ember |
| H-21 | `SessionSnapshot`：沒有連線、逾時、舊 fence 都回錯，對帳那一輪不清任何紀錄；影子模式沒錄製要回錯，不可回空快照 | `I/herdrport`、`C/wire_runners_reconcile.go` | `D/runners/reconcile.rs`、`D/reconcile_tests/compat_tests.rs` | 高 | ember |
| H-22 | 主機設定讀不到時，遠端守門、額度探測、清掃都不動手；手改 config.toml 後 host 與 identity 熱重載 | `C/wire_hosts.go`、`C/wire_runners_hosts.go` | `D/runners/remote_purge.rs` | 中 | ember |
| H-23 | 主機 shell：開 pane 途中主機換代要關掉孤兒 pane；身份刪除時主機端 worker 中斷不留半份 rc；登入輔助只讀自己登記的 pane。補組裝層 | `C/wire_hosts_services.go`、`I/runners/shellidentity`、`I/runners/hostshell` | `D/shell_identity_delete.rs` 20 條（剔除已翻的） | 中 | ember |
| H-24 | `refuse` 的順序：bot 打 herdr-update、integration 安裝時，不存在的主機也回 403 `ui_only`（Rust 是 404） | `I/api/hostherdr` | `D/herdr_integration.rs`：`bot_callers_are_refused_but_the_ui_is_not` | 低 | haiku |
| H-25 | 重啟閒置與排程重啟：child 與預設 session 的 bot 不動；已排程的在閒下來後重啟一次並清旗標；取消後不重啟 | `I/api/hostchain`、`I/api/cclass/update_restart.go` | `D/update_restart.rs` 5 條 | 中 | haiku |
| H-26 | baseline 自動補齊遇到關機：跑到一半的等它跑完，最多等到關機上限（與 Rust 同向）；超過上限被砍斷時，套用腳本在「備份後」「換檔前」「兩個檔之間」各中斷一次（真 `sh`、暫存家目錄），每個設定檔都是完整的舊內容或完整的新內容，不留 `.am-baseline.*` 暫存檔；重開後的下一次偵測會重做並補齊，備份可還原 | `I/hostbaseline/service.go` 的 `AfterDetect`、`I/hosts/baseline/apply_scripts.go` | `D/host_baseline_auto.rs`；腳本對照 `B/host_baseline/apply.rs` | 高 | ember |
| H-27 | 主機事件：刪掉 `internal/hostevents` 時沒搬的 5 條案例移到 `hostwire`（原內容 `f607aa045^:godaemon/internal/hostevents/hostevents_test.go`），`hostchanged_test.go` 已涵蓋的不重寫 | `I/hostwire` | `D/runners/events.rs` | 中 | haiku |
| H-28 | herdr 更新期間擋送件：`stopping`／`restarting`／`rolling_back` 時，送件、排隊補送、排程、API bot 四個入口都被擋，`resuming` 起放開；走真的組裝。途中改 SSH 目標時，換檔、重啟、回滾都不對新目標執行；cli-update 與 herdr 更新同時開始只跑一個 | `C/wire_hosts_herdr.go`、`I/runners/herdrupgrade` | `D/herdr_upgrade.rs` | 高 | ember |

## 5. proj：專案

| 編號 | 要測什麼 | Go 位置 | 對照 Rust | 風險 | 建議 |
|---|---|---|---|---|---|
| P-1 | git 寫入：status 探測失敗回錯、不可當成沒有改動也不可 push；沒有 upstream 才用 `push -u origin HEAD`；pull 一定帶 `--no-autostash`；用真的 repo 與 bare remote | `I/api/projgit/service.go` | `D/git_quick.rs` 10 條 | 高 | haiku |
| P-2 | git 寫入途中呼叫端斷線：已開始的指令跑完；commit 在 `add -A` 開始後斷線仍做完（status 後、add 前的斷線檢查照舊，push 不因 commit 做完自動接著做）；沒有殘留 `index.lock`；逾時照舊中止，本機 git 先 SIGTERM 寬限再 SIGKILL | `I/api/projgit/service.go` | 同檔（commit 斷線行為已裁示與 Rust 不同，見第 10 節） | 高 | ember |
| P-3 | git 遠端：結束碼從 stdout 標記取回；ssh 失敗、逾時、主機換代各自的 502；影子模式四條都轉上游、不碰工作目錄 | `I/api/projgit`、`I/gitsh` | 同檔：`a_clean_remote_repo_is_summarised_with_one_git_call` | 中 | haiku |
| P-4 | 增聘：權限與錯誤碼順序，`fork_*` 各 reason、`track_required`、`manager_role_scope`；建立成功後改角色或寫 `fork_from` 失敗時 bot 留著 | `I/api/core/members.go` | `D/api/hire_fork_api_tests.rs` 7 條、`D/api/manager_role_scope_tests.rs` 7 條 | 高 | ember |
| P-5 | child 轉成員：DB 交易失敗時設定檔那筆收回、bot 不被軟刪；沒帶 `session_id` 不動 `runs`；設定寫成後斷線仍做完；三段 SQL 與 Rust 逐字 | `I/api/core/members.go`、`I/projection/members.go` | `D/expert_member.rs`、`D/api/expert_member_tests.rs` | 高 | ember |
| P-6 | peers：專案範圍、停著的也列、共用 bot 與純 API bot 不可派、停派的不可派、`direct`／`via_manager`、代班副管理者視角、跨專案 403 | `I/api/peers/list.go`、`I/api/peers/handler.go` | `D/expert_peers.rs` 15 條 | 高 | haiku |
| P-7 | peers 候選排序與理由文字：可派 → 同 track 專家 → 分數 → 模型等級 → id；忙碌的同 track codex 建議 fork；額度讀不到整條轉上游 | `I/api/peers/candidates.go` | 同檔：`candidates_evaluation_with_track_prioritizes_and_filters` 等 | 中 | haiku |
| P-8 | peers 卡住的主機：`agent.get` 超過 2 秒就回，背景那次不擋同主機的換代（最多 15 秒內放掉 fence） | `I/api/peers/list.go` | — | 中 | ember |
| P-9 | ledger 權限：bot、使用者、service、壞 token、副管理者、跨專案；claim 沒帶 owner 用呼叫的 bot；承辦人檢查在交易內；busy 回 503 | `I/api/ledger/handler.go`、`I/ledger` | `D/ledger_api/ledger_api_tests.rs`、`B/ledger.rs` 23 條（剔除已翻的） | 高 | haiku |
| P-10 | ledger 收件：daemon 自己排的回合不可記成使用者打的字（`start.Relay` 的 daemon 標記）；同一則不收兩次；設定讀不到不自動收件 | `I/ledger/ingest.go`、`C/wire_projects.go` | `L/lifecycle/ledger_ingest.rs` | 高 | ember |
| P-11 | ledger 提醒：每個版本只提醒一次；卡住的上報 AGM 一次；副管理者到期 30 分鐘後轉管理者且不彈回；送不出去時次數退回 | `I/runners/ledgerreminders` | `D/runners/ledger_reminders.rs` 5 條 | 高 | haiku |
| P-12 | ledger `deploy_state`：sha 未知時不帶該欄；live／pending；git 失敗不帶；live core 有設、影子沒設 | `I/ledger/deploy.go`、`C/wire_projects.go` | `D/ledger_deploy.rs` | 中 | haiku |
| P-13 | lineage 權限：manager、代班中與沒代班的副管理者、AGM 角色、母子頂層 bot、child、跨專案；claim 記錄的認領者；群組開與關時 bot GET 的去向；壞 `last_api_at` 400 | `I/api/lineage/access.go`、`I/api/lineage/handlers.go` | `D/api/session_lineage_tests.rs` | 中 | haiku |
| P-14 | agy base-snapshot：複製對話後改寫工作目錄、登記失敗刪掉複本、清理只刪登記過的、取消時不留登記、主機換代回衝突 | `I/agycopy`、`I/schedules/base_agy.go` | `D/schedules/tests.rs` 的 from_base 段、`L/lifecycle/agy_session.rs` | 高 | ember |
| P-15 | schedules 結果分類：沒啟用或讀不到金鑰走規則；API 失敗、不是 `end_turn`、JSON 壞、超過 8000 字一律 `unknown`，且不連外重試 | `I/schedules/outcome_model.go` | `D/schedules/outcome.rs` | 中 | haiku |
| P-16 | schedules 讀取權限與派發：同專案、跨專案、share bot；群組關時不登記 poller；缺來源時整組轉上游；同一個到期只排一次 | `I/api/schedules`、`C/wire_schedules.go` | `D/api/schedule_read_scope_tests.rs` 4 條、`D/schedules/tests.rs` | 高 | ember |
| P-17 | schedules `/run`：預設值、空 body 400、無 Content-Type 415；先驗 `client_request_id`；同一個 id 重送不跑兩次 | `I/api/schedules/handler.go` | `D/schedules/tests.rs`：`run_replay_with_the_same` 開頭那條 | 高 | haiku |
| P-18 | GitHub 路由：沒 checkout 的 submodule 不可回父專案的網址；issues 快取依 repo 分開；`gh` 沒登入、JSON 壞掉各自的錯誤；影子回 null 或錯 | `I/api/github`、`I/github` | `B/github.daemon-tests-tests.rs` 11 條（剔除已翻的） | 低 | haiku |

## 6. misc：額度、AI、分享、預覽、事件

| 編號 | 要測什麼 | Go 位置 | 對照 Rust | 風險 | 建議 |
|---|---|---|---|---|---|
| M-1 | 用重置券（花錢、不可逆）：沒券、券不存在、credits 空、RPC 失敗、看不懂的結果，都最多呼叫一次；呼叫端斷線仍做完並重抓；續作只給同主機同額度鍵的停工 bot | `I/api/quotaapi/writes.go` | `D/runners/reset_credit.rs` | 高 | ember |
| M-2 | `/api/quota?refresh=1`：bot 被拒、使用者與 AGM 角色可以；超過 20 秒帶 `x-am-quota-refresh` 且背景跑完；未知主機 404；與背景輪詢共用退避 | `I/api/quotaapi/quotaapi.go`、`C/wire_miscstate.go` | `D/api/quota_refresh_tests.rs`、`D/api/per_principal_auth_tests.rs`：`quota_and_model_refresh_require_a_user_or_registered_agm_role` | 中 | haiku |
| M-3 | `/api/models`：一般 bot 沒命中回 503 `model_cache_miss` 且不起 CLI；AGM bot 與使用者可刷新；遠端 bot 查自己的主機；Retry-After | `I/api/miscreads/models.go`、`I/api/miscreads/models_live.go`、`C/wire_runners_models.go` | 同檔：`a_plain_bot_model_cache_miss_does_not_spawn_the_cli`、`a_remote_bot_model_query_can_target_its_own_host` | 中 | haiku |
| M-4 | 砍行程：pid 會回繞的值拒絕；只收文件寫的 signal；pid 在判斷後換人（開始時間不同）不砍；bot 不能砍；影子不送訊號 | `I/api/miscwrites/mem.go` | `D/api/mem_kill_pid_tests.rs` | 高 | haiku |
| M-5 | 推播訂閱與設定寫入、judge 設定與金鑰檔：金鑰檔 0600、設定寫失敗還原金鑰；回應與 log 不含金鑰；collision-check 只收有憑證的 bot | `I/api/miscwrites/miscwrites.go`、`I/api/miscwrites/judge.go` | `D/runners/judge.rs` 5 條、`D/webpush.rs`：`push_settings_roundtrip_and_permissions` | 高 | haiku |
| M-6 | codex stop-hook 信任：只寫一個鍵、版本讀不到不帶失敗策略、影子回 unavailable | `I/api/miscwrites/stophook.go` | `D/codex_stop_hook_api.rs` | 中 | haiku |
| M-7 | AI 設定五條 PUT：欄位缺、null、有值三態；key 檔寫失敗還原；設定檔未知鍵保留；bot 403 且不改任何東西；回應、log、錯誤都不含 key | `I/api/aiapi/write.go`、`I/api/aiapi/settings.go` | `D/api/openai_settings_tests.rs` 6 條、`D/claude_api_cap.rs` 4 條 | 高 | ember |
| M-8 | AI 餘額：兩種供應商的每日／小時算法（錨點當天、跨日、跨整點、`data_refreshed_at` 缺、金額字串壞）；不確定的嘗試只進 `uncertain_usd` | `I/services/ai/balance` | `D/claude_api_balance.rs` 9 條、`D/api/openai_api_balance_tests.rs` 6 條 | 中 | haiku |
| M-9 | 官方報表：分頁、快取時效、analytics 失敗退回 cost_report、都失敗退回本機帳；錯誤 body 含 key 要遮；不跟轉址；沒注入 `Official` 時轉上游且不連外 | `I/services/ai/balance/report.go`、`I/api/aiapi/aiapi.go` | `D/claude_console_balance/tests.rs` 22 條、`D/openai_console_balance/tests.rs` 9 條 | 中 | ember |
| M-10 | 花費上限：只算指定供應商；DB 讀不到時送出前預檢放行、但 `apibot` runner 的預留要拒絕，兩關各一條；OpenAI 計價的負數與溢位 | `I/services/ai/apicap`、`I/apibot/runner`、`I/services/ai/claudeapi/spend.go` | `D/api_bot/openai/cap.rs`、`D/claude_api.rs` | 高 | ember |
| M-11 | OpenAI 與串流 client：逾時、429、用量、串流斷在一半時已知用量要記帳且不重送 | `I/services/ai/claudeapi/openai.go`、`I/services/ai/claudeapi/stream.go` | `D/changelog_translate_stream.rs` 5 條、`D/openai_text.rs` | 高 | haiku |
| M-12 | changelog 翻譯：沿用較寬範圍不再呼叫；同一內容並行只送一次；每小時與同時上限；失敗重試有界；關機取消的下次標 interrupted；清理不刪進行中的 | `I/services/ai/changelogtext` | `D/changelog_translate.rs` 63 條，先翻沿用與額度 | 高 | ember |
| M-13 | 更新影響分析：狀態優先序；讀不到列時不派工；已派的回 duplicate；接續鏈讀不到是錯誤 | `I/api/aiapi/review.go`、`I/services/ai/review` | `D/claude_review.rs`、`D/claude_review_api.rs` | 中 | ember |
| M-14 | changelog 抓取：快取時效與失敗門檻、重試、允許清單、大小上限、agy／grok 路徑、GitHub Releases 備援、惡意指標不成為網址；影子不連外 | `I/changelog`、`I/api/updatesread` | `B/changelog.daemon-tests-tests.rs` 31 條 | 中 | haiku |
| M-15 | 訊息翻譯與簡轉繁：輸出與 Rust 黃金句逐字；程式碼、網址不轉；日文、英文不動 | `I/msgtranslate/zhconvert` | `D/zh_convert.rs` 5 條 | 中 | haiku |
| M-16 | 語音上傳：畸形 multipart 各情形回 `invalid_voice_upload`；30 秒期限；名額在失敗、斷線、逾時後都放掉 | `I/api/aitext/voice.go`、`I/services/ai/voice/admissions.go` | `D/voice_transcription.rs`、`D/voice_audio.rs` | 中 | haiku |
| M-17 | 建立分享 bot 的回滾：收件匣失敗、寫 DB 失敗、`FinishShareBot` 的 `created=false` 三點只刪這次新建的；拒絕刪根目錄本身、更深層、已收尾、symlink、根目錄外、被換掉的目錄；非 live 一律不建也不刪 | `C/wire_share_creation.go`、`C/wire_share_rollback.go` | `SH/folder.rs` 7 條、`SH/admin.rs` | 高 | haiku |
| M-18 | 分享路由：bot 不能查、開關、換連結；換連結後舊 token 立刻失效並踢人；讀不到設定 503；body 400／415／422／413 | `I/api/share/share.go`、`C/wire_share.go` | `D/share_tests/mod.rs` | 高 | ember |
| M-19 | 分享頁靜態檔：portal 拿不到主 UI（`/`、`/index.html`、`..`、隱藏檔）；gzip、ETag／304、快取標頭；非 GET 與壞 UTF-8 回 404 | `I/webui`、`I/share/portal` | `SH/portal_golden_tests.rs`、`SH/portal.rs` | 高 | haiku |
| M-20 | 預覽：bot 只能動自己的；本機探測只連登記的 port；外部存取關閉時代理拒絕；外部存取的預覽 port 只在啟動時讀一次 | `C/wire_preview.go`、`I/api/preview/crud.go` | `D/preview/tests.rs`、`D/preview_proxy_tests.rs` | 高 | ember |
| M-21 | 事件執行期組裝：`pendingEventInputs` 與 `pendingStatusInputs` 為空時 runtime 真的建起來；收到一則 hook 走到 `bot_status` 發出；關機不漏 goroutine | `C/wire_events.go`、`C/wire_events_inputs.go` | `D/runners/events.rs` | 高 | ember |
| M-22 | 推播文字：值不值得通知低於門檻不推；有譯文用譯文、逾時用原文；blocked 帶原因；同一則只推一次 | `C/wire_runners_push.go`、`C/wire_runners_pushtext.go` | `D/webpush.rs`：`jev_filter_suppresses_low_priority_reply_and_releases_throttle`、`translation_timeout_falls_back_to_the_original_text` | 中 | haiku |
| M-23 | 額度探測組裝：登入狀態與到期日寫回工具快取且帶 fence；舊世代的結果不寫；同主機只有一個探測在跑；登出清掉該身份的額度；muse 沒裝或停用不探、失敗停 15 分鐘但手動刷新不受限 | `C/wire_runners_quota.go`、`I/runners/quota/muse_poller.go`、`I/runners/quota/agylogout.go` | `D/runners/quota_muse_tests.rs` 5 條、`B/quota_agy.daemon-tests-logout_tests.rs` | 中 | ember |
| M-24 | update watcher：有 bot 在用仍自動安裝；嘗試紀錄寫不進磁碟時不裝；主機換代不裝到新機器；影子不裝 | `I/upstreamupdate/auto.go`、`I/updatewatch/watch.go` | `B/upstream_update.daemon-tests-tests.rs`、`D/runners/upstream_update.rs` | 中 | haiku |
| M-25 | livesweep：codex 校正在 hint 沒變、run 已換、讀不到畫面時不寫；claude 建議詞只讀一次；prompt cache 缺 session 時補值 | `C/wire_livesweep.go`、`C/wire_claudelive.go` | `D/lifecycle_tests/codex_live.rs` 45 條、`D/runners/update_watch.rs` | 中 | ember |
| M-26 | 遠端建置設定寫入：驗證順序與各錯誤碼；密碼沿用、清掉、換新三種；寫到一半各步失敗後設定與密碼檔仍一致、權限 0600；沒寫 `user` 的額外主機拿不到第一台的密碼；密碼不進指令列、回應、log；test／install 影子回 502；bot 不能改 | `I/api/buildremote`、`I/cmd/remotecargo/settings.go` | `D/remote_cargo.rs` 的 `put_settings`、`commit_remote`；`D/remote_cargo_hosts.rs` 13 條 | 高 | haiku |
| M-27 | 新掛上 `/api` 的影子模式：沒有上游的請求回 503 `shadow_no_upstream` 帶方法與路由；寫入只落在影子 DB 與影子根；影子路徑與正式資料目錄重疊（含 symlink）時拒絕啟動 | `C/shadow_api.go`、`C/shadow_http.go` | — | 高 | ember |
| M-28 | codex 重置預告：第一輪只記基準不通知；重啟與重複內容不再通知；公告只是變舊不另發；確認重置才通知，非 https 或不在三個允許網域的連結換成來源首頁；快照檔原子寫入、壞檔不蓋掉；影子不連外 | `I/codexreset`、`C/wire_codex_reset.go` | `D/codex_reset.rs`：`baseline_restart_and_repeat_do_not_repeat_notifications`、`confirmed_reset_notifies_and_untrusted_links_are_replaced` 等 5 條 | 中 | haiku |
| M-29 | 共用分診的歸屬：HTTP、`HostExec`、`ai-api`、`release-triage` 四個條件各缺一項時，手動 review、`auto`（含 `check_only`）、`verdicts`、`publish` 都整條轉 Rust，不寫帳本、不打模型；上游巡邏的自動觸發不動作；四項齊全時手動與排程並行只打一次付費 API；dispatched、published、empty 的列不動 | `I/releasetriage`、`I/api/aiapi/triage.go`、`I/api/releasetriage/handler.go`、`C/wire_releasetriage.go` | `D/claude_review/triage.rs`、`D/release_triage_auto.rs` | 高 | ember |
| M-30 | Console 餘額迴圈：HTTP、`LocalFS`、`HostExec` 各種 live 組合下，非 live 不讀登入態檔、不續期、不把 refresh token 記成失敗；續期成功但寫回失敗；逾時與關機仍關瀏覽器並刪暫存檔；寫回 0600；登入態與頁面原文不進回應與 log | `I/services/ai/consolebalance`、`I/api/aiapi/aiapi.go` | `D/claude_console_balance/tests.rs`、`D/openai_console_balance/tests.rs` | 高 | ember |

## 7. sup：巡檢、部署、分診

| 編號 | 要測什麼 | Go 位置 | 對照 Rust | 風險 | 建議 |
|---|---|---|---|---|---|
| S-1 | 巡檢 start／stop／assign：前一個 run 還在停時回衝突、不假裝成功；同一件交辦只派一次；額度來源沒接時留 queued；只有使用者能停派核准 | `I/supervisor/patrol` | `D/supervisor_tests/mod.rs` 5 條、`D/supervisor_tests/controller.rs` | 高 | ember |
| S-2 | 部署等待：三分鐘才通知一次；「現在換版」只放寬這一次部署；狀態檔壞掉留存並記 log、讀不到不覆寫；重啟後不重發 | `I/deploywait` | `D/deploy_wait/tests.rs` 19 條 | 高 | haiku |
| S-3 | 立即部署：只有使用者能按；有人持有建置或重啟窗口時拒絕；目標比線上舊、不在 main、只有文件時拒絕；踢排程器失敗收回請求檔 | `I/deploynow`、`I/api/deploy` | `D/deploy_now.rs` 21 條 | 高 | haiku |
| S-4 | daemon-swap 的 restart-window：bot 忙時拒絕；並行重試不撤銷現行核准；service 憑證只能走自己的路由；壞 sha 在每個入口都拒絕且零寫入 | `I/api/deploy`、`I/supervisor/maint`、`I/supervisor/swapwindow` | `D/api/per_principal_auth_tests.rs` 的 `daemon_swap_*` 各條、`D/supervisor_tests/maintenance.rs` | 高 | ember |
| S-5 | herdr 維護窗口：只有 AGM 角色能開關；有長度上限；到期自動結束；關窗時還在的 child 保留、沒回來的退休；退休失敗窗口留著；並行兩次關只寫一則；開機讀不到會重試 | `I/runners/herdrmaint`、`I/api/herdrmaint`、`C/wire_herdrmaint.go` | `B/herdr_maintenance.daemon-tests-tests.rs` 13 條 | 高 | ember |
| S-6 | 到期動作：每種截止時間都列出；已完成的不列；上百筆沒有日期的不會蓋掉最早的；空的 daemon 回零 | `I/dueactions` | `D/due_actions.rs` 8 條 | 低 | haiku |
| S-7 | release-triage 開票：先寫 intent 才 `gh create`，寫不進就不開；重試先查遠端標記再開，同一項只開一張；已關的不重開；`publish=false` 不起 `gh` | `I/releasetriage/publish.go`、`I/triageledger` | `B/release_triage/tests_publish.rs` 36 條 | 高 | ember |
| S-8 | release-triage 自動分診：同一版本不判兩次；失敗有界並存成 failed；模型沒接視為關閉且不連外；外部文字關在圍欄內 | `I/releasetriage/auto.go`、`C/wire_releasetriage.go` | `D/release_triage_auto/tests.rs` 16 條 | 高 | haiku |
| S-9 | release-triage 路由：只有被派的 bot 或它的 child 能交；舊派工不能蓋新的；bot 只讀自己的列；狀態在驗證途中變了回 409 | `I/api/releasetriage` | `D/runners/release_triage.rs` 13 條 | 高 | haiku |
| S-10 | 巡檢與協調者 setup：做一半再跑會接續；用標記找到改過名的；人設與執行期檔不含憑證；不留暫存檔；人設同步只改自己的區塊 | `I/supervisor/patrolsetup`、`I/supervisor/responder/persona_sync.go` | `D/supervisor_tests/setup.rs` 12 條、`D/supervisor_tests/responder.rs` 的 setup 段 | 中 | haiku |
| S-11 | codex 歷史：app-server 起不來、啟動逾時、回 `"error": null`、非 UTF-8 行，都是「沒有證據」；送出確認後子行程一定收掉；影子不起行程；關閉設定時不起 | `C/wire_codexhistory.go`、`I/lifecycle/codexrollout` | `D/runners/codex_history.rs`、`L/codex_history.rs` | 高 | haiku |
| S-12 | 共用主機上自己開的 shell pane 與探測 workspace 不當成別人的：登記在 `c.lcPoll.probes` 的不報、不清；登記消失後才算 | `C/wire_runners_owned.go` | `D/panes.rs`：`the_daemons_own_probe_workspace_is_found_by_id_not_by_label` | 高 | ember |
| S-13 | 遠端清理用實例名：兩個實例名不同時，只清自己根目錄下的 bot 目錄與回收區；未提供實例名時，清掃目標使用主實例的預設根目錄 | `C/wire_runners_hosts.go`、`I/runners/remotepurge`、`I/runners/remotetrash` | `D/runners/remote_purge.rs`、`B/remote_trash.daemon-tests-tests.rs` | 高 | ember |
| S-14 | grok 額度探測：中途取消也關掉探測 workspace；`agent_status` 沒有時當成還沒好；影子拒絕 | `I/runners/quota/herdrgrok.go`、`C/wire_runners_quota.go` | `D/runners/quota_grok_probe_tests.rs` 3 條 | 中 | haiku |
| S-15 | 停機與中斷的掛點：`StopPreview`、`RestoreAgyEcho`、`RecordDelivery`、`MarkRunExited`、`SweepStuckTurns` 各呼叫到同一顆服務；`RecordDelivery` 失敗時不當成已送達 | `C/wire_runners_peers.go` | `D/app_ports_p4.rs`、`D/runners/app_ports_p11.rs` | 中 | haiku |
| S-16 | supervisor 的啟動步驟：清舊睡眠標記失敗時回錯；協調者併回巡檢專案只做一次；`LiveActions` 在影子一律拒絕 | `C/wire_supervisor_boot.go`、`I/deploynow/exec.go` | `D/supervisor_tests/responder.rs`：`the_responder_folds_into_the_manager_project_but_keeps_its_own_directory` | 中 | haiku |
| S-17 | relay 清掃：依賴沒接齊時不加次數、不標 failed、不發告警；接齊後改派給副管理者與標 failed 各一條 | `C/wire_relay_sweep.go`、`I/runners/relay` | `D/runners/relay_requests.rs` 20 條、`D/runners/relay_deputy.rs` 9 條（剔除已翻的） | 高 | ember |
| S-18 | `go/2492b` 與 `go/2492-burn-opu-H-clau-10` 兩份守門測試內容重疊，比對後留一份合進來 | 兩條分支 | — | 低 | haiku |
| S-19 | 巡檢設定跟著 `[supervisor]`：九個欄位各給不同值，controller、health、responder 讀到的逐欄相同；`notify_max_attempts = 0` 夾成 1；直接手改檔案不生效、經 `Store.Update` 寫入後生效；檔案改壞時沿用記憶體那份。可參考 679d2826f 的測試，但它假設手改立即生效，不能照搬 | `C/wire_supervisor_sources.go`、`C/wire_supervisor.go` | `crates/am-supervisor/src/supervisor/incidents.rs` 的 `from_cfg` | 中 | haiku |
| S-20 | 關 pane 與 fleet operator 稽核：送出關閉後請求斷線，資料列與草稿仍清完；送出前斷線則不關。fleet operator 跨專案放行只記一行 log、欄位與 Rust 相同，同專案與被拒的不記，內容不含 token | `I/runners/reconcile/panes.go` 的 `CloseTracked`、`I/auth/rules.go` 的 `logFleetOperation` | `daemon/src/api.rs` 的 `log_fleet_operation` | 低 | haiku |

## 8. cut：切換與 muse

| 編號 | 要測什麼 | Go 位置 | 對照 Rust | 風險 | 建議 |
|---|---|---|---|---|---|
| C-1 | child 憑證、資料庫守門、`AM_GO_READ_ROUTES` 合在一起：路由沒列、守門沒過、兩者都沒過時帶 child 憑證都轉 Rust，且不吃掉 body；守門換池時進行中的請求讀到的是同一個池 | `I/deps/deps.go`、`I/deps/child.go`、`C/wire_shadow.go` | — | 高 | ember |
| C-2 | `AM_GO_READ_ROUTES` 對登記表裡每一條 GET 逐條比對：沒列的轉 Rust，列了的由 Go 回並帶 `X-AM-Served-By: go`。從登記表產生，新增 GET 自動納入 | `I/deps`、`C/cutover_test.go` | — | 高 | haiku |
| C-3 | 守門通過到 handler 用資料庫之間換檔：用 racepoint 固定行為——讀取可能讀到舊檔但不寫入，寫入在探測之後再核對一次會擋下 | `I/deps`、`I/db/watched.go`、`I/racepoint` | — | 高 | ember |
| C-4 | `/ws` 的開關與守門：沒列、守門沒過時轉 Rust；檔案或版本換掉時既有連線不會關（Rust 也沒有這條路徑）；由 Go 送 `/ws` 之前要先處理。等 S10（`go/s1-sup-wsgate`）合入再派 | `C/wire_events.go`、`I/eventbus` | `D/api/ws_shutdown_tests.rs`、`D/api/ws_limits_tests.rs` | 高 | ember |
| C-5 | 切換腳本用假的 `tailscale`／`systemctl`／`curl` 跑 `routes`、`to-go`、`to-rust`：失敗與中斷都自動改回；其他入口不受影響；Go 掛掉時能退回 | `scripts/ops/go-front/go-front.sh` | — | 高 | ember |
| C-6 | `cutover-diff` 補三種判定：整條 forwarded、部分 forwarded、略過標頭檢查時的 `no_go_sample`；假 Go 跟上 lineage 的轉發規則（重複或解不開的參數、非 UTF-8 id） | `godaemon/cmd/cutover-diff` | — | 中 | haiku |
| C-7 | muse 畫面樣本：把 Rust 的 `muse-1.4.28-*` 樣本接進 Go 測試——忙碌、攔路畫面、空框佔位字、回覆擷取；`ReadStyled` 失敗或格式不是 ansi 不可判成回合結束 | `I/composer/muse.go`、`I/lifecycle/poller` | `L/lifecycle/fixtures`、`B/capture/muse.rs` 13 條 | 高 | haiku |
| C-8 | muse 送字：貼上後等 300 ms 才按 Enter；等待中取消不按 Enter；其他 kind 不等 | `I/lifecycle/delivery` | `L/lifecycle/delivery.rs` | 中 | haiku |
| C-9 | muse hook：排隊訊息、遲到的 `UserPromptSubmit`、`Interrupt` 對到正確回合；遲到的 `Stop` 靠 `agm_user_text` 認回合；子 agent 與工具事件不動回合 | `I/muse/hook.go`、`I/lifecycle/hookproc` | `D/lifecycle_tests/hookrecv/muse_hook_tests.rs` 3 條、`L/hookrecv_tests/muse_tests.rs` 7 條 | 高 | haiku |
| C-10 | muse 啟動：參數順序、環境隔離、人設寫不進去拒絕啟動、影子目錄逾時或失敗只警告、hook JSON 超過 900 bytes 時寫檔由 shim 展開；遠端 shim 寫入失敗拒絕啟動 | `I/lifecycle/start`、`I/lifecycle/runwire/start_launcher.go`、`C/wire_hosts_muse.go` | `D/lifecycle_tests/muse_args.rs`、`B/muse_identity.rs` 10 條 | 高 | ember |
| C-11 | muse 登入失效提示與裝新版後重啟的反例：回覆只是引用那句話不提示；忙碌、有背景工作、版本相同或未知都不重啟 | `C/wire_muse_runs.go`、`I/lifecycle/loginprompt`、`I/runners/cliupdate/muse.go` | `B/login_prompt/tests.rs`、`D/runners/bulk_restart.rs` | 中 | haiku |
| C-12 | muse 預設帳號：沒有自己設定目錄的 muse 身份等同預設帳號；自己有目錄的落在自己的鍵 | `I/quota`、`I/muse/identity.go` | `B/muse_identity.rs`：`a_muse_identity_without_its_own_config_home_is_the_default_account` | 低 | haiku |
| C-13 | muse 長草稿（#2570）：畫面看得到的尾段與原文相符才按 Enter。樣本 `muse-1.4.28-draft-tall-wrap` 的 `.txt` 與 `.ansi` 在 `origin/fix/muse-long-composer`，複製到 Go 的 `testdata`，逐位元組相同。另含 tab 畫成空格、變體符號遺失、長串 `=` 折行三種 | `I/composer/muse.go`、`I/lifecycle/delivery/send.go` | `B/capture/muse.rs`：`visible_tail_matches_only_when_the_visible_rows_are_the_sent_tail` | 高 | ember |
| C-14 | muse 長草稿：看得到的尾段與原文不符時不按 Enter，回報沒送出，也不清掉使用者的字 | 同 C-13 | 同 C-13 | 高 | ember |
| C-15 | muse 長草稿：首列不在畫面時，composer 文字回「沒有」，不可回半截；框內的分隔線與選項文字不可判成權限確認 | `I/composer/composer.go`、`I/composer/muse.go` | `B/composer_parse.rs` 的 `composer_text`、`B/capture/muse.rs`：`a_draft_taller_than_the_viewport_with_rule_and_choice_lines_inside_is_not_unready` | 高 | ember |

## 9. 全域檢查與會過時的既有測試

| 編號 | 領域 | 要做什麼 | 位置 | 風險 | 建議 |
|---|---|---|---|---|---|
| X-1 | 共用 | 裸 goroutine 的 panic 會結束整個 daemon。fb050836e 有 109 處 `go func`（非測試檔），寫一條掃描測試：不在允許清單、又沒有 `recover` 的就紅；允許清單逐處附理由，分批清 | `godaemon/internal`、`godaemon/cmd` | 高 | ember |
| X-2 | 共用 | 整列讀取遇到壞資料：`db.ErrColumnDecode` 的四群呼叫端各挑一條寫測試——列表讀取是略過還是整個失敗，要和 Rust 的 `sqlx` 呼叫端一致 | `I/db/strict.go`、`I/lifecycle`（約 156 處）、`I/supervisor`（28）、`I/api/core`（11）、`C/`（7） | 中 | ember |
| X-3 | 共用 | 舊期望更新：斷言「還沒接」「缺項清單」「轉 Rust 次數」的測試改成現況，逐條確認是過時不是退步 | `C/wire_lifecycle_observe_test.go`、`C/wire_lifecycle_send_test.go`、`C/wire_lifecycle_turn_test.go`、`C/wire_lifecycle_run_test.go`、`C/wire_schedules_test.go`、`C/wire_events_test.go`、`C/wire_herdrrecovery_test.go`、`C/wire_runners_test.go`、`C/wire_hosts_conns_test.go`、`C/wire_loopnames_test.go`、`C/wire_share_test.go`、`C/wire_test.go` | 中 | ember |
| X-4 | bots | 同上，`api/core` 這邊：`TestBodiesRustWouldRejectStayWithRust` 與以轉 Rust 次數為準的期望 | `I/api/core/bots_s11_test.go`、`I/api/core/relay_routes_test.go`、`I/api/core/runs_test.go`、`I/api/core/messages_prompt_test.go` | 中 | haiku |
| X-5 | sup | 三條還在斷言「未移植」：`TestWhatIsNotPortedNeverReportsSuccess`、`TestTheTickRunsThroughTheLoopControllerAndNamesWhatItSkips`、`TestSupervisorRouteGroupOffGoesToRustAndOnIsServedByGo` 的最後一段 | `I/supervisor/supwire`、`C/wire_supervisor_test.go` | 中 | haiku |
| X-6 | misc | 設定三段從唯讀變成可寫：`owned_sections_test`、`sections_refuse_test`、`store_test` 的唯讀案例；`TestCompleteRejectsAnEndpointOffTheOfficialHost` 行為刻意相反 | `I/config`、`I/services/ai/claudeapi` | 中 | haiku |
| X-7 | misc | 路由登記表：沒 `Configure` 的 GET 會轉 Rust，`TestP2GroupNameTakesOverItsRoutes` 要求回 200，把這類列分開；補 `misc-writes`、`share` 到 `cmd/shadow-replay` 的群組清單 | `C/p2_wiring_test.go`、`C/p2_routes_misc_test.go`、`godaemon/cmd/shadow-replay` | 中 | haiku |
| X-8 | cut | muse 加入後的固定字串：探測腳本多 `MUSE_NO_AUTO_UPDATE=1`、額度快照多 `muse: null`、`ParseProbe` 多一項、kind 數量與版本指令字串 | `I/upstreamupdate`、`I/tools`、`I/quota` | 低 | haiku |
| X-9 | host | `hostcrud` 寫死沒有細節的 400 原文改成 axum 原文；預設遠端根目錄寫死的測試改成依實例名 | `I/api/hostcrud`、`I/runners/remotepurge` | 低 | haiku |
| X-10 | bots | `TestTheExecGetsOneSecondInsideATwoSecondRead` 高負載下會紅，改成比對絕對期限 | `I/lifecycle/remoterollout` | 低 | haiku |
| X-11 | auth | `TestChildCredentialsAreNeverVerifiedHere` 斷言的是舊行為，改成 B-1 的新行為 | `I/auth` | 中 | haiku |
| X-12 | cut | 重複參數與 Rust 一致：supervisor 六條清單、排程歷史、`translate-records`、`release-triage` 的已知欄位重複回 400 `duplicate field`，未知欄位重複照收，整數欄位空字串或超範圍回 400 原文；`panes` 的 `unowned` 與 outbox 的 `inline` 取最後一個。400 先於 404 | `I/api/c1`、`I/api/c6`、`I/api/c7`、`I/runners/supapi/read.go`、`I/api/outbox` | 中 | haiku |
| X-13 | 共用 | 方法不支援的共用 405：沒憑證 401；`agm_gate` 的 29 條路徑一般 bot 403 `role_required`、AGM 角色與使用者 405；`Allow` 為 `GET,HEAD,POST,PUT,PATCH,DELETE` 順序、body 空；`/api/session`、`/api/healthz`、`/relay/*`、`/hook/*`、`/build-slots/*`、`/ws` 不驗證；同路徑任一方法的群組沒開、或 `AM_GO_READ_ROUTES` 沒列到就轉 Rust；`PATCH /api/bots/update-restart` 回 405、不可改到 bot；已登記方法的 `PathValue` 與百分號編碼不變；影子模式未知 `/api` 路徑 404 | `I/deps/methodnotallowed.go`、`I/routes`、`C/shadow_http.go`；對照 `D/api.rs` 的 `router`／`auth` | 高 | ember |
| X-14 | 共用 | 契約檢查的小洞：`rustKnownCall` 把外層 router 的 `.merge(crate::…::routes())` 當成認得，但裡面的路由不會被解析；改成 `t.Fatal`。現在沒有這種寫法 | `godaemon/contract/rust_methods_test.go` | 低 | haiku |

## 10. 與 Rust 刻意不同：照 Go 現況寫測試

這些不是錯，測試要把 Go 的行為固定下來。lead 已在 2026-12-12 全部裁示。

| 領域 | Go 的行為 | Rust | 狀態 |
|---|---|---|---|
| 共用 | SQLite 忙碌回 503 `db_busy` | 502 `upstream` | 固定 |
| 共用 | 主機換代後舊 fence 在執行前就拒絕，包含清理剛開的 pane：不送 `pane.close`，記 WARN（含 pane 編號）並留給人看 | 沿用手上的連線跑完，剛開的 pane 也用舊連線去關 | 固定，測試見 L-25 |
| 共用 | 已開始的寫入、搬 pane、登入、安裝、用券不因請求斷線中止 | 斷線丟掉 future | 固定 |
| life | 指定的身份查不到、受限 bot 的 HOME 取不到就拒絕啟動 | 不帶身份照樣啟動、用空 HOME 進籠子 | 固定 |
| life | 遠端 agy 啟動時先預檢 hooks.json 與 settings.json 的合併結果。預檢失敗就不寫 dispatcher 或這兩份設定，bot 照常啟動 | 先寫 dispatcher，再依序合併兩份設定。安裝失敗時 bot 也照常啟動 | 固定，測試見 L-30 |
| life | agy 圖檔先就位再寫交易，失敗刪檔並重試 | 先提交再改名 | 固定 |
| life | 對帳的背景工作（recheck）關機時取消；已開始的寫入先完成或回滾 | 獨立執行到完 | 固定，測試見 L-48 |
| life | Claude 大型對話續接選單拒絕輸入框中的引文；每次 Down 後確認整份選單未變才繼續 | Rust 對照版只檢查選項與游標，可能誤認引文或切換後的畫面 | 固定，見 `TestSummaryResumeRejectsQuotedInputBeforeKeys`、`TestSummaryResumeStopsIfMenuIdentityChangesAfterDown`（#2488） |
| host | gh 裝置登入取得新裝置碼後才停止前一次輪詢；較早發出的請求若較晚返回，無法覆蓋已登記的新裝置碼 | 先停止前一次輪詢再取得新裝置碼 | 固定，測試見 `TestNewDeviceCodeReplacesTheOldPollOnlyAfterSuccess`、`TestLateDeviceCodeCannotReplaceNewerDeviceCode` |
| host | promote 關機時不收回也不放棄 intent，留給下次開機 | 收回 | 固定 |
| host | promote 補完遇到無 pane 的 starting run，在新 bot 鎖內收成 exited 再重啟；新 bot 鎖被占用，或 starting 已有 pane 時，按原退避等待不扣次數，上限 10 分鐘。逾時扣一次並重新起算，次數用完通知 AGM。補完領取時將期限延至至少一小時後，過期掃描不得用舊快照結案（見 `TestExpiredPromoteWaitsForRecoveryBudget`、`TestPromoteClaimInvalidatesStaleExpiryAndKeepsIdleTimeout`） | 把 starting 當作已啟動，直接退休 child | 固定 |
| host | `runtime_override` 非表、浮點欄位填入絕對值大於或等於 `2^53` 的整數均拒收；`nan` 拒寫 | 收下、整份重寫 | 固定 |
| host | 安裝 agy 的請求斷線後照樣做完（重新偵測與 NoteInstalled 仍各做一次），5 分鐘上限不變 | 斷線丟掉後續 | 固定，測試見 `TestAnAgyInstallKeepsGoingWhenTheRequestIsCanceled`（`internal/api/hostchain`） |
| bots | API bot 額度設定讀不到時保留請求、回 202 pending 與 request_id，不啟動或送件 | 沿用記憶體那份 | 固定 |
| bots | `relay_requests` 的日期溢位回 500 並記 log | 日期溢位時 panic | 負值在 Go 與 Rust 均採預設 7200 秒，見 B-18 |
| bots | 增聘建好 bot 後，角色／track／fork_from 用與請求脫鉤的 ctx 寫完；後兩步失敗回 409 `bot_created_member_setup_failed` 帶 `bot_id`、`name` 並說明不要原樣重送 | 斷線留下預設 `executor`；錯誤叫人重送又得 409 名稱已使用 | 固定 |
| bots | 轉成員收回失敗記 error log（含 bot id）；重送時設定檔同專案已有同一 id 就跳過新增、直接補做 DB 收回；失敗時只回滾本次新增且設定檔未變的項目，期間有任何修改就保留；id 只在別的專案時不跳過，照舊走新增 | 收回失敗無紀錄，重送永遠回 `member_config_failed`，只能手改設定檔 | 固定 |
| bots | 依賴沒齊時 503 先於 404（bots、projects、members、部分送鍵） | 404 | 固定，接齊後不再出現 |
| proj | 檔案或行程起不來、JSON 壞掉時的錯誤文字 | serde／os error 格式 | 固定，只比狀態碼與 reason |
| proj | git commit：`add -A` 開始後呼叫端斷線，commit 照樣做完；斷線檢查只留在 status 之後、add 之前 | 停在「全部暫存、沒有提交」，他人在同目錄的 commit 會把這批一起送出 | 固定，測試見 P-2 |
| proj | 本機 git 逾時先對行程群組 SIGTERM、寬限 5 秒再 SIGKILL（只對 git，經 ports opt-in 的寬限 context，共用 exec 預設不變） | 直接 SIGKILL，留下 `index.lock` 擋住之後所有的 git 寫入 | 固定，測試見 P-2 |
| proj | Commit／Push 開頭取一次主機 fence 整批沿用；中途換代由 exec port 的世代檢查擋下 | 每一步各拿一張新的 fence，換代後可能對新主機執行後續步驟 | 固定 |
| misc | 主介面與分享的靜態檔都只有 gzip；非 GET 回 404 | 有 brotli；405 | 固定 |
| host | promote 開機補完：已結束且 `agent_status='unknown'` 的 run 不算起過，啟動失敗後會再啟動一次 | 只看 ended_at，失敗那次也算起過、直接收掉 child | 固定，測試見 `TestPromoteRecoveryRestartsAfterAFailedStart` |
| host | promote 開機補完：新 bot 已真的起過就跳過 FinalizeStagedTranscript，直接退休 child 收尾，不蓋新 bot 已寫的對話 | 先同步複本再判斷起沒起過 | 固定，測試見 `TestPromoteRecoverySkipsFinalizeWhenTheNewBotAlreadyRan` |
| host | promote 先記 staging intent，發布前保存暫存 fd 的裝置與 inode。收回一律在原目錄以不覆寫改名保留主檔及整棵附屬目錄，名稱為 `<原名>.preserved-<ULID>`，不比較、不刪除、不改權限。身分不明或改名失敗留原地並重試，AGM 通知列出位置。掃描、resume、用量讀取跳過保留路徑 | Rust `fix/promote-undo-keep-2` 也改名保留 | 固定，見 `TestStageJournalBeforePublication`、`TestPreserveLateWritesAndReplay`、`TestPR5RecoveryPreservesOnceAndNotifies` |
| host | 手動與補完共用收回流程。記下 preserve 後，每次重播都在 child 鎖內 TryLock 原 new_id、停妥、移除設定並補 DB 軟刪。保留兩項、通知後才 abandoned | Rust `fix/promote-undo-keep-2`（450efc4bf）`daemon/src/promote.rs` 的 stop_and_remove_rollback_bot 在設定已刪但 DB 仍存活時回錯，無法自行補完。7ad7b86a7 已按 ID 補軟刪 | `TestPromoteRollbackResumesAtEveryBoundary` 模擬 8 個中斷點，換 boot 後重播兩次，再升級同一 child。含鎖衝突、autostart、同名不同 ID、通知後原位另建檔案。`TestRollbackRechecksActiveAfterStop` 驗證仍在跑就留待重試 |
| host | Go 和遠端 Python 逐層比對非空原名加完整 `.preserved-<26 碼 ULID>`，首碼限 0–7。合法的 `.preserved-work` 設定路徑可掃描及續接 | Rust 450efc4bf `crates/am-base/src/transcript_read.rs` 使用 ulid 1.2.1 解析，未擋首碼大於 7 的溢位值，與其 Python 判斷不同。7ad7b86a7 已限制首碼 | `TestGoAndPythonPreservedComponentsAgree` 共用 14 例，另見 `TestResumeAcceptsOrdinaryPreservedSubstring`、`TestResumeRejectsPreservedRecordedPath` |
| host | 啟動時 ping 不到 herdr：Go 不退出，走重連（`Reconnect`）等連線回來；Rust 直接退出。版本刷新在 live 也會 ping 設定的 session | Rust `daemon/src/serve.rs:109-121` ping 失敗即 Err 退出（非 Windows） | 固定，測試見 `TestLiveHerdrVersionRefreshPingsTheConfiguredSession` |
| misc | 沒有上游時（影子模式）前端路由（重新整理 `/settings`、`/bots/<id>`）回 `index.html`；`/api`、`/ws` 回 404；`/hook`、`/internal`、`/relay`、`/build-slots` 不回 `index.html` | Rust 的 SPA fallback 對這些路徑也回 `index.html` | 固定，測試見 `standalone_test.go` |
| host | herdr integration 自動安裝關機：同一台主機裝完一家後、裝下一家之前已取消就停；已開始的那一家做完；沒開始的那家不記成失敗也不記已試過，下次開機再裝 | 沒有取消點，整輪裝完 | 固定，測試見 watch_shutdown_test.go |
| life | 更新 CLI 設定檔時，讀得到內容但查不到檔案屬性就放棄寫入 | 照寫，權限用 0600 | 固定（較保守） |
| proj | PATCH `handed_off_to` 或 `role_policy` 帶 `null` 會清除，並檢查權限；收回後排立即對帳 | 修正合入前把 `null` 當作未提供；修正後收回時排對帳 | 暫時不同，見 #2574 |
| host | 對帳或 herdr 維護收尾遇到同一 child 有未完成的 promote intent，或仍受 promote 保護，就保留 child 與草稿；即使 intent 失敗、回滾或已清掃，仍保護被停下來等待接續的 child，退休交易內也複查 | 直接收掉 child | 固定，測試見 `TestReconcileKeepsChildWithOpenPromote`、`TestRetireRechecksPromoteBeforeWriting`、`TestHerdrMaintenanceCloseKeepsChildWithOpenPromote`、`TestPromoteRollbackKeepsTheDraftThroughReconcileAndCanBeResent`、`TestFirstPromoteOfStoppedChildKeepsDraftThroughReconcileAndCanBeResent` |

## 11. 等 Rust 建置恢復才能做

| 編號 | 要做什麼 | 位置 | 風險 | 建議 |
|---|---|---|---|---|
| R-1 | 對真 Rust 跑 `contract/run-p2-contract.sh`，版本要相符；先前用較舊的 Rust 測試檔跑，`TestP2WritesMatchRust/groups-on` 紅，原因未確認 | `godaemon/contract` | 高 | ember |
| R-2 | `cutover-diff/run-isolated.sh` 從沒執行過，跑出 25 條 GET 的統計；`X-AM-Served-By` 已在，不要帶 `--test-skip-served-by` | `godaemon/cmd/cutover-diff` | 高 | ember |
| R-3 | 完成：真 Rust `ConfigStore::update` 產的 1,584 筆寫回（36 份設定 × 44 種改動），Go 保留的註解、未知鍵與內容要和 Rust 一樣；已知差異逐筆列在測試的 `goldenKnown`、`goldenHeaderComment`，多一項少一項都會紅 | `I/config/rust_write_golden_test.go`，產生器 `I/config/testdata/rust_write_gen.rs` | 高 | — |
| R-4 | 完成：真 axum／serde_json／ferrous-opencc 產的 455 筆，Go 逐字相同 | `I/api/axumjson/rust_golden_test.go`，產生器 `I/api/axumjson/testdata/rust_golden_gen` | 中 | — |
| R-5 | 完成：用 Rust `9cba06c51` 重產 321 筆，與現有黃金檔逐位元組相同 | `I/muse` | 中 | — |
| R-6 | 影子回放 `go/2528-burn` 的情境跑一輪，差異逐條歸因 | `godaemon/cmd/shadow-replay` | 高 | ember |
| R-7 | muse 包裝 `muse.sh` 不與 Rust 那份逐位元組相同：Go 版刻意多了 `am_run_env` 憑證強化（6d20094ea，lead 2026-12-12 裁示保留）；不再做逐位元組比對，Rust 版合進主幹後另行核對（#2561） | `I/herdrshim/assets/muse.sh` | 中 | haiku |

## 12. 整理時發現、不是測試能補的

| 項目 | 現況 | 位置 |
|---|---|---|
| `[golden]` 錄製設定 | 開發用途，Go daemon 刻意不接 `record_dir`、`redact_content`、`trace`；Rust 開機會依設定啟用。Go hook 的環境變數錄製另有接線 | `I/config/section_golden.go`；Rust `daemon/src/serve.rs` |
| 重置券防重紀錄 | 待確認券與冪等鍵只存在行程記憶體；daemon 重啟後紀錄歸零，再次按下時無法沿用先前的防重資訊 | `I/api/quotaapi/writes.go` |
| 遠端清理收到空字串或空白實例名 | 不拒絕：空字串落到預設根、空白拼進路徑。正常啟動只會產生有效名稱，Rust 底層相同 | `I/hosts/hosts.go`、`I/runners/remotetrash` |
| 認領 intent 只看開機代號不同 | 認不出另一個行程是否還活著；兩個正式 daemon 共寫同一個 DB 會互搶，切換時要確保只有一個寫入者 | `I/intents/sql.go` |
| 搬主機用的回滾腳本在 Rust 分支 | Go 切換不需要它（#2574） | `fix/2574-project-null` |
| promote 保留檔沒有自動清理 | `<原名>.preserved-<ULID>` 可能包含後續寫入的對話，需依通知位置人工確認。舊待辦若缺身分，原件不動且記 WARN | `internal/runners/promote/preserve_unix.go` |
| 啟動時 daemon 被殺，留下空 pane | herdr 已開 pane、DB 還沒寫入 `pane_id` 時，補完會再開一個 pane。第一個 pane 尚未啟動 agent，因此只會起一個 agent。Rust 相同 | `internal/lifecycle/start/flow.go:549–567` |
| codex app-server 吐出非 UTF-8 行之後又回合法回覆 | Go 跳過壞行、採信下一行；Rust 在壞行就停，判為沒有證據。只在輸出壞掉時發生 | `I/lifecycle/codexrollout/history.go` |
| `[supervisor]` 設定不能經 `Store.Update` 寫入 | Go 回 `ErrUnportedRewrite`，Rust 可寫；目前沒找到使用者走得到的寫入路徑，手改檔案不受影響 | `I/config/store.go` |
| 子 agent 路徑表把 `GET /api/session` 標成放行 | 實際回 403 `user_only`，與 Rust 一致；只是表標錯 | `I/deps/child.go` |
| 子 agent 寫入未登錄的 `/api` 路徑 | Go 不自己拒絕，轉給 Rust 回 403；切掉 Rust 後要確認仍是拒絕 | `I/auth/child.go` |
| 花費查詢失敗時按零計算 | 花費上限檢查會放行；是原有行為，不是本次改動 | `I/apibot` 的 `apicap.go` |
| 遠端安裝 codex hook 時同時撤回 Stop 信任 | 讀完信任後、寫 `hooks.json` 前撤回，observation hooks 仍可能裝上；它們有自己的信任，再撤回一次即可（Stop 未信任時自動安裝不會裝回） | `I/lifecycle/clihooks/codex_remote.go` |
| 不覆寫改名退路的「還原也失敗」沒有直接測試 | 行為與 Rust 相同（還原失敗保留備份）；要測得在產品碼加注入點，複審認為不值得 | `I/transcriptstage/stage_unix.go` |
| pane 編號被重用 | herdr 重啟後、對帳之前，搬 pane 與關 pane 可能動到別人的 pane；Rust 與 Go 都有，開在 #2571 | `I/lifecycle/stop/stop.go`、`I/runners/reconcile/panes.go` |
| `[supervisor]` 低於下限的警告會重複 | `config.Store.Get` 每次重新解析，`notify_max_attempts` 或 `responder_max_backoff_secs` 設得低於下限時，巡檢每一輪都印一次警告；Rust 只在載入時印。功能不受影響 | `I/config/section_supervisor.go` 的 `clamp` |
| 正式 herdr 的呼叫時限 | 關 pane、送鍵、搬 pane 在送出後已脫離請求，靠 herdr client 每次 15 秒的上限收尾。目前只有重播與測試用的 `HerdrPort`；接正式實作時要沿用這個上限，否則會沒有時限 | `internal/herdr` 的 client |
| 改專案路徑時 daemon 中途被殺 | 設定檔已是新路徑、DB 還是舊的，重送同一個 path 回 200 但不補。Rust 與 Go 都有；要補得先記一筆 intent，第一階段不做。使用者斷線造成的那種由 `go/s1-q7-project-detach` 修掉 | `I/api/core/projects.go` 的 `patchProject` |
| 寫入與還原都逾時 | 搬移專案或投影失敗後，還原有獨立的 30 秒期限。還原也逾時時，設定與資料庫可能不一致，重送相同路徑也可能略過未完成的搬移。[#2577](https://github.com/Eden-Sun/agents-manager/issues/2577) | `I/api/core/projects.go`、`I/projection/projection.go` |
| 等待設定鎖無法取消 | 等待 `s.mu` 時不會檢查期限。若前一筆寫入卡住，後一筆可能超過期限仍持有 bot 或投影鎖。[#2577](https://github.com/Eden-Sun/agents-manager/issues/2577) | `I/config/store.go`、`I/config/change.go` |
| 多步寫入只完成一部分 | 修改 bot 時可能已更新 primary，設定寫入卻逾時。增聘成員時也可能已建立 bot，卻尚未設定角色或分支來源。[#2577](https://github.com/Eden-Sun/agents-manager/issues/2577) | `I/api/core/bots_patch.go`、`I/api/core/members.go` |
| 兩層捷徑指向還不存在的設定檔 | 更新時第二層捷徑會被換成普通檔；Rust 寫入前會再解析一次，兩層都保留。很少見，之後補 | `I/trust/store.go` 的 `UpdateFile` |
| API bot 送達未確認的警告沒有原因 | log 印 `error=""`，Rust 印錯誤種類；送件行為不受影響。`Error()` 只回 `Reason`，這種錯誤只填了 `Kind`；改的時候補一條斷言 log 有種類的測試 | `I/lifecycle/prompt/orchestrate.go` 的 `APIPromptError.Error` |
| API bot 花費上限設定持續讀不到 | 請求一直 pending，不通知派工者；[10 分鐘上限 #2576](https://github.com/Eden-Sun/agents-manager/issues/2576) 切換前不做 | `I/runners/relay/requests.go` |
| Claude 總花費上限是軟上限 | 上限在送出前檢查，同時進行的幾個回合可能一起超過一點。與 Rust 相同，使用者 2026-12-12 決定不改 | `I/apibot/runner/journal.go` |
| 收回專案後立刻又移交 | 對帳已讀到「未移交」的快照，移交才完成，這一輪仍可能清掉該專案的 workspace 對應或動到它的 pane。Rust 與 Go 都有；要同時改兩邊，第一階段不做。收回後等對帳跑完再移交即可避開 | `I/runners/reconcile/hostpass.go`、Rust `daemon/src/reconcile.rs` |
| 串流事件裡重複鍵蓋掉超出範圍的數字 | 供應商回傳 `[{"x":1e999,"x":0}]` 這種壞掉的 data 行時，Go 略過並算成功，Rust 回 502。要上游回應本身壞掉才會發生，記下不擋 | `I/services/ai/claudeapi/stream.go`、`I/serdejson` |
| 不存在的 `/assets/*` 回首頁 | 換版後舊分頁抓舊雜湊資產會拿到 index.html。Rust 現在相同 | `I/server/server.go` 的 `webHandler` |
| Go 單獨服務時分享網址落到主介面 | 主埠的 `/s/<token>` 走 SPA fallback（沒看到資料外洩）。第一批切換仍由 Rust 回；單獨模式上線前要改成交給分享服務或 404 | `I/server/server.go` 的 `webHandler` |
| 未合的測試分支 | `go/2499-cclass-parse-tests`（只有測試）、`go/2528-burn`（回放情境）、S-18 的兩條分支 | origin |
| 設定檔黃金檔的三種清除沒測到 | `external_clear`、`dispatch_on`、`model_clear` 沒有「原本有值」的輸入；下次重產黃金檔時補 | `I/config/testdata/rust_write_cases.json` |
| 設定回滾時並行手改被舊政策蓋掉 | 投影失敗而回滾時，若使用者同時手改 `role_policy`（改成空物件），回滾會用舊政策覆蓋該改動。需要投影失敗與並行手改同時發生，機率低；記下不擋 | `internal/api/core/projects.go` |
| 預覽手動關閉等鎖過久 | 等鎖太久時，pane 已關閉仍回 `preview_stop_failed`，並留下舊的預覽紀錄；畫面顯示失敗，實際上已停止。記下不擋 | `internal/preview/service.go`（`preview_stop_failed`，約 560、772 行） |
| Console 餘額暫存檔清理範圍過寬 | 清理會刪掉與暫存檔同樣命名樣式、超過十分鐘的使用者自建檔案或目錄。細節見工單 | `internal/services/ai/consolebalance/state_files.go` |
| 影子模式的憑證處理 | 影子模式下的憑證處理與正式環境有交會。修正憑證處理尚未併入 stage1，見第 13 節（細節見工單） | `internal/auth/principal.go`、`internal/shadow/` |
| macOS 無 kqueue 時本機 git 逾時只殺首領行程 | 沒有 kqueue 時，逾時只殺首領行程，子行程可能殘留。記下不擋 | `internal/hostexec/run.go`、`internal/hostexec/proc_unix.go` |
| agy 複本清理的失敗路徑（切換後再做） | 複本失敗後不補刪、不補登記；鎖定快照隨請求取消；身份讀不到時清掃改看預設帳號目錄，只刪該登記 id、不動別的檔，但找不到即註銷登記，身份目錄裡多留一份複本；「先登記再複製」未做（要改資料表） | 分支 `go/s1-schedules-fix`（`6468d4278`）、`internal/agycopy/agycopy.go` |
| bot 軟刪除後同主機仍讀 agy 工作階段 | bot 軟刪除後，同主機仍會讀取 agy 工作階段；Go 與 Rust 相同 | `cmd/agents-managerd-go/wire_lifecycle_sendrest.go:123` |
| 建置主機舊格式密碼切換後要重新輸入一次 | 切換到 Go 後，建置主機舊格式的密碼記錄認不得，要重新輸入一次；屬一次性動作，不是錯誤 | `internal/api/buildremote/put.go`、`internal/cmd/remotecargo/auth.go` |
| 兌換券：呼叫 consume 後、刷新額度前換版 | 兌換已成功，但快取仍顯示有券。換版後重新開機，待確認券與冪等鍵只在記憶體，可能再兌一次；被擋的 bot 也因 `resumeHeld` 尚未執行而沒被喚醒。Rust 相同，不改 | `godaemon/internal/api/quotaapi/writes.go`：consume 297 行、刷新 321 行、`resumeHeld` 327 行 |
| 付費返回壞格式、同時關機取消時，失敗紀錄不寫 | AI 審查分析拿到無法採用的回覆，且 ctx 已取消，就不寫「失敗」紀錄；重啟後會再打一次付費 API。正常取消（沒有付費回覆）行為不變。記下不擋，比照付費成功的落帳另行處理 | `internal/services/ai/review/run.go` 的 `run` |
| 首次譯文品質不合格、同時關機取消時，回錯誤且不寫快取 | 不再做品質重試；若第一次譯文就不合格，不寫拒絕標記，已記帳的那次付費不會換成快取，使用者重按會再付一次。首次合格的譯文仍會寫快取 | `internal/msgtranslate/translate.go` 的 `upstream` |

## 13. 上正式環境前必須合入

合入 `go/stage1` 後把該列刪掉；切換前這張表要是空的。

| 項目 | 不修的後果 | 分支 |
|---|---|---|
| 子 agent 在正式模式的授權與本地處理 | 子 agent 的請求仍轉 Rust、授權沒在本地判；子 agent 唯讀與 user_only 路由的守門在正式模式不完整（影子測不到） | `go/s1-live-authz` |
| 停機期間完成的回覆遺失、relay 路由不通、建資料夾被拒 | 停機期間結束的回合開機後被標失敗、回覆遺失；relay、子 agent 登記、憑證輪替在正式模式不通；遠端選目錄時新建資料夾被拒；認領的子 agent 沒有工作目錄 | `go/s1-live-l2-fixes` |
| 主機與外部存取、ws 撤銷 | Console 餘額輪詢未登記、遠端額度快照缺 SSH 探測、開機對帳與 herdr 版本沒接上，ws 撤銷未接（影子測不到） | `go/s1-live-hostgaps` |
| 專案功能正式模式 | 附件、專案共用資料夾的所有權檢查、管理 session 接線在正式模式不完整（影子測不到） | `go/s1-live-projects` |
| 遠端 bot 端到端未驗 | 遠端 outbox、附件上傳、遠端 exec／herdr／events 的接線已寫但沒有端到端驗證，遠端 bot 在正式模式是否能用未知 | `go/s1-live-remote` |
| 付費返回後關機未落帳 | 付費返回後若在落帳前關機，落帳與寫快取會被取消，付費回應遺失而重打；API bot 關機時不等待 | `go/s1-live-paid-persist` |
| 啟動復原與設定點未呼叫 | 開機不收尾被中斷的判斷與更新（`judge.SettleInterrupted`、`cliupdate`／`updatechain.RecoverAtStartup`）；拖延中的 hook 脫水列不進 incident 狀態 | `go/s1-live-setters` |
| 換版／退回腳本（須先改成測試不可能碰到 7788） | 換版與退回的引擎選擇、健康檢查、一鍵退回到 Rust 未接，正式切換與退回無法安全執行 | `go/s1-live-deploy` |
