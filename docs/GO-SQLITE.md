# Go 版 daemon 的 SQLite 驅動

Go 遷移 P0 W2（#2346）。量測日期 2026-12-07。

## 結論

採用 **`modernc.org/sqlite`**（純 Go），連線**必須**帶 `mmap_size`。

- 三個平台都用 `CGO_ENABLED=0` 編得出來，不需要 C 工具鏈。
- context 取消能中斷 busy 等待；`mattn` 不能，會等滿 `busy_timeout`。
- 不帶 `mmap_size` 時併發讀取會倒退（8 併發比單緒慢）；帶了之後跟 `mattn` 同一級。

退回 `github.com/mattn/go-sqlite3` 的條件：mmap 在某平台出現問題（SIGBUS、檔案截不短），或寫入併發的量測不及格。

## 引入時照抄的設定

版本：`modernc.org/sqlite v1.64.0`、`modernc.org/libc v1.80.1`（SQLite 3.54.1）。`libc` 要跟 `sqlite` 的 `go.mod` 寫的版本一致，不單獨升級。

```
file:<路徑>?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)&_pragma=synchronous(FULL)&_pragma=journal_mode(WAL)&_pragma=mmap_size(1073741824)
```

- 連線池上限 8，migration 用另一個上限 1 的池跑完就關（同 `open_with`）。
- Rust 只有 `begin_write` 用 `BEGIN IMMEDIATE`，其他交易是 deferred。Go 的 `database/sql` 沒有逐筆指定的選項，所以開兩個 `*sql.DB`：一般的，以及 DSN 多帶 `_txlock=immediate` 的寫入用。
- 預備敘述要自己留著重用（`sqlx` 有 100 筆的 statement cache，`database/sql` 沒有）。

## 與 Rust 端的一致性

Rust 端是 `crates/am-base/src/db.rs` 的 `open_with`（`sqlx` 0.8、`libsqlite3-sys` 0.30.1、SQLite 3.46.0）。

| 設定 | Rust | modernc 預設 | mattn 預設 |
|---|---|---|---|
| `journal_mode` | WAL | delete | delete |
| `busy_timeout` | 10000 | **0** | 5000 |
| `foreign_keys` | ON | **OFF** | **OFF** |
| `synchronous` | FULL（2） | FULL | **NORMAL（1）** |
| `mmap_size` | 0 | 0 | 0 |

兩個驅動帶上 DSN 參數後，前四項在池裡的每條連線都跟 Rust 相同，外鍵違反會被擋。`mmap_size` 是唯一刻意跟 Rust 不同的一項。

鎖的行為（兩個驅動、Linux 與 macOS 都一樣）：

- 別人握著寫鎖時 `BEGIN IMMEDIATE` 會照 `busy_timeout` 等。
- deferred 交易讀完後別人 commit，再寫會立刻失敗（517 BUSY_SNAPSHOT），不跑 busy handler。這跟 Rust 註解描述的相同。

不一樣的一項：寫鎖被占住時，帶 200ms deadline 的 `ExecContext`，modernc 在 200ms 回 `context deadline exceeded`；mattn 在約 10 秒（Linux 10.0s、macOS 10.7s）才回 `database is locked`。

## 編譯與 `go test -race`

Go 1.27.4。Linux 是 16 核 x86_64（gcc 13.3），macOS 是 27.2.1 arm64（10 核、Apple clang 21）。冷編譯用空的 `GOCACHE`，內容是兩個驅動各自的實驗程式。

| | modernc | mattn |
|---|---|---|
| Linux build 冷／暖 | 21.4s／0.15s（CGO=0） | 51.2s／0.12s |
| Linux `go test -race` 冷 | 44.8s，通過 | 73.8s，通過 |
| Linux binary | 10.3 MB | 7.3 MB |
| macOS arm64 原生 build 冷 | 5s（CGO=0），通過 | 12s，通過 |
| macOS `go test -race` | 通過 | 通過 |
| Windows amd64 交叉編譯 | `CGO_ENABLED=0`，通過（含 `go test -c`） | 要 `CGO_ENABLED=1 CC=x86_64-w64-mingw32-gcc`（`gcc-mingw-w64-x86-64`），通過 |

- `-race` 本身需要 `CGO_ENABLED=1` 與 C 編譯器，選 modernc 也一樣。
- `mattn` 在 `CGO_ENABLED=0` 下**編譯會成功**，執行時才 panic（stub）。漏設 `CC` 的交叉編譯不會在建置階段被發現。
- Windows 執行檔沒有在真機跑過。

