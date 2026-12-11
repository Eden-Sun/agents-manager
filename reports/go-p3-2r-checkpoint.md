# go-p3 P3-2r：Gate 1 檢查點（#2504）

## 結論

| 指標 | 數值 |
|---|---|
| 回放樣本 | claude 17、codex 4、agy 8、grok 4，共 33 個 `POST /hook/{provider}`（31 個進 inbox、2 個 agy StatusLine 直接處理） |
| 比對單位 | 157（HTTP 33、DB 有變動的列 59、WS 事件 65；另有 13 列兩邊都沒動） |
| 原始 diff_rate | **22.93%**（36/157）：Gate 1（≤ 5%）**未過** |
| 扣掉已歸因差異的 diff_rate | **0.00%**（0/157） |
| Go bug | 本次樣本**未發現**：36 個差異全部是缺接線 |
| HTTP | 33/33 一致（`{"stored":true}`／StatusLine 回 `{}`） |
| DB | 59 列：58 列一致，1 列缺（缺接線） |
| WS | 65 則：30 則一致（message_added 16、turn_updated 14），35 則缺（缺接線） |

原始 diff_rate 沒過，原因全是 Go 這邊還沒有的投影與 Host 埠（`bot_status` 投影、`turn_progress` 輪詢、`quota_cache` 撞限寫入）。
lifecycle 核心路徑本身已對齊：hook 收件分流、turn 開關與結算、訊息寫入、中斷收尾、compaction 標記、agy 子代理與 StatusLine、codex `agent-turn-complete`、grok 取消。
測試把這 36 個差異逐項列成已知清單。清單外只要多出任何差異，或清單內的差異消失，測試就紅。

## 樣本怎麼來（真實 Rust 錄製，不含憑證與 DB 複本）

`scripts/ops/shadow-record-lifecycle.py` 用 release 版 Rust daemon（`[golden] trace=true`）在 `mktemp` 沙盒裡錄一份：

1. 沙盒 HOME 起一個真 herdr server，開 4 個 workspace，各跑一個 stub agent（把 `/bin/cat` 複製成 `claude`／`codex`／`agy`／`grok`，讓 herdr 認得 agent 種類）。
2. config 宣告 1 個專案、4 顆 bot，先開機同步 bots，再停機用 sqlite 插 4 個指向那些 pane 的 running run，避免開機 reconcile 把它們收掉。
3. 開錄：依序 POST 33 個 hook。payload 的鍵型取自正式 DB `hook_events` 的真實事件（只讀鍵名與型別，不拿內容）；grok 的鍵型照 `classifyGrok` 與 grok 1.0.46 fixture；文字一律中性。
4. 每個 hook 等 inbox 處理完再送下一個，最後 SIGTERM 讓 recorder 寫出 `expected_final.sqlite3`。
5. 輸出轉成純文字：`trace.jsonl`，加上 `init.sql`／`expected.sql`（逐列 INSERT）。沙盒路徑換成 `/shadow-rec`，`bots.hook_token` 換成常數，trace 的 `x-am-bot-token` 由 recorder 自己遮成 `[REDACTED]`。沙盒結束後整個刪除，repo 裡沒有任何 sqlite 檔。

fixture 放在 `godaemon/internal/lifecycle/hookproc/testdata/shadow/hooks/`。重錄指令：

```sh
python3 scripts/ops/shadow-record-lifecycle.py --out <dir> \
  --rust target/release/agents-managerd --herdr ~/.local/bin/herdr
```

錄製時 Rust 把 `transcript_path` 判定為不允許（沙盒裡沒有那些檔）。所以這份樣本覆蓋的是「hook 本身帶的內容」那條路，不經 transcript 補讀。

## 回放怎麼做

`TestShadowReplayOfRecordedHooks`（`internal/lifecycle/hookproc/shadow_test.go`）流程：

