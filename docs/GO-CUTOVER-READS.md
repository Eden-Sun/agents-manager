# go-p3 第一階段測試與第一批唯讀 GET 切換方案（待使用者決定，尚未啟用）

依據 #2564。這份是方案，正式環境目前沒有 Go 行程，入口也沒有改。標「待做」的是啟用前必須先完成的改動。

順序固定：所有領域移植並接線完成 → 凍結 `go/stage1` → 第一階段測試全過、合進 `main` → 使用者同意 → 才切第一批唯讀 GET。**測試沒過之前，Go 不碰正式環境與正式資料庫。**

## 結論

- 不動 Rust、不換 port：Rust 繼續聽 7788，Go 聽 `127.0.0.1:7791`，只把**瀏覽器走的 tailnet 入口**（`tailscale serve`）從 7788 指到 7791。
- bot 的 hook、statusline、`agm`、遠端主機與換版腳本都直接打 7788，不經過 Go，這一批不受影響。
- 退回是一個指令：把入口指回 7788。兩邊讀同一個資料庫，Go 不寫，沒有資料要搬。
- 第一階段測試全過之後才開始，分三步走，每一步各自要使用者同意：正式機旁路比對 → 另開一個試用入口 → 換主要入口。

## 切哪些路由

Go 主幹已接好 28 條不受開關控制的唯讀 GET，都只讀資料庫或資料目錄的檔案。分三小批，同一套機制逐批打開：

| 小批 | 條數 | 路由 |
|---|---|---|
| 1A 設定與清單 | 18 | `/api/capabilities`、`/api/model-mode`、`/api/identity-prefs`、`/api/kind-prefs`、`/api/drafts`、`/api/intents`、`/api/panes`、`/api/release-triage`、`/api/translate-records`、`/api/messages/{id}/translate-record`、`/api/bots/update-restart`、`/api/schedules/{id}`、`/api/schedules/{id}/history`、`/api/projects/{id}/` 底下的 `schedules`、`panes`、`deleted-bots`、`lineage`、`lineage/stats` |
| 1B 總管清單 | 6 | `/api/supervisor/` 底下的 `approvals`、`leases`、`incidents`、`evidence`、`assignments`、`assignments/{id}` |
| 1C 對話 | 1 | `/api/bots/{id}/messages`（流量最大、錯了最有感，單獨最後開） |
| 不切 | 3 | `/api/spawn-authority`（只有 bot 用，不走這個入口）、`/api/bots/{id}/scratchpad`、`…/scratchpad/file`（固定回已移除） |

不在這一批：`/api/state`、`/api/quota`、`/ws` 等要 Rust 記憶體狀態的；`ledger`、`outbox`、`misc` 的 GET 與寫入同一個群組，等 1C 穩定後再用同一份允許清單只開 GET。

### 1C 的例外：還沒有對話的 bot 轉給 Rust

`GET /api/bots/{id}/messages` 遇到還沒有 `conversations` 那一列的 bot 時，Rust 會先新增一列，再回空清單與新的 `conversation_id`。Go 這一批唯讀，不能新增，也不能自己編一個 id。

- **規則**：Go 查得到對話才自己回；查不到就把整個請求原樣轉給 Rust，由 Rust 新增並回應。下一次讀取就查得到，改由 Go 回。bot 不存在時 Go 直接回 404，與 Rust 相同。
- **現況**：`internal/api/c4/messages.go` 已經這樣做，不需要另外改。之後 Go 開放寫入時，這一批的規則仍不變，直到對話的新增正式移交 Go。
- **看標頭的人要知道**：這種回應沒有 `X-AM-Served-By: go` 是正常的，不算 Go 沒接到。
- **比對**：正式機上的比對工具只挑已有訊息的 bot，避免比對本身寫進資料庫。這個例外只在隔離環境驗：沒有對話的 bot 經 Go 讀一次，要恰好新增一列；再讀一次由 Go 回，`conversation_id` 相同。

其餘 24 條的 Rust 處理函式也看過一遍，沒有看到會寫資料庫的。

## Go 怎麼擋在前面

```
瀏覽器 ── tailscale serve ──> Go 127.0.0.1:7791 ──（清單內的 GET）──> 唯讀開資料庫
                                     └──（其餘全部：寫入、/ws、前端檔案）──> Rust 127.0.0.1:7788
bot hook／agm／遠端主機／換版腳本 ─────────────────────────────────────> Rust 7788
```