## 讀取延遲

正式 DB 的臨時複本（377 MB；bots 2314、runs 11984、turns 47599、messages 88702、relay_requests 2433），量完即刪。SQL 取自 Rust 原始碼：

| 名稱 | 來源 |
|---|---|
| bots | `db::live_bots` |
| runs | `db::active_runs_by_bot` |
| turns | `db::queued_turns_by_bot` |
| messages | `read_marks.rs` 的 `UNREAD_SQL`（`/api/state` 的未讀數） |
| relay_requests | `api.rs` 的 `relay_request_rows`（`open=1`、不限 bot） |

每條各 1,000 次、預備敘述、暖機 20 次、每列掃進 `[]any`。下表是三輪的中位數，單位 ms，主機 load 約 9。兩個驅動在同一份複本上的列數與內容雜湊完全相同。

單緒 p50／p95：

| 查詢（列數） | modernc | modernc＋mmap | mattn |
|---|---|---|---|
| bots（75） | 0.385／0.648 | 0.356／0.643 | 0.351／0.586 |
| runs（20） | 0.155／0.255 | 0.154／0.248 | 0.142／0.231 |
| turns（0） | 0.008／0.013 | 0.008／0.017 | 0.003／0.006 |
| messages（11） | 23.7／30.4 | 14.3／22.1 | 13.6／17.9 |
| relay_requests（3） | 0.745／1.042 | 0.717／1.121 | 2.011／2.790 |

8 個 goroutine 共跑 1,000 次的總時間：

| 查詢 | modernc | modernc＋mmap | mattn |
|---|---|---|---|
| bots | 217 | 182 | 173 |
| runs | 97 | 54 | 76 |
| turns | 8 | 8 | 5 |
| messages | **32891** | 2918 | 2437 |
| relay_requests | **3035** | 139 | 582 |

### modernc 併發倒退的原因

mutex profile 的等待幾乎都在 `pcache1FetchWithMutex`。modernc 以 `SQLITE_ENABLE_MEMORY_MANAGEMENT` 編譯，所有連線共用一把 page cache 鎖，而這把鎖在轉譯出來的 Go 版 pthread 上很貴。`messages` 從 1 併發到 8 併發，每次查詢的 CPU 由 21ms 漲到 107ms。

`mmap_size` 讓讀取繞過 page cache，鎖就不再是瓶頸。加大 `cache_size`（64 MB）沒有用。Rust 端同樣開了這個編譯選項，但用的是原生 pthread，本次沒有量 Rust。

### mmap 的代價

- I/O 錯誤會變成 SIGBUS 讓行程直接死掉，而不是回傳 SQLite 錯誤。
- Windows 上檔案有對映時無法截短（正式 DB 的 `auto_vacuum=0`，目前只有 `VACUUM` 會遇到）。
- 上限 1 GiB；DB 超過後超出的部分走原本的路徑，併發倒退會回來。

## 編譯選項差異

| 選項 | Rust | modernc | mattn |
|---|---|---|---|
| `ENABLE_FTS5`、`ENABLE_STAT4` | 有 | 有 | 沒有（要 build tag） |
| `ENABLE_MEMORY_MANAGEMENT` | 有 | 有 | 沒有 |

目前原始碼沒有用 FTS5 或 virtual table。

## 雙行程寫入（P2-0a）

寫池是 `internal/db` 的 `OpenRW`：`MaxOpenConns(1)`、DSN 帶 `mode=rw`（檔案不存在不建立）與 `_txlock=immediate`，交易一開就是 `BEGIN IMMEDIATE`。寫入交易一律走 `db.WithWriteTx`。

### 寫池守門

寫池的連線掛了 modernc authorizer，這是程式守門，不靠審查：

- 禁區表（`runs`、`turns`、`messages`、`bots`、`projects`、`conversations`、`relay_requests`）的 INSERT／UPDATE／DELETE 一律拒絕。
- 所有 DDL、以及帶值的 PRAGMA（`PRAGMA user_version = …`）一律拒絕；讀取不受限。
- 拒絕的錯誤訊息含 `not authorized`。

測試（`rw_guard_test.go`）用一張暫時加進禁區表的測試表驗證：

