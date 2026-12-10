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
| 1 | WS `bot_status` 缺 | 31 | 缺接線：Go 沒有 bot_status 投影（`ReplayEventSink.BotStatusChanged` 是空的），測試的 Host 也只記錄不送 | 移植 Rust `bot_status` 投影（run＋快取＋撞限＋背景工作），接到 `eventbus.Sink.BotStatus`，回放 Host 改走它 |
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
4. 補 transcript 路徑樣本：錄製時先把 `crates/am-lifecycle/src/lifecycle/fixtures` 的 claude 2.1.300／grok 1.0.46 transcript 放進沙盒 HOME，回放時把 `/shadow-rec` 換成暫存目錄。這樣可覆蓋 Stop 缺文字時的 transcript 補讀；本輪未做。

## 沒做到的

- 原始 diff_rate 仍是 22.93%，Gate 1 要等收斂路徑第 1 步完成才會過。
- transcript 補讀路徑、codex rollout 與 agy brain 檔的讀取不在這份樣本裡（見收斂路徑第 4 步）。
- 錄製腳本需要本機有 release 版 Rust daemon 與真 herdr，CI 不重錄，只回放已提交的 fixture。