- Go 以 `mode=ro` 加 `query_only` 開資料庫，這一批不設 `AM_GO_P2_GROUPS`，所有寫入原樣轉給 Rust。
- 不設 `AM_GATEWAY_SECRET`：那只有 Go 自己寫入要推事件時才需要，Rust 也因此不必重啟。
- `tailscale serve` 連到本機 port 的來源是 loopback、`Host` 是 tailnet 網域，和現在直接指到 7788 時一樣；Go 原樣保留 `Host`，Rust 的對外存取判斷不變。

### 啟用前要補的（現在直接切會出問題）

七項的程式都已進 `go/stage1`（前六項 `591c3cc96`），只編過、還沒在階段測試驗過。

| 現況 | 後果 | 待做 |
|---|---|---|
| Go 直接送自己內嵌的前端 | 換版後使用者停在舊介面；沒內嵌時首頁 503 | 加「前端一律轉 Rust」選項 |
| 28 條唯讀路由沒有開關 | 不能分批，也不能只關出問題的那一條 | 加允許清單 `AM_GO_READ_ROUTES`，只有列出的 GET 由 Go 回 |
| schema 版本只在啟動時查，而且要完全相等 | Rust 升 schema 後，舊 Go 繼續用舊認知讀；Go 重啟則直接起不來，整個入口斷線 | 執行中持續核對；不符就全部轉 Rust，啟動時不符也照樣起來當純反代 |
| 換版失敗回滾時可能整個換掉資料庫檔 | Go 還開著被換掉的舊檔，回舊資料 | 發現資料庫檔換了就先全部轉 Rust，重新開檔後才恢復 |
| Rust 沒起來時，Go 查不到對外存取狀態，當作關閉 | 換版那幾十秒，瀏覽器收到 403 而不是 502，顯示成沒有權限 | 查不到時改走反代，回 502 |
| 看不出回應是誰給的 | 出事時難以歸因 | Go 自己回的加標頭 `X-AM-Served-By: go` |
| 少數路由對重複的 query 參數處理與 Rust 不同：總管清單、排程歷史、翻譯紀錄、`panes` 的 `unowned` | 正常的網頁請求不會這樣送，但比對不會是 0 差異 | 已改成與 Rust 相同並進 `go/stage1`，階段測試 X-12 驗 |

## Rust 自動換版怎麼並存

Rust 會自動部署最新的綠燈主幹，Go 的 binary 不會跟著換。

| 情況 | 行為（補完上表後） |
|---|---|
| 一般換版 | Rust 重啟期間，反代的請求回 502，網頁照現有邏輯重連；換版腳本只看 7788，不受 Go 影響 |
| 升 schema | Go 認出版本不符，28 條全部退給 Rust，直到換上新的 Go；使用者無感 |
| 換版失敗、還原資料庫 | Go 認出檔案換了，先全部退給 Rust 再重新開檔 |
| 有人改了 Rust 這幾條路由的回應，但沒升 schema | Go 認不出來，這是剩下的主要風險。靠 Rust 凍結（改動要同時更新 Go 版）與每次換版後重跑比對抓 |

這一批的 Go 由人工換版：固定在一個通過比對的 commit。進到寫入批次之前，再把 Go 的建置併進自動換版，讓兩顆 binary 同一個 commit。

## 怎麼比對回應

比對工具 `cutover-diff`：對清單內每條路由，依「Rust → Go → Rust」各打一次。

- 兩次 Rust 相同而 Go 不同，才算差異；兩次 Rust 自己就不同代表資料剛好在變，重試最多 3 次，仍在變就另外列出，不算通過。
- 比狀態碼、`Content-Type` 與本文（先逐位元組，再比 JSON 內容，兩種結果分開列）。
- 樣本從清單路由取真實 id，加上邊界：不存在的 id、分頁游標、上下限、看不懂的參數、沒有憑證。
- 只連 loopback；憑證從資料目錄讀，不進參數與輸出。報告只寫路由、數量與不同的欄位路徑，不寫值，也不寫 id。

| 步驟 | 做什麼 | 通過才往下 |
|---|---|---|
| 0 第一階段測試 | 見最後一節，全部在隔離環境 | 全部門檻通過 |
| 1 正式機旁路 | Go 起在 7791，沒有任何入口指到它；比對工具對正式資料跑 | 連續 24 小時、每小時一輪，0 差異；至少跨過一次自動換版 |
| 2 試用入口 | 另開一個 tailnet https port 指到 7791，原入口不動；實測對話、終端、上傳、換版時重連，並演練一次退回 | 使用者自己用過一天沒有異狀 |
| 3 主要入口 | 主要入口改指 7791，依 1A → 1B → 1C 打開，每小批至少隔一天 | 每次 Rust 換版後重跑比對仍是 0 差異 |

