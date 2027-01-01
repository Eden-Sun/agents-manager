# 建置快取

正式版是 Go（`godaemon/`），收尾入口 `scripts/check.sh` 只跑 web／ops／ob／go。Rust 原始碼（含 desktop（Tauri）與 Cargo 檔）已自 main 刪除（#2644）；舊 Rust 版只剩分支 `rust-legacy` 可供退回與對照，不再改。

## Go 測試結果重用

- `check.sh` 先跑 `scripts/go-test-mtimes.py`：`godaemon/` 下檔案與目錄的 mtime 設成內容雜湊推出的值（內容相同＝mtime 相同）。結束時重走整棵樹：新的或 ctime 變了卻帶舊 mtime 的項目讓這次檢查失敗。
- 可快取的那組（含單獨重試）在 `/tmp` 的臨時 git repo 裡跑，裡面只有 `godaemon/` 的副本；go 包裝的沙箱只掛這個 repo，所以讀 module 外的檔不論寫法都紅。沒有沙箱（macOS、無 bwrap）就整輪 `-count=1`。
- 子行程讀 `godaemon/` **裡面**的檔，Go 仍看不到：這類套件列進 `scripts/go-uncached.txt`，或在 `internal/repoguard` 的 `reviewedStarts` 記名（以 import 判斷誰起得了子行程）。名單不是證明；**ubuntu-ci 每 24 小時的不快取整樹跑是最後防線**。
- 整輪 `-count=1` 的條件：清單空白／壞掉／指到不存在的東西／整個 `cmd/agents-managerd-go` 一行、`godaemon/` 下有 symlink、同一 worktree 另一個檢查持鎖（`<git dir>/am-go-check.lock`）、腳本失敗。`internal/repoguard` 寫死不快取。
- 快取鹽在 `~/.cache/agents-manager/go-local/test-salt`（反映在 `-timeout`）：缺檔寫隨機值；不快取那輪的 go test 紅了、或結束驗證失敗才換。

## Go

Go 版 daemon 在 `godaemon/`（module `github.com/Eden-Sun/agents-manager/godaemon`），是正式版。工具鏈裝在 `~/.local/go`，不用 sudo、不改系統套件：

```sh
V=go1.27.4
curl -fsSLO "https://go.dev/dl/$V.linux-amd64.tar.gz"
EXP=$(curl -fsSL "https://go.dev/dl/?mode=json&include=all" | jq -r --arg f "$V.linux-amd64.tar.gz" '.[] | select(.version=="'$V'") | .files[] | select(.filename==$f) | .sha256')
echo "$EXP  $V.linux-amd64.tar.gz" | sha256sum -c -
mkdir -p ~/.local && tar -C ~/.local -xzf "$V.linux-amd64.tar.gz"
export PATH="$HOME/.local/go/bin:$PATH"; go version
```

`godaemon/go.mod` 的 `go` 指令與安裝版本相同；升級時兩者一起改。驗證：

```sh
cd godaemon && go build ./... && go vet ./... && go test ./...
```

前端 `/` 由 `embed` 內嵌 `godaemon/internal/webui/dist`（Go 的 embed 不能跨模組外的路徑，所以要先複製）。`bun run build` 後執行 `rm -rf godaemon/internal/webui/dist/* && cp -r web/dist/. godaemon/internal/webui/dist/`；未複製時 `/` 回 503。執行：`go run ./cmd/agents-managerd-go --port 7791`（`--port` 不得為 7788；預設 7791，`--data-dir` 為 `~/.config/agents-manager`）。`GET /healthz` 回 `{"ok":true,"impl":"go"}`。

### 靜態檢查工具（`scripts/check.sh go` 與 ubuntu-ci 的 go 段）

版本釘住如下，工具裝到 `~/go/bin`，不用 sudo：

```sh
GOBIN="$HOME/go/bin" go install honnef.co/go/tools/cmd/staticcheck@v0.8.2
GOBIN="$HOME/go/bin" go install github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0
```