- 用 `testdb.Fresh`（`schemaguard/fresh.sql`，與 Rust release schema 逐字相同）加上 `init.sql` 組出 `init.sqlite3`、`expected_final.sqlite3`，再交給 `shadow.Run`。
- driver 對每個 `/hook/*` 照 Rust `runners/hookrecv.rs::receive` 走：
  - 先過 `hookrecv.AdmitHook`。StatusLine 直接拿 bot 鎖跑 `Processor.ProcessLocked`，回 `{}`。
  - 其餘 hook 走 `hookinbox.Accept`，再依序 `ProcessFor` 和 `MarkDone`（對照 `hook_inbox.rs` 的逐 bot 排空）。
- 寫入路徑全用真的 Go 套件：`hookproc.Processor`、`hookinbox`、`stop.Service`（中斷收尾），WS 事件經 `messages.WireMessage`／`WireTurn`。`db.SetNowFunc` 接到回放時鐘。
- 只寫 shadow DB（`OpenShadowRW`），不碰正式 7788。

### shadow 引擎新增的兩個選項（`internal/shadow/ulidrefs.go`）

- `RemapULIDRefs`：原本新 ULID 只在同一張表裡、按排序配對，不改寫跨表參照，例如 `messages.turn_id`、`turns.source_event_id`、WS payload 裡的 id。現在先依內容配對：先求簽章完全相同，剩下的再依序配。跨表參照換成同一個佔位符後重算三輪，DB 與 WS 共用同一份配對。
- `TimestampSlackMS`：Rust 的 hook 是 inbox worker 非同步處理，寫入時間比 HTTP 回應晚幾十 ms。白名單欄位與 `_json` 欄位內的 RFC3339 字串，相差在容許值內就算相等。本測試設 500 ms，錄製時兩個 hook 間隔至少 800 ms，所以不會蓋掉順序錯。
- 守門測試：`TestRemapULIDRefsPairsRowsAcrossTables`（ULID 順序對調仍一致、不開選項會紅、改一則回覆仍只報一列）、`TestTimestampSlackOnlyCoversWhitelistedColumnsWithinBound`。
- 改壞驗紅：把 `complete.go` 的 assistant 回覆多加一個空白，回放多出 3 種差異（DB content、WS message_added 缺／多），測試紅。

## 差異清單與歸因

| # | 差異 | 數量 | 歸因 | 收斂路徑 |
|---|---|---|---|---|
| 1 | WS `bot_status` 缺 | 30 | 缺接線：Go 沒有 bot_status 投影（`ReplayEventSink.BotStatusChanged` 是空的），測試的 Host 也只記錄不送 | 移植 Rust `bot_status` 投影（run＋快取＋撞限＋背景工作），接到 `eventbus.Sink.BotStatus`，回放 Host 改走它 |
| 2 | WS `turn_progress` 缺 | 4 | 缺接線：`Host.ArmProgress` 是假的，`lifecycle/poller` 沒接 | 回放接上 `poller.Progress` 與回放時鐘 |
| 3 | DB `quota_cache` 缺一列（claude 撞 5 小時限） | 1 | 缺接線：`Host.MarkClaudeLimitHit` 是假的 | 接上 `quota` 的 limit-hit 寫入（P3 quota 段） |
| — | `runs.agent_status_since` | 1 | 已知差異（不計入）：schema trigger `runs_agent_status_since` 用 SQLite `strftime('now')`，兩邊都是牆鐘，回放無法重現 | 不收斂；`IgnoreDBColumns` 明列 |
| — | `supervisor_inbox`／`supervisor_roles` 各一列、WS `supervisor_health` | 3 | 已知差異（不計入）：Rust 開機背景（supervisor seed、host 告警），與 hook 無關 | 不收斂；`IgnoreDBTables`／`BackgroundWSEvents` 明列 |

這輪過程中修掉的差異。都是回放接線或比對器的問題，不是 Go 產品碼的 bug：