- UPSERT（`ON CONFLICT … DO UPDATE`）與 `INSERT OR REPLACE` 寫進禁區表：拒絕，原列不變。
- 允許表上的 trigger 寫禁區表：拒絕，外層的允許寫入一併回滾。
- 外鍵 `ON DELETE CASCADE`／`SET NULL` 從允許的父表刪除、連帶改到禁區子表：拒絕，父列與子列都不變。對照組（子表不在禁區）同一句 DELETE 會正常 CASCADE／SET NULL，證明上面的拒絕不是因為語句本來就失敗。

所以 CASCADE／SET NULL 也會經過 authorizer，不是缺口。先前寫的「已知缺口」是錯的，已刪。

schema 掃描（`TestSchemaHasNoWriteFromAnAllowedTableIntoAForbiddenOne`）：從所有非禁區表出發，沿 `ON UPDATE／DELETE CASCADE／SET NULL／SET DEFAULT` 外鍵與 trigger 本文裡的 `INSERT／UPDATE／DELETE／REPLACE` 目標走遍可達的表，只要碰到禁區表就失敗。現行 `schemaguard/fresh.sql` 掃描結果是零條路徑。測試另外植入一條 CASCADE 外鍵與一支 trigger，確認掃描會抓到。新增表或 trigger 時，這個測試會在 `go test` 裡失敗，不必靠人工審查。

### 交易內不准做非 SQLite I/O

- `WithWriteTx(ctx, db, fn, afterCommit...)`：`fn` 是交易內的唯一工作；`afterCommit` 在 commit 成功、寫鎖已放掉之後才依序執行。`afterCommit` 失敗只記 `slog.Warn`，不影響已提交的寫入（對應守則 4：`/internal/emit` 失敗不回滾）。
- 靜態檢查（`io_guard_test.go`，`TestWithWriteTxCallbacksDoNoOutsideIO`）：用 `go/types` 解析 `WithWriteTx` 的 `fn` 內每一個呼叫實際指向的函式（用 `importer.ForCompiler(…, "source", …)` 解析標準庫，模組內套件從原始碼遞迴型別檢查），不靠套件名字串比對。以下一律列出：
  - 任何 `net/http`、`net`、`os/exec`、`internal/herdr`、`internal/deps` 的函式或方法（含 `*http.Client`、herdr client 上的方法）；
  - `os` 的寫檔函式（`Create`、`WriteFile`、`OpenFile`、`Rename`、`Remove`、`Mkdir`… 等）與 `*os.File` 的所有方法；
  - 模組內的同套件或跨套件函式與方法：遞迴追進去，套用同一組規則；
  - `fn` 不是函式字面值、也無法解析成具名函式時列出（無法檢查）。
- 已知限制：介面方法呼叫（例如 `io.Writer`、`context.Context` 的方法）與函式值（變數裡的函式）無法靜態解析，不列出。第三方套件（非標準庫、非模組內）不做型別解析，其內部的 I/O 不會被追到。`afterCommit` 的參數不在 `fn` 內，不檢查。
- 植入案例（`TestWriteTxIOScanCatchesEveryPlantedCall`）：`s.em.Emit(…)`（方法內呼叫 `http`）、`s.hc.Get(…)`（`*http.Client`）、`s.h.PaneSendText(…)`（herdr client）、`s.helper()`（輔助函式內呼叫 `http.Get`）、直接 `http.Get`，共 5 筆；放在 `afterCommit` 裡的 `http.Get` 不列出。另有 `*os.File` 寫入、`os.Remove`、`net.Dial`、`os/exec.Command` 與無法解析的 callback 的測試。

### 已讀標記（`readmarks` 群組）

`POST /api/bots/{id}/read` 在 `AM_GO_P2_GROUPS` 含 `readmarks` 且 Go 有 emitter（`AM_GATEWAY_SECRET`＋loopback `--upstream`）時由 Go 寫 `bot_reads`，否則整條轉給 Rust。commit 後依序送 `bot_read_seen`（Rust 的 Web Push 已讀處理，標記沒前進也送）與 `bot_read`（只在標記前進時）。`at` 只接受大寫 `T`／`Z`、秒數 00–59 的 RFC 3339；其他寫法（含無法解析的值）轉給 Rust 判斷。

### 交易時間上限與寫入讓步

