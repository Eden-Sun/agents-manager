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

寫池的連線掛了 modernc authorizer，這是程式守門，不靠審查：

- 禁區表（`runs`、`turns`、`messages`、`bots`、`projects`、`conversations`、`relay_requests`）的 INSERT／UPDATE／DELETE 一律拒絕。
- 所有 DDL、以及帶值的 PRAGMA（`PRAGMA user_version = …`）一律拒絕；讀取不受限。
- 拒絕的錯誤訊息含 `not authorized`。

已知缺口：SQLite 的外鍵 CASCADE／SET NULL 不經過 authorizer，從允許的父表刪除時會連帶改到禁區表的子列。P2 各路由不得依賴這種刪除，並在寫入路由的單測裡驗證。

壓測（`TestConcurrentGoAndRustProcessesWriteTheSameDatabase`，設 `AM_P2_RUST_WRITER` 才跑，`AM_P2_STRESS_SECS` 預設 10 秒）：臨時 DB 複本，Go 4 個 goroutine 各自 `WithWriteTx`，同時 Rust 行程（`crates/am-base/examples/p2_write_stress.rs`，`open_with`＋`begin_write`）寫同一個 `quota_cache`。三次量測都是 517 與 SQLITE_BUSY 皆 0 筆、0 筆其他錯誤、兩邊列數與磁碟上的列數相符、`integrity_check` 為 ok。

| 次 | Go 提交 | Rust 提交 | 備註 |
|---|---:|---:|---|
| 1 | 24025 | 1367 | 10 秒 |
| 2 | 14835 | 2235 | 10 秒 |
| 3 | 18992 | 8484 | 整次耗時 20.6 秒，超出設定的 10 秒（未查明原因，推測是 Rust 某筆寫入等鎖接近 busy_timeout） |

Go 寫入太密時 Rust 會被餓住（寫鎖由 Go 連續搶到）。沒有錯誤，但單筆寫入最多會等 `busy_timeout`（10 秒）。P2 路由的寫入量遠低於這個壓測，這裡只記成風險。

## 沒量到的

- Rust 同負載的對照（壓測的 Rust 行程是 debug 建置）。
- 讀寫混合的併發（W8 引入後要補）。
- Rust `sqlx` 在同一份資料上的延遲，因此以上只能比兩個 Go 驅動，不能說比 Rust 快或慢。
- macOS 與 Windows 上的延遲（沒有把正式資料複製出本機）。
- `mattn` 在 `relay_requests` 單緒慢約 2.8 倍的原因（查詢計畫相同）。