| 曾出現的差異 | 原因 | 處理 |
|---|---|---|
| hook_events／turns／messages 大量錯位 | 新 ULID 只在單表依序配對 | 新增 `RemapULIDRefs` |
| 時間欄位全錯 | Go 寫入走 `db.Now()` 牆鐘 | driver 接 `db.SetNowFunc(env.Clock.Now)`（與 P2 driver 相同） |
| agy `state` 多存兩列 | driver 一開始所有 hook 都進 inbox；Rust StatusLine 不進 inbox | 改走 `AdmitHook` 分流 |
| Interrupt 之後 turn／訊息錯位 | 中斷用假實作 | 接上真的 `stop.Service` |
| `runs.transcript_path` ×4 | 測試 Host 允許 `/shadow-rec` 路徑，Rust 判定不允許 | 回放 Host 不放行 |

## 收斂路徑（Gate 1 原始 diff_rate ≤ 5%）

1. 移植 `bot_status` 投影並接進回放：扣掉 31 單位後剩 5/157 = 3.2%，原始值就過 Gate 1。
2. 接 `poller` 的 `turn_progress` 與 quota limit-hit：歸零。
3. 等 P3 組裝根（正式的 `hookproc.Host`／`stop` 依賴）完成後，把 driver 從測試搬進 `internal/shadow`，掛上 `cmd/shadow-replay --driver lifecycle`，讓正式 golden bundle 也能直接回放。目前 driver 依賴 hookproc 測試裡的 fake Host，所以留在測試內。
4. transcript 路徑樣本：已完成（見下節）。

## 沒做到的

- 原始 diff_rate 仍未過 Gate 1（測試假 host 20.71%，真接線 34.08%），要等 #2537、#2540、W1D poller。
- 錄製腳本需要本機有 release 版 Rust daemon 與真 herdr，CI 不重錄，只回放已提交的 fixture。

## transcript 讀取路徑（段四）

錄製沙盒現在照 CLI 的寫入順序，把 transcript 檔寫進 Rust 允許的 roots：

- claude：`~/.claude/projects/-shadow/<sid>.jsonl`，格式照 2.1.341 的 user／assistant 行。
- codex：`~/.codex/sessions/2026/12/10/rollout-*.jsonl` 的 `response_item`。
- agy：`~/.gemini/antigravity-cli/brain/<sid>/` 的 `USER_INPUT`／`PLANNER_RESPONSE`。
- grok：Rust 沒有 roots，兩邊都拒收，維持現狀。

另加兩個沒有 submit 的 claude Stop。它們在 transcript 裡的起源分別是 human 與 `<task-notification>`。

每一步寫入另存成 `transcripts.jsonl`，欄位為 `before_hook`、`path`（相對沙盒根）、`line`（含 `/shadow-rec` 佔位）。回放時，在第 n 個 hook 之前寫入 `before_hook == n` 的行；佔位換成暫存根目錄。

回放 Host 的 `TranscriptAllowed`、`LocalTranscriptAllowed`、`LocalCodexHome` 改用真的 `transcriptread.AllowedFor`／`LocalAllowedFor`，roots 對齊 Rust `trusted_roots_for`。`stop.Service` 的 `TurnSupport.LocalTranscriptAllowed` 也接同一個判斷。

| 量測（測試假 host） | 值 |
|---|---|
| hook | 33（HTTP 35/35） |
| DB | 66 列，65 一致 |
| WS | 68 筆，34 一致 |
| 原始 diff_rate | 20.71%（35/169） |
| 歸因後 | 0%（bot_status×30、turn_progress×4、quota_cache×1） |

- Rust 這輪讀了 13 次 transcript（`transcript_snap` read_tail）。
- 兩邊的 `runs.transcript_path` 都對齊。
- 改壞驗紅：Go 拒收 transcript 路徑時，多出 3 列 `runs.transcript_path` 差異，測試轉紅。
- 兩個外部回合（cp-5、cp-6）的 user 訊息，Rust 與 Go 都沒有補。原因：補讀只在 `completeInFlight` 處理「external 且沒有 user 文字」的進行中回合時才觸發，而這兩個 Stop 前面沒有 submit，走的是 `insertCompletedExternal`。補讀的覆蓋見段七。

## 真接線回放（段五，臨時整合樹，不 push）

整合樹以 origin/main a52fafb3a 為底，依序合入：