升級時改這裡的版本號並重跑 `scripts/check.sh go`。`check.sh go` 會先把 `~/.local/go/bin`、`~/go/bin` 加進 PATH，依序跑 `go vet ./...`、`staticcheck ./...`、`exhaustive ./...`、`go test -race ./...`（在 `godaemon/`，結果重用的條件見 AGENT-VERIFY「Go 測試結果會重用」）；明確跑 `scripts/check.sh go`，或改動含 `godaemon/` 時，缺任一工具直接 exit 2 並印出缺哪個。full／default／all 模式傳 `scripts/check.sh go lenient`，缺工具只印 `go: 略過（缺 X）` 並繼續，避免沒裝 Go 的主機整個失敗。`-race` 需要 gcc。`godaemon/` 有改動時 `scripts/check.sh changed` 與 ubuntu-ci 只跑 go 段。

### 本機名額（Go，使用者 2026-12-16）

正式機 PATH 上的 `go`（`~/.config/agents-manager/go-shim.sh`，安裝在 `~/.local/go/bin/go`）對 `build`／`vet`／`test` 一律在本機沙箱跑（同目錄的 `go-shim-local.sh`）；名額滿時直接等本機沙箱空位，最多 900 秒（`AGM_GO_LOCAL_WAIT`）。`go build` 不限額（使用者 2026-12-13 裁示），`vet` 維持下表 4／4；負載、可用 RAM 與磁碟檢查照常，不足時不開新的。整套測試（heavy）用 `-p 12` 與 `GOMAXPROCS=12`、`MemoryMax=10G`；其他測試、build 與 vet（light）用 `GOMAXPROCS=6`、`MemoryMax=5G`，CPU 與 IO 權重 20。正式版建置中（`~/.cache/agents-manager/deploy-building` 30 分鐘內）不開新的 test／vet 名額（使用者 2026-12-17：更新建置優先）；這段期間的 `go build` 不等負載閘（RAM 與磁碟仍檢查），CPU 與 IO 權重提到 100，不會卡在已經在跑的 `-race` 測試後面（使用者 2026-12-21）。兩支腳本不進 git，改完要 `install -m 755` 到兩處。2026-12-16 放寬名額：Rust 已自 repo 移除，本機 16 核、62 GB RAM 只剩 Go 測試在跑。

| 類別 | 週末、假日、19:00–08:00（+8） | 平日白天 | 記憶體上限 |
|---|---|---|---|
| 整套測試（`./...` 或 40 個以上套件） | 3 | 2 | 10 GB |
| 其他測試 | 8 | 6 | 5 GB |
| build | 不限 | 不限 | 5 GB |
| vet | 4 | 4 | 5 GB |

- 可用 RAM 低於 16 GB、磁碟低於 40 GB、一分鐘負載到 16（白天 14）時不在本機開新的；正式版建置中的 `go build` 只看 RAM 與磁碟。整套 `-race` 也在本機沙箱跑。
- 沙箱是 bwrap＋systemd scope：獨立的 PID 與網路、空的家目錄與 `/run`、原始碼唯讀、CPU 權重 20。所以碰不到正式 daemon、herdr 與憑證，也不能連外。要寫回原始碼（更新 golden 檔、`go generate`）時不適用。
- 快取是 `~/.cache/agents-manager/go-local/gocache`，各工作樹共用同一個沙箱路徑（所以測試結果也能跨工作樹重用）；每小時最多一次清掉一天沒用到的檔。
- `go build -o <檔>` 與 profile 類旗標不進沙箱，維持直接在本機執行。
- 實測（16 核、62 GB）：一份整套測試 358 秒、2.0 GB；三份同時 385 秒、各約 2.0 GB。

### `-race` 的分片與順序