## Go 獨立運行（不再靠 Rust 轉發）

本段接在步驟 3 之後。現況：Go 只當 Rust 前面的唯讀入口，寫入與 `/ws` 仍原樣轉給 Rust，Rust 是唯一寫入者。以下寫獨立運行的批次、每批前置條件、每批退回方式，以及退回時 Rust 能不能照常開同一份資料庫。

### 獨立運行是一次接手，不能逐路由拆

- Rust 與 Go 的正式啟動都對 `<資料目錄>/daemon.lock` 取獨佔 `flock`：Rust 在 `daemon/src/startup.rs:275`、`:278`，Go 在 `origin/go/s1-live-core` 的 `godaemon/internal/db/live_core.go:54`。拿不到就在碰資料庫之前停住。同一時間只會有一顆寫入者。
- 因此「Go 持鎖寫入、Rust 另外轉發其餘路由」與目前的唯讀入口模型不能並存：Go 持鎖時 Rust 起不來，轉發也需要 Rust 在跑。
- 獨立運行只有一個切換點（批 2）。切換前，所有要由 Go 回的路由都必須在 Go 有 handler 且接線；批 3 是在 Go 獨佔期間把還回 deny 的埠改成 live，不是退回轉發。

### 每批共同前置條件

1. **正式模式總開關**是 `--live`（`origin/go/s1-live-core` 的 `godaemon/cmd/agents-managerd-go/main.go:65`）。stage1 還沒有這個旗標，`go/s1-live-core` 尚未合入。`--live` 不能與 shadow、upstream 選項同用（同檔 `:89`–`:90`）。
2. **主線接線缺口**（#2564，2026-12-12 07:54 留言；stage1 仍在，且只在 `ModeLive` 出現，影子測不到）：
   - 本機指令全被拒：`cmd/agents-managerd-go/wire_ports.go` 建 `hostexec.Config` 時沒給 `LocalGeneration`，`internal/hostexec/hostexec.go:38`、`:204` 拿固定的 0 去比對；要改成呼叫當下才讀。
   - 本機永遠未連線：`cmd/agents-managerd-go/wire_hosts.go:212` 的 `hostwire.EventSessions` 沒填 `Clients`，`internal/hostwire/events.go:39` 因此回「主機不存在」，訂閱迴圈直接結束。
   - prompt 送不出：`internal/lifecycle/sendwire/pane.go:102` 要求 herdr 埠實作 `AgentPrompt`，`internal/herdrport` 沒有這個方法。
   - 第 13 節第五列引用的 `go/s1-live-mainline` 在遠端不存在，這三處的修正還沒有任何分支。
3. **第 13 節清零**：下列五列合入 `go/stage1` 後刪列，切換前表要是空的：憑證處理、舊續接選單、正式接線起不了 bot、對話倒回沒接線、正式模式主幹未接。
4. **隔離驗證先過**：用與正式機相同的參數，在隔離環境確認 Go 行程只更新 SQLite 的 `-shm`、只連本機 Rust、不執行外部程式（2026-12-12 06:51 留言的更正）。
5. **使用者同意**：每批都要，並附上該批的測試結果。

### 批次順序

| 批 | 內容 | 流量 | 進入前置 | 退回 |
|---|---|---|---|---|
| 0 準備 | 把正式組裝（`go/s1-live-core`、`go/s1-live-db`）、主線三處缺口、第 13 節清零、隔離 rehearsal（`go/s1-live-drill`）合進 `go/stage1` | 無，Rust 仍是唯一寫入者 | 前置 2、3、4 | 不需要（沒有切換） |
| 1 唯讀入口 | 本文件步驟 1–3，不變。Go 以唯讀連線（`internal/db/watched.go` 的 `Open`）回清單內的 GET | Rust 寫；Go 只讀 | 批 0 通過、步驟 1 的條件 | 入口指回 7788（`to-rust`） |
| 2 獨佔接手 | 停 Rust，Go 以 `--live` 持 `daemon.lock`、接管資料庫與 7788，全部路由由 Go 回 | 全部 | 見下列 | 見「退回方式」 |
| 3 逐項翻 live | Go 獨佔期間，把還回 deny 的埠依序改成 live：主線（本機、herdr、prompt）→ 主機與遠端（`go/s1-live-hostgaps`、`go/s1-live-remote`、`go/s1-live-recover`）→ 掛鉤與環境（`go/s1-live-hookfiles`、`go/s1-live-env-contract`）→ 排程、分享、`/ws`、監督設定 | Go 獨佔 | 該項的測試綠、使用者同意 | 退回上一個 Go commit，該功能重新 deny；資料庫不動 |