| 分支 | 合入的 head |
|---|---|
| go/2517 | 8341e2187 |
| go/2518 | 94959e76b |
| go/2519 | 76f83d67c |
| go/2520 | 61eabe4f7 |
| go/2529 | f2cbe7a8e |
| go/2530 | 35d33095f |
| go/2526 | c6c6a31bb |
| go/2504 | 段四 |

衝突處理：

- 2519、2530：`docs/GO-DAEMON.md`、`scripts/ci-rules.tsv` 取聯集。
- 2519／2520 的 `wire_events.go` `pendingEventInputs`：取兩邊都還列著的 key。
- 2520 的 reconcile／`HerdrProcessInfo`：取 2520（對齊 main 的 Argv 版）。
- 2517 新版的 `wire_ports.go`：取 2517。

合完 `go build ./...`、`go vet` 通過。driver 原始碼另存在 `reports/go-p3-2r-wiring-driver.patch`，套在整合樹的 `cmd/agents-managerd-go` 即可重跑。

### 組裝結果：`buildCore` 組不出 `hookproc.Processor`

`buildCore` 本身會成功：`validate` 放行，因為缺口都登記在 `pendingPorts`／`pendingEventInputs`。但 `lcObs.hooks.runtime()` 回「lifecycle observe 尚未接齊」，缺 24 個 peer。缺口如下，這份就是各接線單的待辦。

**A. 服務已在 core 裡、只差登記到 `obsPeers`（9 項）**

這 9 項型別都相容，我在 driver 裡直接指派就能通過編譯。

| peer | 已存在的實例 | 該由誰登記 |
|---|---|---|
| interrupts | `c.lcRun.stop` | W1A #2518 |
| background | `c.lcRun.counts` | W1A #2518 |
| alerts | `c.lcRun.alerts` | W1A #2518 |
| loss | `c.lcRun.start` | W1A #2518 |
| keepWarm | `c.lcTurn.keepWarm` | W1E #2530 |
| cacheClock | `c.lcTurn.ledger` | W1E #2530 |
| queue | `c.lcSend.send.Queue` | W1B #2519 |
| nudges | `c.lcSend.send.Nudger` | W1B #2519 |
| owed | `c.lcSend.send.Owed` | W1B #2519 |

同一類的還有 `runwire.Peers`：Messages、Poller、Queue、Prompt、AgyBusy、Compacting 都已有實例，但 `lcRun.peers` 沒接。`runGaps` 把 `peers.Messages` 記在 W1D #2529。沒接時，中斷的 `message_added`、`turn_updated` 不會送出，量測上多 2 單位。

**B. core 裡沒有實例（15 項）**

| peer | 負責單 | 備註 |
|---|---|---|
| hosts、sessions、identities、hostHomes、tools、`rt.PaneProbe` | W6 #2525 | hostauth.Manager、各主機 session、identities、tools 快取都還沒進 core |
| reconcile、limits、quotas、quotaIDs | W2 #2521 | `reconcile.Runner`、`quota.Store` 單一實例、`ClearLimitHitForBotIfOlderThan` |
| claims | W1D #2529 | `judge.CollisionSpawner` 沒有 `CheckClaimCollision`，要 adapter |
| agyBusy | W1D #2539 | `agybusy.Tracker` 單一實例 |
| notices | W1B #2519 | `delivery.CodexNotices` 沒有 `ScheduleCodexNoticeCapture`，要 adapter |
| relays | W1B #2519 | `agentrelay.Store` 單一實例 |
| blocked | W1A #2518 回報的地基缺口 | pending_question 的 blocked reason 表 |

### 補齊後量測

B 類用最小替身補（固定 host 世代、`LocalHome` 指向沙盒、其餘 no-op），A 類與 runwire peers 用 core 裡的真實例。clock、herdr 透過 `newRuntimeSet` 的臨時 hook 換成回放版；這個 hook 只在整合樹裡。

| 量測 | 值 |
|---|---|
| hook | 35（HTTP 35/35） |
| DB | 66 列，61 一致 |
| WS | 78 筆，22 一致 |
| diff_rate | 34.08%（61/179） |
| runwire peers 不接時 | 35.20%（63/179） |