`scripts/race-shards.sh` 把 `cmd/agents-managerd-go` 分成 5 片，和「其餘套件」那一個 `go test` 同時跑；16 核以上的機器，其餘套件以 `-p=16` 同時跑 16 個（測試多半在等待，沙箱預設的 12 個用不滿 CPU）。`scripts/race-weights.tsv` 是實測秒數（`pkg <秒> <套件相對路徑>`、`test <秒> <測試名>`）：5 片用「秒數長的先放進目前最空的那片」分配，沒列到的測試算 0.2 秒；其餘套件照秒數由慢到快傳給 `go test -p`（它照引數順序開跑），沒列到的排在後面、維持原順序。權重檔過期、空白或不存在只會讓分配變差，不會漏測：5 片併集必須剛好等於 `go test -list`，否則直接失敗。只列套件約 15 秒以上、測試約 1 秒以上的；明顯失衡時照最新的 `ubuntu-ci` 完整 log 更新。

### `quick` 輕量檢查與 `changed` 公平排隊

- `scripts/check.sh quick`（worker 推前用）：與 `changed` 共用靜態檢查與 `RACE_GOFLAGS` 快取，但 Go 測試限制在改動套件＋直接 import 者（`-race`、`GOMAXPROCS=4 -p=4 -parallel=8`）加上 `cmd/agents-managerd-go` 相關測試（無 `-race`），最多 3 份同時執行（`CHECK_QUICK_SLOTS=3`），不排進重型佇列；觸及 `schemaguard`、`auth/policy`、`db`、`ports`、`go.mod`／`go.sum` 或 `full` 時退回 `changed`。
- `scripts/check-queue.sh`（`changed` 負載閘前的公平排隊）：在 `${XDG_CACHE_HOME:-$HOME/.cache}/agents-manager/check-queue` 以 `flock`（macOS 用 `python3 fcntl.flock`）與遞增票號維持 FIFO，一次只放行一份 `changed` 進入負載閘與 16 核 `-race` 分片，避免多份 `changed` 同時佔滿核心並互相搶輪詢。持有者或排隊者被殺時核心自動釋放鎖。

### `-race` 不檢查 SQLite 函式庫

`-race` 會把 `modernc.org/sqlite`（C 轉成的 Go）也加上檢查，資料庫多的測試因此慢約 6 倍。`scripts/race-shards.sh` 的 `RACE_GOFLAGS`、`.github/workflows/ci.yml` 與本機沙箱的 `go-shim-local.sh` 都以 `GOFLAGS` 關掉 `modernc.org/...` 的 race 與 checkptr，只留驅動層 `modernc.org/sqlite` 本身；我們自己的程式與其他依賴照常檢查。三處的值要一致，否則編譯快取不共用。自己設了 `GOFLAGS` 就以自己的為準；要連 SQLite 一起檢查時用 `GOFLAGS=-mod=readonly`。

### schema 守門（Go 版）

`godaemon/internal/schemaguard` 移植 Rust `schema_guard` 的正規化、約束子句、`dump`、FNV-1a 指紋與漂移核對。釘住的版本與指紋不手抄：`cd godaemon/internal/schemaguard && go generate` 從 `schemaguard.History()`（凍結的基底版加上 `Migrations`）的最後一版產生 `pinned_gen.go`；`TestPinnedMatchesHistory` 會核對，過期就重跑 generate。

標準答案是 `internal/schemaguard/fresh.sql`，即全新 DB 的 `sqlite_master`（依 `sqlite3 -readonly <db> "SELECT sql || ';' FROM sqlite_master WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite_%' ORDER BY CASE type WHEN 'table' THEN 0 WHEN 'index' THEN 1 ELSE 2 END, name;"` 匯出）。`TestFreshDBFingerprintMatchesPinned` 要求它的指紋等於釘住的值；schema 升版時必須重新匯出，否則測試會紅。

`schemaguard.Check(ctx, db)`：`PRAGMA user_version` 不等於釘住版本就拒絕啟動（Go 版不跑 migrate）；與標準答案有漂移就拒絕並印出差異。SQLite 驅動暫用 `modernc.org/sqlite`（純 Go）；W2 結論若採 mattn，只換 blank import。