批 2 的進入前置，全部要成立：

- 批 0 完成，前置 2、3、4 都通過。
- 所有路由在 Go 有 handler 且接線。#2564 的盤點仍有未完成的：bots 7 條、host 23 條沒有 Go handler，另有 misc 等領域未完成。
- `/ws` 由 Go 送的守門修好（見「轉 live 前必改的程式」）。
- 資料庫快照已取（見「退回方式」的快照要求）。
- 使用者同意。

批 3 的排序依前項的前置：主線三處不接，bot 起不來，後面的功能沒有意義；`/ws` 與分享入口排最後，因為它們要和監聽或守門一起切。

### 資料庫退回：Rust 能不能照常開

**能開：有。** 依據如下（以 stage1 為準，Go 的 live 寫法在 `go/s1-live-db`）：

- 版本：Rust `SCHEMA_VERSION` = 124（`crates/am-base/src/db.rs:792`，歷史最後一行 `(124, "9521558589b200d2")`）。Go `PinnedVersion` = 124、`PinnedFingerprint` = `9521558589b200d2`（`godaemon/internal/schemaguard/pinned_gen.go:6`–`:7`），由 `db.rs` 經 `go:generate` 產生（`schema.go:14`）。
- Rust 開庫：`open_with`（`db.rs:840`）→ `migrate_with`，先跑冪等 DDL 與漂移核對，只有 `stored < SCHEMA_VERSION` 才蓋版本戳記（`db.rs:865`–`:873`）。`stored > SCHEMA_VERSION` 直接拒絕（`db.rs:904`）。
- Go 開庫：`schemaguard.Check` 要求 `user_version` 與 `PinnedVersion` 完全相等（`godaemon/internal/schemaguard/schema.go:45`），不跑 migrate。Go 的 live 準備只在空檔案時建 fresh schema 並寫入 124（`origin/go/s1-live-db` 的 `godaemon/internal/schemaguard/create.go:9`–`:15`）；非零且版本不等的檔案，不論新舊都拒絕（`godaemon/internal/db/live_prepare.go:43`）。
- 標準答案指紋由測試核對：`schemaguard_test.go:64`（`TestExpectedFingerprintMatchesPinned`）確認 Go 的 fresh schema 與 Rust 釘的指紋一致，所以 Go 建的新庫 Rust 漂移核對會過。
- 鎖：Rust 與 Go 用同一把 `daemon.lock`，退回時必須先停 Go（行程結束時 flock 自動放開）。

**照常行為：沒有保證。** schema 與鎖相容，但 Go 獨佔期間的寫入會改動 Rust 讀的資料：

- `backfillLive` 每次 live 開機都跑（`origin/go/s1-live-db` 的 `godaemon/internal/db/live_core.go:86` 呼叫，沒有一次性旗標，只有 `release_triage_migrations` 那一項是一次性的）。它改寫共用資料庫的既有列：
  - `bots.model`：codex bot 的 `gpt-5.6-sol`、`gpt-5.6-terra`、`gpt-5.6-luna` 改成 `gpt-6-*`；`ELSE` 分支把 terra 也寫成 `gpt-6-sol`（`live_backfill.go:31`–`:32`）。`opus` 改成 `claude-opus-5-5`（`:33`）。
  - `supervisor_incidents`：`responder_needs_login` 改成 `role_unavailable`，開著的事件標成 resolved（`:36`、`:46`）；`supervisor_inbox.claimed_by` 清空（`:49`）。
  - `turns.restamp_pending`、`turns.delivery_verified`、`messages.keep_warm` 改值（`:25`、`:30`、`:34`）。
  - `schedules.code_no` 補號、`bot_reads` 正規化、`release_triage_issue_creates` 插入、`bot_sleeps` 的舊休眠標記刪除（`:23`–`:24`、`normalizeReadMarks`、`backfillIssueCreates`、`retireLegacySleepMarkers` 於 `:126`）。