| 差異 | 單位 | 根因 | 負責單 |
|---|---|---|---|
| WS `bot_status` 缺 | 30 | `BotStatus` 投影沒接（"bot status projection is not wired"） | #2537 |
| WS `turn_progress` 缺 | 4 | poller progress 沒有被 hook 端啟動 | W1D #2529 |
| DB `quota_cache` 缺 | 1 | claude limit-hit 寫入 | #2540 |
| DB turns×2 列、messages×2 列 | 4 | `turn_error.mark_claude_limit_hit` 未移植。cp-4 回合沒標 failed、系統訊息沒寫；cp-5 的 Stop 於是收掉 cp-4 的回合 | #2540 |
| WS `message_added` 缺 10／多 9、`turn_updated` 缺 2／多 1 | 22 | 同上的連鎖：少一則系統訊息後，claude 對話後續每則 `seq` 都少 1（逐筆比對過，內容相同、只差 seq） | #2540 |

不產生差異、但正式跑會出事的缺口：

- `runners.ask_answers.after_turn_end` 回「not ported」，35 個 hook 裡有 10 個的 `ProcessFor` 因此回錯（每個 claude／agy Stop）。正式 inbox worker 會把它們當失敗重試。負責單 #2540。
- 只記 log、走保守預設的缺口：
  - `runners.background_hook.on_stop`、`claude_live/agy_live.adopt_statusline_model`：#2540。
  - `config.agy.context_window_tokens`：#2534。
  - `limit clearer`、`HostRuntime`、`queue`、`deferred live`、`relay child done`、`poller.Observed`、`poller.Effects.ClearTurnError`：各自的接線單。

推算：#2537、#2540、W1D poller 推出、A 類登記補上後，這批樣本在真接線下應該歸零，前提是 B 類有真實例。實測待段六重跑。

## 段六：#2537 bot_status 投影推出後重跑

我把 origin/go/2537（ecea8000b，`internal/botstatus`）與 origin/go/2540 merge 進整合樹。只 merge 時數字不動（34.08%），原因有兩個：

- `pendingEventInputs["BotStatus"]` 仍登記為地基缺口，core 沒有把 `events.in.BotStatus` 指到 `Projector.Emit`。
- `NewHookHost` 的 `Background`／`Asks`／`LimitHits` 仍是 `w.unported`。

於是在 driver 裡補上這些接線，各配置量測如下：

| 配置（另含 A 類登記與 runwire peers） | diff_rate | bot_status 缺／多 |
|---|---|---|
| 只 merge，不接 | 34.08%（61/179） | 30／0 |
| 接 `events.in.BotStatus = botstatus.New(…).Emit` | 32.29%（62/192） | 18／13 |
| 再接 #2540 的 `backgroundhook.Hook`（含 `runwire.Peers.HookDetails = Snapshots.HookDetails`）與 `askanswers.Service` | 21.55%（39/181） | 6／2 |

botstatus 的 `Overlay` 用 `runwire.RunOverlay`。`Hosts`、`Flags`、`LimitHits` 用替身：本機已連線、send-now 兩旗標 false、limit hit 一律 nil。

**與預期（約 3.2%）不符的原因。** 3.2% 是測試假 host 的推算：原始 22.93%，扣掉 bot_status 31 單位。真接線下還有 #2540 的 turn_error 連鎖（27 單位）與 turn_progress（4 單位），bot_status 投影本身也還差下面幾筆。

逐筆列出：