- 每筆寫入交易的上限是 **2 秒**（`writeTxBudget`），從 BEGIN 到 commit 為止，超過就回 `ErrWriteTxBudget`（`errors.Is` 可判）、整筆回滾。進交易前等寫入通道（見下）的時間不算在內。
- 寫入通道（`writeLane`）：同一個 `*sql.DB` 的交易以 channel 信號量一次一筆進入；每筆 commit 後，下一筆 BEGIN 前至少留 **5 ms**（`writeYield`）的空檔，讓等鎖的 Rust 有機會拿到鎖。空檔期間連線已還給池，沒有握著鎖。
- 為什麼是 5 ms：SQLite 的 busy handler 是固定間隔的 sleep 重試（約 1→100 ms），不會在鎖釋放的瞬間被喚醒。Go 沒有空檔就會立刻重新搶鎖，Rust 的 `busy_timeout` 會被吃光；空檔太小（1–2 ms）在實測中仍有偶發的 1 秒尾巴。下面的掃描說明為什麼 5 ms 是實測的甜蜜點。
- `SQLiteCode` 回傳主代碼（`code & 0xff`），所以 `SQLITE_BUSY`（5，含 517 BUSY_SNAPSHOT）與 `SQLITE_CONSTRAINT`（19，含外鍵、唯一鍵）都能直接比對；`SQLiteExtendedCode` 保留原始擴充代碼。

### 雙行程壓測

測試：`TestRustWriterEvery5msSurvivesAGoBurst`（Rust 每 5 ms 寫一筆，Go 4 個 goroutine 全速寫）與 `TestConcurrentGoAndRustProcessesWriteTheSameDatabase`（Rust 不停頓）。兩者都要設 `AM_P2_RUST_WRITER=<p2_write_stress>`，`AM_P2_STRESS_SECS` 預設 10 秒，`AM_P2_YIELD_MS` 可覆寫讓步值（只用於量測）。

同起點：Rust 印出 `ready`（`open_with` 與 migration 完成後）才開始計時，Go 讀到 `ready` 才啟動寫入。`open_with` 的 write 交易不再與 Go 的寫鎖競爭（先前 20.6 秒的超時就是這段等待）。兩邊各跑 10 秒，Go 比 Rust 晚 `ready` 的訊息延遲（約 ms 級）才開始。每次寫入的延遲是單次 attempt 的時間（含等寫鎖、BEGIN 到 commit、以及 Go 端在通道上的排隊）。

測試環境：Rust 為 `--release` 的 `p2_write_stress`；Go 不加 `-race`（量測用）；臨時 DB 複本，量完即刪；Rust 行程以 PID 記錄，測試結束前 kill（若失敗）。

**每 5 ms 寫入（實際負載）**，三次，yield 5 ms：

| 次 | Go commit | Go p50／p95／max | Rust commit | Rust p50／p95／**max** | 517／BUSY／其他 | Go budget 失敗 |
|---:|---:|---|---:|---|---|---:|
| 1 | 1579 | 24.78／28.38／49.05 ms | 1420 | 0.78／1.88／**8.15 ms** | 0／0／0 | 0 |
| 2 | 1568 | 25.10／28.41／31.12 ms | 1413 | 0.82／1.91／**6.10 ms** | 0／0／0 | 0 |
| 3 | 1544 | 25.43／28.34／146.21 ms | 1415 | 0.79／1.85／**23.86 ms** | 0／0／0 | 0 |

**不停頓的 Rust（最壞情況）**，三次，yield 5 ms：

| 次 | Go commit | Go p50／p95／max | Go budget 失敗 | Rust commit | Rust p50／p95／**max** | BUSY／其他 |
|---:|---:|---|---:|---:|---|---|
| 1 | 47 | 389.68／3008.91／3270.39 ms | 1 | 16167 | 0.63／0.86／**22.96 ms** | 0／0 |
| 2 | 59 | 489.14／2121.12／2398.25 ms | 0 | 15650 | 0.65／0.88／**130.17 ms** | 0／0 |
| 3 | 21 | 1347.33／4395.13／4412.81 ms | 1 | 15250 | 0.66／0.91／**26.76 ms** | 0／0 |

讀法：Rust 的最大等待在兩種負載下都遠低於門檻 2 秒。**代價在 Go 端**：Rust 不停頓時，Go 只拿到約 20–60 筆寫入，其中 0–1 筆撞上 2 秒上限、以錯誤回傳，而不是拖慢 Rust。這是 Go 寫入在被 Rust 占滿時的實際吞吐，不是只有尾巴的問題。

**讓步值掃描**（同一套測試，每種設定各跑一次，yield 0 的數字是先前同一套 harness 的結果）：