- 這些寫入 Rust 開得起來，但退回後 Rust 讀到的語意可能不同（例如 terra 變成 sol，待處理的 incident 變成 resolved）。Rust 沒有回滾它們的能力。
- 所以批 2 是資料的不可逆點。批 2 的退回只能用「切換前的資料庫快照」還原，接受快照之後的寫入遺失。
- 批 1 的 Go 只用唯讀連線，不跑 `backfillLive`，不改資料。

**Rust 升 schema 的影響：** Rust 要升版時，Go 必須在同一個 commit 重產 `pinned_gen.go`，否則 Go 拒絕開庫（`schema.go:45`）。退回到 Rust 之後，若 Rust 已升到 125，就回不了 Go，直到 Go 也升。

### 退回方式

- **批 0**：沒有切流量，不需要退回。
- **批 1**：入口指回 7788（`scripts/ops/go-front/go-front.sh` 的 `to-rust`）。Rust 一直在跑，不涉及鎖。
- **批 2**：
  1. 停 Go。行程結束後 `daemon.lock` 自動放開。
  2. 還原批 2 前取的資料庫快照，主檔與 `-wal`、`-shm` 一起還原；只複製主檔不算。快照要在 Rust 乾淨停止後取，用 SQLite 線上備份或 `VACUUM INTO`，不要直接複製運作中的檔案。
  3. 起 Rust。它應該通過 `stored == 124` 與漂移核對；確認 `status` 正常，比對工具 0 差異。
  4. 入口指回 7788。
  - 代價：批 2 之後到退回之前的寫入會遺失。退回前要先告知使用者，並由使用者決定是否接受。
- **批 3 的單項**：回到前一個 Go commit 重啟，該功能重新 deny，資料庫不動。若要連 Go 一起退，走批 2 的退回。

## 怎麼退回

由快到慢，三種都不必動 Rust：

1. **整個退回（一個指令）**：`tailscale serve --bg --https=443 http://127.0.0.1:7788`。新連線立即走 Rust；已連著的 WebSocket 還掛在 Go 上，確認入口改好後再停 Go，瀏覽器會自己重連到 Rust。
2. **只退某幾條**：從 `AM_GO_READ_ROUTES` 拿掉，重啟 Go。經過 Go 的連線會斷一下再重連。
3. **Go 整個壞掉時**：區網或本機直接開 7788，完全不經過 Go。

已包成腳本 `scripts/ops/go-front/go-front.sh`（在 `go/stage1`，`30d78c903`）。會改東西的子指令沒帶 `--yes` 只印要做什麼。

| 子指令 | 用途 |
|---|---|
| `status` | 唯讀，看各入口指到哪、兩邊是否回應、開了哪些路由 |
| `routes 1A` | 換開放的路由並重啟 Go；沒有正常回應就自動還原 |
| `compare` | 跑比對，並記下正在跑的 Go 版本 |
| `to-go --https <port>` | 檢查 Go 健康、比對通過且版本相同才改入口；改完驗證失敗就自動改回 |
| `to-rust --https <port>` | 退回 7788，不看 Go 是否活著 |

- **試用入口的開法**：`to-go` 只改已經指到 7788 的入口，所以先用 `to-rust --https <新 port> --yes` 建一個指到 7788 的入口，再對它跑 `to-go`。
- **還沒驗過**：除了 `status` 在正式機唯讀跑過，其他子指令都沒有實際執行過。步驟 2 要演練過 `to-go` 與 `to-rust`，並確認其他入口的設定完全沒變，才准進步驟 3。
- **安裝前**：Rust 若設了 `AM_ALLOWED_HOSTS`，Go 的單元要設成一樣的值，否則自訂網域會被 Go 擋掉。

## 風險

| 風險 | 影響 | 對策 |
|---|---|---|
| Go 行程掛掉 | 主要入口全部 502；bot 不受影響 | systemd 自動重啟；退回指令；7788 仍可直接開 |
| 兩邊回應不一致 | 畫面顯示錯，不會寫壞資料 | 比對 0 差異才切；逐小批開；可單條退回 |
| 大檔上傳、終端串流、`/ws` 都多過一層反代 | 延遲或斷線 | 步驟 2 逐項實測；這一批不改它們的處理者 |
| UI token 重新產生 | 清單內的路由回 401，直到 Go 重啟 | 寫進操作說明；重產 token 時一起重啟 Go |
| 兩個行程同時讀資料庫 | Go 卡著讀會拖慢 WAL 回收 | 唯讀連線、短查詢；步驟 1 觀察 WAL 大小 |