| 差異 | 單位 | 原因 | 負責 |
|---|---|---|---|
| 只接 bot_status 時，shc hook 4 之後的每筆 bot_status | 23（缺 12、多 11） | Rust 在 Stop（`background_tasks:[]`）由 `background_hook.on_stop` 記下計數並多送一筆。之後 `background_jobs=0`、`background_source="hook"`、`background_tasks=[]`、`session_crons=[]`。Go core 的 `Background` 仍是 unported，overlay 的 `HookDetails` 也沒接 | #2540 已移植；待 core 登記 `Background` 與 `runwire.Peers.HookDetails` |
| agy 的 bot_status ×3 | 3 | `run.status_json` 字串內的 `agm_state_at` 差 3ms，WS 比對沒有對 `_json` 字串套容許 | 引擎缺口，本段已修（見下） |
| 每筆 bot_status 的 `run.agent_status_since` | 全部 | schema trigger 用 SQLite 牆鐘寫入，DB 端早已忽略，WS 端沒有 | preset 補 `IgnoreWSFields`，本段已修 |
| shc 撞限後 3 筆 `limit_hit` 有值 | 缺 3、多 2 | Go 的 `turn_error.mark_claude_limit_hit` 在 core 未接（依賴 W2 的 `QuotaAccess`），`TryLimitHitForBot` 也沒有實作可接，hook 17 不送 bot_status，之後兩筆 `limit_hit` 為 null | #2540（turn_error 接線）＋W2 #2521（quota） |
| 不是 hook 觸發的 Rust bot_status | 3 | 第一個 hook 之前的 shg 一筆（開機投影）；grok hook 32 後 shx、sha 各一筆 `background_jobs=0`（Rust 背景掃描迴圈） | 屬開機／背景迴圈，不應算 hook 差異；回放沒跑迴圈。待確認是哪條迴圈後列入背景過濾 |

本段在 go/2504 的修正如下。修正前後都驗紅：拿掉 `_json` 解析，新測試第一個斷言就失敗。

- `jsonWithinSlack`：WS payload 中，key 以 `_json` 結尾的字串欄位，解析後再套容許；非時間值不同仍判不同。新增 `TestWSSlackReachesTimestampsInsideJSONStringFields`。
- `WithLifecyclePreset` 補 `IgnoreWSFields: run.agent_status_since`。

推算：#2540 的 turn_error 與 W2 quota 接上後，bot_status 只剩 3 筆非 hook 事件。再加上 W1D 的 poller，這批樣本的真接線 diff_rate 約 3/181 ≈ 1.7%。

## 段七：外部開啟的回合＋沒有使用者文字的 Stop（transcript 補回 user prompt）

Rust 只有一條路會開出「external、沒有 user 訊息」的回合：herdr 回報 pane 由非 working 轉成 working，且沒有進行中的回合（`runners/events.rs` → `poller::begin_external_turn`）。

錄製腳本新增 `("herdr", (kind, state))` 步驟，用沙盒 herdr 的 `pane report-agent` 回報狀態。claude 的 run 在 hook 後一直是 working，herdr 自己的狀態又是 idle，所以依序回報 working（只為讓 herdr 進入 working）→ idle → working，第二次 working 才會開回合。

情境（cp-7）的順序是：

1. transcript 先寫入 human 起源的 user 行「幫我看 CI 為什麼紅」。
2. herdr 回報 working，Rust 開 external 回合。畫面上沒有回音，transcript 起源是 human，所以不存 user 訊息。
3. 寫入 assistant 行，送 Stop。Stop 沒有 prompt 文字。
4. Rust 在 `completeInFlight` 用 `humanStartedPrompt` 從 transcript 補回「幫我看 CI 為什麼紅」，存成 `source=hook` 的 user 訊息。
5. 回報 idle。

trace 新增 8 筆 `herdr_event`（4 個 pane 開機的 idle，加上 claude 的 working／idle 各兩次）。

回放 driver 收到 `herdr_event`（`pane.agent_status_changed`）時，用替身補上 Go 尚未接上的兩段：

- `runs.agent_status` 照 Rust `events.rs:579` 原句更新。Go 沒有 `StatusStore` 實作，屬 W8 #2526。
- 由非 working 轉 working 且沒有進行中回合時，用既有的 `turnclose.InsertExternalTurn` 開回合並送 `turn_updated`。Go 的 `ExternalTurns.Begin` 未移植，屬 W1C #2520。

之後的 Stop 走 Go 真的 `completeInFlight`／`humanStartedPrompt`／`storeResentPrompt`。