| yield | 每 5 ms：Rust max | 每 5 ms：Go commit | 不停頓：Rust max | 不停頓：Go commit ／ budget 失敗 |
|---:|---:|---:|---:|---|
| 0 | **5454 ms（超過 2 秒門檻）** | 19916 | 1934 ms | 12815 ／ 0 |
| 1 | 79 ms | 4861 | 21 ms | 35 ／ 1 |
| 2 | 1047 ms | 1263 | 27 ms | 35–60 ／ 0–1 |
| 5（採用） | 6–24 ms | ~1550 | 17–130 ms | 21–59 ／ 0–1 |
| 10 | 12 ms | 893 | 17 ms | 47 ／ 0 |

yield 0 就是原始的問題：Rust 的寫入等了 5.4 秒（每 5 ms 的情境），Go 幾乎獨占寫鎖。yield 1–2 ms 在 Rust 每 5 ms 的情境下仍有偶發的 1 秒尾巴；yield 5 ms 與 10 ms 的 Rust 尾巴都很短，5 ms 的 Go 吞吐高一倍，所以採用 5 ms。

**沒有解決的部分**：Rust 不停頓時 Go 幾乎拿不到鎖。SQLite 的 busy handler 是輪詢，Rust 的寫入之間沒有空檔，Go 無論怎樣讓步都很難拿到鎖。要根治只能改 Rust 端（例如寫入之間加一點空檔，或把 Rust 的熱路徑批次化）。P2 的寫入路由（turns／messages 以外的表）量遠低於這個情境，但這個限制要在 Wave 2 開工前記在風險清單裡。

**決定**：2 秒上限用盡時，Go 寫入回 **503**，附 `Retry-After: 1`（不回 409，因為那不是衝突，請求本身沒有錯）。寫入路由一律用 `internal/api/apierr` 的 `FromWrite(err, onConstraint...)`：`ErrWriteTxBudget` 與 `SQLITE_BUSY` 回 503；`SQLITE_CONSTRAINT` 回呼叫端給的 Rust 對應錯誤，沒給就是 502 `upstream`。after-commit 的 emit 走 `WithWriteTx` 的 `afterCommit`。

門檻（由測試強制）：

- SQLITE_BUSY（5）與其他錯誤：0 筆（兩種情境都是）。
- Rust 單次寫入最大等待 ≤ 2 秒（兩種情境都是）。
- Go 單次寫入最大等待 ≤ 2 秒加 yield（每 5 ms 的情境）；不停頓的情境只要求 Go 的失敗只能是 budget 失敗。
- 兩邊列數與磁碟上的列數相符，`integrity_check` 為 ok，`foreign_key_check` 為空。

## 沒量到的

- Rust 的 `sqlx` 在同一份資料上對讀取的延遲（本文只比兩個 Go 驅動與寫入通道，不能說比 Rust 快或慢）。
- 讀寫混合的併發（W8 引入後要補）。
- Go 端 `-race` 下的壓測數字（`-race` 會改變時序，本次不量）。
- macOS 與 Windows 上的延遲（沒有把正式資料複製出本機）。
- `mattn` 在 `relay_requests` 單緒慢約 2.8 倍的原因（查詢計畫相同）。

## 入口的外部存取判斷（`access.Guard`）

對外存取是否開著，以 Rust 實際狀態為準：非純 loopback 的請求才向 `--upstream`（限 loopback）查 `GET /api/settings/external-access` 的 `available`，不讀 `config.toml`；查不到就當關閉。空的 `Host` 回 `bad origin`（Go 分不出「沒帶」與「帶空值」，HTTP/1.0 沒帶 `Host` 也一併拒絕）。

## lineage 寫入路由（P2-1a）

`internal/api/lineage` 在 `AM_GO_P2_GROUPS` 含 `lineage` 時接六條 session 血統寫入路由（以 `deps.RouteWrite` 登記），否則轉 Rust。以下請求即使開著也原樣轉 Rust：

- 非 UI token 使用者（bot、child、service）。`Origin`／`Host` 由入口的 `access.Guard` 檢查，瀏覽器請求由 Go 處理。
- 任何 axum `Json` 擷取器可能拒絕的 body，以及 Go 無法確定 chrono 是否接受的 `last_api_at`。
- `create`／`advance` 的 session 屬於某顆 bot、其身份不在 `config.toml`（shell alias 身份只有 Rust 的偵測快取知道）。

Go 回寫 rollout token 時不更新 Rust 的記憶體讀數（`prompt_cache::record_session_total`），由 Rust 的週期讀取補上。