## 後面幾批的切換限制

第一批唯讀 GET 不碰這些。各領域移植時留下，開放寫入或讓 Go 轉 live 之前逐條確認。

| 限制 | 原因 |
|---|---|
| Go 轉 live 時只能有一顆 daemon 在跑 | promote、cli-update、update-chain 開機時會接手資料庫裡還沒做完的工作；兩顆並存會把同一件做兩次 |
| `ai-api` 與 `release-triage` 兩個群組同一批切 | 只切一邊時，分診仍由 Rust 處理 |
| 切上面這一批之前，先停掉 Rust 的上游巡邏；只關 `release_triage` 用途不夠 | 巡邏還會觸發付費的 changelog 翻譯與 herdr 分析，兩邊會對同一版各付一次錢；兩邊共用設定檔時，關用途也會把 Go 一起關掉 |
| Go 轉 live 前先停掉 Rust 的兩個 Console 餘額迴圈 | 兩邊會搶同一個 OpenAI refresh token、互關 Claude 的瀏覽器 session |
| gh 的三條路由同一批切 | 裝置碼登入的狀態只在記憶體，跨行程接不起來 |
| 切換前拿正式設定檔的內容驗一次 Go 載入 | Go 比 Rust 嚴：`runtime_override` 不是表，或浮點欄位寫了超過 2^53 的整數，整份拒收 |
| 開 `hostlogin`、`hostidentity` 前，確認 muse 的登入、安裝與建立身份不會回 400 | 移植時曾缺 muse |
| `share` 群組與分享入口的監聽同一批切 | 移植者註明兩者要一起切，切之前先查清楚只切一邊的後果 |
| 編譯 Go 前先把最新的 `web/dist` 複製到 `godaemon/internal/webui/dist` | 沒有檢查：漏了只會送佔位頁，複製到舊的就送舊頁 |
| Go 要在有 `.git` 的 checkout 裡編譯，不可加 `-buildvcs=false` | 否則執行檔不知道自己的 commit，ledger 的 `deploy_state` 不會出現，也不報錯 |
| 執行檔放在 repo 外時，確認它找得到主樹 | 找不到時 `deploy_state` 同樣不會出現 |

### 轉 live 前必改的程式

| 位置 | 要改什麼 |
|---|---|
| `cmd/agents-managerd-go/wire_runners_quota.go` 的 `QuotaAccess` | 模式寫死成影子（`ModeReplay`），轉 live 前要改成跟著 core 的模式 |
| `cliupdate` 與 `updatechain` 的 `RecoverAtStartup` | 目前刻意沒有呼叫。轉 live 時要在開機接上，先 cliupdate 再 updatechain |
| `internal/runners/runaux/models.go` | 遠端查模型與用券沒帶主機的 `remote_path`，codex 用 npm 裝的遠端主機會用不了券；修正在 `go/s1-remote-path` |
| 對外 port 寫死成「一律拒絕」（`c.deny`） | 下列接線沒有隨執行模式切換，轉 live 後仍會拒絕，功能會默默不動：`wire_apibot.go:128`（API bot）、`wire_translate.go:170`（AI 呼叫）、`wire_hosts_conns.go:167`（SSH 連線）、`wire_hosts.go:162`／`:176`／`:180`（主機、kind、pane 探測）、`wire_hosts_services.go:89`（gh 登入）、`wire_hosts_cli.go:68`（agy 安裝）、`wire_codex_reset.go:11`（重置預告）、`wire_updatesread.go:19`（changelog）、`wire_events.go:281`（新版偵測）、`wire_ports.go:34`／`:35`（主機指令與環境）。要改成經 `wire_ports.go` 依模式給真的或拒絕的那一份，並加一條「live 組裝裡沒有任何拒絕用的 port」的測試 |
| gh 登入（`internal/runners/ghauth`） | 憑證處理要修正，在 `go/s1-ghauth-fix`，合入前不開放主機登入 |
| 增聘（`internal/api/core/members.go`） | 呼叫端斷線時角色與分岔來源沒寫進去；修正在 `go/s1-members-fix-2`，合入前不開放增聘 |
| `wire_supervisor.go` 的健康門檻 | 還用程式預設值，設定檔的 `[supervisor]` 不生效；改法在未合的 `go/2534-supcfg` |
| 主介面子路徑（`internal/server/server.go`） | Go 單獨跑時，重新整理 `/bots/<id>`、`/settings` 回 503；修正在 `go/s1-webui-files`。前面還有 Rust 時不會壞，不擋第一批，Rust 停用前必須合入 |
| 由 Go 送 `/ws`（`cmd/agents-managerd-go/wire_events.go`） | 握手後不再看守門：守門關閉或資料庫換檔時，已連線的瀏覽器收不到通知，會停在舊畫面，Go 與 Rust 的事件也各送各的。第一批的 `/ws` 一律由 Rust 送，碰不到；把 `/ws` 列進 Go 之前必須先處理 |
| 手動替換資料庫檔 | 舊連線池不夠用時會依路徑開到新檔，同一個讀取可能一半舊一半新。正常換版碰不到（那時 Go 已全部轉 Rust）；手動替換前先停 Go |