| 量測（測試假 host） | 值 |
|---|---|
| hook | 34（HTTP 36/36） |
| 原始 diff_rate | 26.53%（52/196） |
| 歸因後 | 0% |
| 殘留 | bot_status×46（多出的 16 是 Rust 每次 herdr 狀態變化都送一筆）、turn_progress×5（`begin_external_turn` 會 arm progress）、quota_cache×1 |

- turns 與 messages（含補回的 user 訊息）全部一致。
- 改壞驗紅：把 `completeInFlight` 裡的 `humanStartedPrompt` 換成 nil，就少一列 messages，`message_added` 連鎖錯位（缺 9／多 8），測試轉紅。

## 段八：W1C 組出唯一的 hookproc.Processor 後重跑；引擎補兩處

暫用的整合樹以 origin/go/2520 為底，併入 go/2526、2537、2540、2504。這棵樹不推。

go/2539 沒有併入：它的 7c2a27a16 把 `lifecyclePollWiring` 的 `messages`／`progress`／`judge`／`peers` 收進 `runwire.Poll`，go/2520（W1C）還在用舊欄位，兩支合流後編不過，要由兩邊協調。2521、2525、2530 落後主幹太多，沒有併入。

W1C 的 7545c35c9 之後，core 自己組得出 Processor（`obsHooks.runtime()` 回 nil error），不再需要 tmp 的 `zzAsks`／`zzBackground` 覆寫。剩下 12 個依賴走 fallback，都不在必要清單內：

| 依賴 | 歸屬 |
|---|---|
| agyBusy | W1D #2539 |
| blocked | W1A #2518 |
| claims | W1D #2529 |
| identities | W6 #2525 |
| limitRecorded | #2539 |
| noFiveHour | #2551 |
| notices | W1B #2519 |
| quotaIDs、quotas、reconcile | W2 #2521 |
| relays | W1B #2519 |
| tools | W6 #2525 |

herdr 開 external 回合的路徑在 core 仍建不起來：`events.StatusPath` 要等 `pendingEventInputs` 清空，其中 `ExternalTurns` 是 `unported`。driver 沿用段七的替身（更新 `runs.agent_status` 並以 `InsertExternalTurn` 開回合）。

| 組合（真接線＋替身） | diff_rate | DB |
|---|---|---|
| 只有 pane 替身 | 36.27%（74/204） | 67/71 |
| ＋bot_status 投影、identities 替身 | 19.42%（40/206） | 71/71 |
| ＋runwire `Peers.Messages` 填 `c.lcPoll.messages` | **17.96%（37/206）** | 71/71 |

上一輪（W1C 之前）是 21.55%。#2540 撞限鏈（27 單位）在 W1C 的組裝下已全部對上。

剩餘 37 個差異的歸屬：
- `bot_status` 缺 22、多 10：W8 #2526。例如 Rust 的 `run.compacting_since` 有值，Go 投影的 overlay 拿不到 observe 的 compacting 狀態。按 bot 分是 shc 11、sha 5、shx 4、shg 2。
- `turn_progress` 缺 5：W1D。`begin_external_turn` 與送達都會 arm progress，Go 未接。

替身與缺口各自對應的差異：
- 不填 identities：runs.transcript_path 錯 3、少 1 列 messages，連帶 message_added 錯位。歸 W6 #2525，`identities` 沒有實作。
- 不填 `Peers.Messages`：Interrupt 把回合收成 failed，加「interrupted by user」系統訊息，DB 正確但 WS 的 `message_added`／`turn_updated` 各缺 1。原因是 stop.Service 經 `runwire.StartEvents` 送事件，而 `Peers.Messages` 還在 `runGaps`（標 W1D #2529）。core 已經有 `c.lcPoll.messages`，接上即可。

shadow 引擎（go/2504）這一段補了兩處：
- `DiffWSEvents` 的背景事件（例如 `quota_updated`）原本只從 Rust 端濾掉。Go 若在 hook 路徑同樣送出，就被算成 extra。現在兩邊都濾，報告另計 `actual_background_filtered`。
- preset 的寫入時間白名單加上 `quota_cache.quota_json`。JSON 裡的 `updated_at`、`limit_hit.at` 用同一個 slack 比對；非時間欄位（例如 `until` 差一小時）仍算差異。
- 兩處都有測試，改壞即轉紅。