## 寫入路由登記與啟動就緒閘（P2-0c）

Go 接手的寫入路由一律用 `deps.RouteWrite(method, pattern, group, access, handler)` 登記：群組未開或非使用者請求原樣轉 Rust；接手前先經反代探 Rust 的 `GET /api/healthz`，非 200 就把那個回應（狀態碼、body、`Retry-After`、`Content-Type`）原樣回給呼叫端，不進 handler。Rust 啟動中因此回與 `startup_readiness` 相同的 503，Rust 沒起來回反代的 502。

每次寫入都探一次、不快取：寫入是使用者操作等級的低頻，換到 Rust 重啟後沒有過期狀態。探測與寫入之間 Rust 剛好重啟的窗口沒有處理。讀取路由不經這道閘。

## drafts 寫入路由（P2-2a）

`internal/api/drafts` 在 `AM_GO_P2_GROUPS` 含 `drafts` 時接 `PUT /api/drafts/{key}`（以 `deps.RouteWrite` 登記），否則轉 Rust。Go 寫入後以 `/internal/emit` 推 `draft_updated`。以下請求即使開著也原樣轉 Rust：

- 非 UI token 使用者。
- axum `Json` 擷取器可能拒絕的 body，以及帶未知欄位的 body。
- Go 行程沒有 emitter（`AM_GATEWAY_SECRET` 未設，或 `--upstream` 不是 loopback）：寫了卻推不出事件，其他瀏覽器就不會同步。

bot／專案／shell pane 刪除時清草稿仍由 Rust 做。寫入路由共用同一個寫池（`db.SharedRW`），body 解析共用 `internal/api/axumjson`。

`/internal/emit` 的請求帶 gateway secret 但不帶 `X-AM-Client-Addr`，Rust 的 `external_access::guard` 對這條路徑沿用真實連線位址；其他路徑仍把這種請求當外部連線。

## ledger 路由（P2-2d）

`internal/api/ledger` 在 `AM_GO_P2_GROUPS` 含 `ledger` 時接 `GET`／`POST /api/projects/{id}/ledger` 與 `PATCH …/ledger/{item_id}`（資料層在 `internal/ledger`），否則轉 Rust。Go 只處理 UI token 使用者，bot 的讀寫權限判斷仍在 Rust；承辦人必須是專案管理入口的檢查在寫入交易內做。寫入後逐項以 `/internal/emit` 推 `ledger_updated`。

以下請求即使開著也原樣轉 Rust：

- 非 UI token 使用者。
- axum `Json`／`Query` 擷取器可能拒絕或解讀不同的 body 與 query。
- 回應可能需要 `deploy_state` 的情形（要看 Rust 的建置 sha 與 repo）：列出的項目裡有 `answered` 且帶 `deploy_sha` 或交付文字含 sha 的；`PATCH` 的結果會成為這種項目時，在交易內放棄、什麼都不寫再轉。
- 未知狀態的錯誤訊息含 Go 無法照 Rust `Debug` 格式引號化的字元。
- 寫入時 Go 行程沒有 emitter。

收件、孤兒回收、代班改派、提醒仍由 Rust 寫同兩張表；Go 的寫入交易是 `BEGIN IMMEDIATE`，更新帶 `version` 條件。

## prefs 寫入（P2-2b）

`internal/api/prefs` 以 `deps.RouteWrite` 登記（群組 `prefs`）接 `PUT /api/identities/{name}/disabled`、`PUT /api/identities/{name}/agy-kickstart`、`PUT /api/kinds/{kind}/disabled`。以下原樣轉 Rust：沒有 emitter（未設 `AM_GATEWAY_SECRET` 或 upstream 不是 loopback）、非使用者憑證、`axumjson` 不收的 body（含不認得的欄位、重複欄位、陣列形式、超過 2 MiB）。

路徑含字面 `.`、`..` 或空段（`ServeMux` 會回 307 的那些）不進 Go 的路由與靜態檔，整個請求原樣轉 Rust（#2405），順序在 request target 檢查與 `/internal/*` 404 之後。反代遇到 Go 認為需要編碼的位元組只編那幾個，不重編整條路徑（`%2F` 保持原樣）。

Go 入口（`server.New`）對 Rust 的 URI 解析器不收的 request target 先回 400：未編碼的 `<` `>`、DEL、非 UTF-8、path 裡的反引號、query 裡的 `"`；未編碼的 `#` 也回 400（Rust 會截掉後段，Go 取較嚴格的一邊）。