### 轉 live 時必須實測

- **分享 listener**：分享頁走獨立的 listener（`internal/share/portal`），影子模式刻意不開，所以隔離環境的真畫面驗收看不到 `/s/<token>`。正式模式起來後要實測：有效連結打得開、關閉或換連結後舊連結失效、從這個 listener 拿不到主介面與 `/api`，並確認 Rust 那邊的 listener 已經關掉、兩邊沒有搶同一個 port。

額度依賴沒接齊時「不建 quotaStore、不起迴圈」的保護已退場（lead 2026-12-12 裁示），不用補回。

## 考慮過但不採用

- **讓 Go 佔 7788、Rust 換 port**：hook、statusline、`agm`、遠端主機與換版腳本都認 7788，一次全部要改，退回也要重啟 Rust。
- **在 `tailscale serve` 用路徑分流**：它只認路徑前綴，分不出 `/api/bots/{id}/messages` 這種中間帶 id 的路由，也不分 GET 與寫入。
- **在 Rust 裡把部分路由轉給 Go**：要改 Rust，違反凍結，而且退回要換版。

## 要使用者決定

1. 現在：是否同意這個方向，只換瀏覽器入口，bot 全部留在 7788。建議同意。
2. 第一階段測試全過之後：是否同意在正式機起一個只讀的 Go 行程做旁路比對（步驟 1）。那時才問，附上測試結果。
3. 步驟 2、3 到時各自再問一次。

## 第一階段測試怎麼跑

階段內不寫也不跑測試，所以這裡要一次補回三件事：測試、審查、與 Rust 的落差。原則是**先用能自動跟 Rust 對照的工具找錯，再決定補哪些單元測試**，不照檔案逐一補。

起點：`go/stage1` 現有約 1,000 個測試檔、8,500 個測試，還有 96 份 Rust → Go 測試對照表。這些都是階段開始前累積的，期間沒有維護，第一次跑預期會有一批紅。

### 順序

| 關 | 做什麼 | 用什麼 | 通過標準 |
|---|---|---|---|
| 0 凍結 | 停止合入功能；把 `main` 合進 `go/stage1`；列出移植之後 Rust 又改過的來源檔，逐一補上；重新產生 schema 標準答案 | `git log`、`schemaguard` 的產生器 | 落差清單清空；路由待辦表只剩刻意不做的項目 |
| 1 靜態 | 三平台編譯與 vet、gofmt、靜態檢查 | `scripts/check.sh` 的 Go 部分 | 0 錯誤 |
| 2 既有全套 | 整套 `go test -race`，跑完全部再看，不在第一個失敗就停 | 遠端建置機 | 0 失敗；同一份程式連跑 3 次都綠，抓不穩定的測試 |
| 3 權限 | 每條路由以使用者、bot、子 agent、無憑證各送一次，跟 Rust 比狀態碼與錯誤本文；`/ws` 與分享串流的握手也比 | `run-p2-contract.sh`（`RUN=TestP3`） | 0 差異，沒有跳過的項目 |
| 4 回應比對 | 讀取與寫入兩種，見下 | `cutover-diff`、兩顆隔離 daemon | 0 差異 |
| 5 流程回放 | 用 Rust 錄下的回合、hook、中斷、壓縮、撞限、排程、總管輪詢餵給 Go，比資料庫終態、推播事件與送進終端的按鍵 | 影子回放（含未合的 `go/2528-burn` 情境表） | 資料庫終態與按鍵 0 差異；時間與隨機 id 以外的例外要逐條簽核 |
| 6 整機 | 隔離的資料目錄與 herdr session，Go 單獨跑：啟動復原、背景迴圈、關機、行程被強制結束後重啟；每種 CLI 各跑一次真的回合 | 隔離環境、`go-p3-soak.sh` | 1 小時沒有洩漏或死鎖；每種 CLI 的啟動、送字、收回覆、中斷、停止都成功 |
| 7 補測試與審查 | 照下面的優先順序；高風險程式由沒參與撰寫的人審 | 改壞驗證只用在第 1、2 級 | 第 1、2 級補完，審查必改清空 |
| 8 收尾 | 凍結的那個 commit 重跑第 1–6 關，再跑完整 `scripts/check.sh`；macOS 原生跑一次 | | 同一個 commit 全綠才進 `main` |