## 段九：審查退回修正（WS 時間容忍照白名單；ULID 剩餘列不按位置配）

- `jsonWithinSlack`／`cellWithinSlack` 改帶完整路徑。只有 `WriteTimestampWhitelist` 列出的路徑才放寬，DB 的 JSON 欄位與 WS 用同一條規則（路徑格式見 docs/GO-DAEMON.md P3-2r）。
- preset 由整欄放寬改成列出逐一確認過的路徑，每一個都是 hook 抵達或處理時刻：
  - `runs.status_json.agm_state_at`、`runs.subagent_json.at`
  - `quota_cache.quota_json.{updated_at,limit_hit.at}`；`limit_hit.until` 改走 `DerivedTimestamps`（見段十）
  - `ws.turn_updated.turn.{created_at,completed_at,started_at}`、`ws.message_added.message.created_at`
  - `ws.bot_status.run.{last_api_at,status_json.agm_state_at,subagent_json.at}`
- ULID 配對：
  - 拿掉按位置的後備，只在兩邊各剩一筆時才配。其餘的剩餘列各給一個 `UNPAIRED` 佔位，報成 missing／extra。
  - 原本靠位置後備才配上的 turns↔hook_events，現在靠兩件事配上：簽章中 JSON 正規化鍵序（Rust 與 Go 的 `body_json` 鍵序不同），以及未配對新 ULID 當萬用值。
- 數字不變：
  - hookproc 回放的歸因清單與數量完全不變。
  - 整合樹（W1C 之後，全部替身）仍是 17.96%（37/206），DB 71/71。
  - 這輪中途放寬鬆的 slack 一收緊，曾多出 30 筆 bot_status，查明都是上面那些寫入時刻，列入白名單後回到原數。
- 測試：
  - `TestSlackOnlyCoversWhitelistedPaths`：非白名單的 `limit_hit.until` 差 400ms、`last_api_at` 差 300ms 都算差異；路徑要完整，不比單一鍵名。
  - `TestRemapULIDRefsPairsRowsAcrossTables` 補「內容全不同的列維持 missing／extra」。
  - quota_json 測試補「多出非白名單的鍵仍算差異」。
  - 改壞驗紅：WS 不看白名單，`SlackOnly` 轉紅；恢復按位置配，`PairsRows` 轉紅。
- 沒改：
  - `ulidRefs` 的 exp／act 仍是跨表共用一張 map（建議項二）。lifecycle 回放不建新 bot，碰不到；start 類回放要用時再帶表名。
  - `runs.agent_status_since` 仍整欄忽略：Rust 用 SQL `strftime('now')` 寫，跟 hook 處理時刻沒有固定關係。

## 段十：短複審補兩條測試，`limit_hit.until` 只在保底分支放寬

- `TestDBSlackSkipsColumnsOutsideTheWhitelist`：只列 `turns.created_at` 時，`messages.created_at` 差 400ms 仍算差異。
- `TestSlackSkipsTimestampsInArraysOutsideTheWhitelist`：陣列裡的時間字串差 300ms，路徑不在白名單時算差異。
- `DerivedTimestamps`（RunOptions／DiffOptions 新欄位）：
  - 只在兩邊 `until − at` 相同、且恰為 5 小時或 7 天時放寬，對應 Rust 的 `fallback_until`。
  - 有讀數時 `until` 是上游的 `resets_at`，差距照算。
  - preset 對 `quota_cache.quota_json.limit_hit.until` 與 `ws.bot_status.limit_hit.until` 套用這條規則，並從一般白名單移除。
  - 測試 `TestLimitUntilSlacksOnlyWhenDerivedFromTheHitTime`。
- 改壞驗紅：DB 頂層不看白名單、陣列不看白名單、拿掉位移檢查，三種各自讓對應測試轉紅。
- 數字不變：hookproc 歸因不變；整合樹 17.96%（37/206），DB 71/71。