第 2–5 關可以同時跑，各自出清單，再依領域分給負責人修。修正都進同一條 `go/stage1`，每天固定一次重跑整輪，不要每修一件就跑全套。

### 與 Rust 的回應比對

**讀取**：隔離環境起測試用 Rust，Go 擋在前面、兩邊開同一個資料庫，用 `cutover-diff` 對所有 Go 接手的 GET 比對。種子資料要包含各種狀態的 bot、回合、排程、交辦，以及已刪除、空值與非 ASCII 的資料；沒有樣本的路由算未通過。

**寫入**：同一個資料庫不能寫兩次，所以起兩套相同的隔離環境，一套只有 Rust、一套是 Go，送同一串請求後比四樣：狀態碼與本文、推播事件、全部資料表、送進終端或主機的指令。現有合約測試已經對 P2 的寫入這樣做，擴大到第一階段所有寫入路由。每條寫入至少三種情況：成功、被拒絕、重送。

**不比的**：直接回傳主機即時狀態的（記憶體、行程、終端畫面），改驗欄位與型別。這類路由要列成清單，不能默默略過。

### 補測試的優先順序

每一級內，先做這三種：commit 訊息標了「語意不確定／略過」的、#2564「階段測試待補清單」上的、第 3–5 關已經出過差異的。

| 級 | 範圍 | 為什麼先做 | 補什麼 |
|---|---|---|---|
| 1 | 權限與憑證；刪檔、寫設定檔與使用者檔案；殺行程、關 pane、送鍵；遠端主機指令；schema 與寫入交易 | 錯了會毀資料、外洩或打斷使用者 | 守門條件逐一給反例，並做改壞驗證 |
| 2 | 回合與 bot 的狀態流轉：啟動、停止、送字、hook 收尾、重試、佇列、啟動復原 | 錯了會漏訊息、重送或卡住，而且只在競態下出現 | 照對照表搬 Rust 的測試；在同一個時間點插入另一條路的測試 |
| 3 | 背景迴圈、排程、總管、額度、分享、API bot | 影響範圍較小，部分由回放涵蓋 | 補回放沒走到的分支 |
| 4 | 畫面判讀與各種解析 | 純函式，成本低 | 直接共用 Rust 的畫面樣本跑表格測試 |
| 5 | 一般唯讀路由、格式轉換、文件 | 已由第 3、4 關逐條比對 | 不補，除非比對出過差異 |

補之前先整理 96 份對照表：標成延後或等別張單的列，現在依賴多半到齊了，先把這些轉成真的測試或寫明不做的理由。

### 判定與停損

- 全部門檻要在**同一個 commit** 上通過。沒執行、被跳過或中斷的都算未通過。
- 差異分三種：Go 錯就改 Go；Rust 錯就另外在 `main` 修 Rust，Go 跟著改；刻意不同要寫理由並經使用者同意。
- 某個領域遲遲過不了時，把它的路由退回「轉給 Rust」，其他領域照常往前，不讓整個階段卡住。前提是那些路由不依賴只存在 Go 的狀態。
- 測試用的資料庫一律用種子資料產生，不複製正式資料庫。

### 開始前要先備好

| 項目 | 狀態 |
|---|---|
| `cutover-diff` 讀取比對 | 已合進 `go/stage1`（`b23075d6d`）；隔離環境腳本與種子資料還沒實跑過 |
| 前門開關與資料庫守門 | 已合進 `go/stage1`（`591c3cc96`） |
| 寫入比對擴大到第一階段所有寫入路由 | 待做，凍結後第一件 |
| 收回 `go/2528-burn` 的情境表與 id 配對 | 待做（C7） |
| 各 CLI 的真實錄製樣本 | 缺。要隔離環境加已登入的帳號，需使用者提供或同意 |
