# 建置快取

正式版是 Go（`godaemon/`），收尾入口 `scripts/check.sh` 只跑 web／ops／ob／go。Rust 原始碼（含 desktop（Tauri）與 Cargo 檔）已自 main 刪除（#2644）；舊 Rust 版只剩分支 `rust-legacy` 可供退回與對照，不再改。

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

前端 `/` 由 `embed` 內嵌 `godaemon/internal/webui/dist`（Go 的 embed 不能跨模組外的路徑，所以要先複製）。`bun run build` 後執行 `rm -rf godaemon/internal/webui/dist/* && cp -r web/dist/. godaemon/internal/webui/dist/`；未複製時 `/` 回 503。`scripts/go-remote.sh` 直接執行 Go 指令時，會編出 `agents-managerd-go` 才多送這個被忽略的目錄，遠端沒有 `index.html` 就印警告。透過 `sh`、`bash` 或 `zsh` 的 `-c` 執行時，指令字串只要同時含有 `go` 和 `build`、`install`、`run` 其中之一就送，即使只出現在 `echo` 文字裡也一樣，缺檔時不警告。執行：`go run ./cmd/agents-managerd-go --port 7791`（`--port` 不得為 7788；預設 7791，`--data-dir` 為 `~/.config/agents-manager`）。`GET /healthz` 回 `{"ok":true,"impl":"go"}`。

### 靜態檢查工具（`scripts/check.sh go` 與 ubuntu-ci 的 go 段）

版本釘住如下，工具裝到 `~/go/bin`，不用 sudo：

```sh
GOBIN="$HOME/go/bin" go install honnef.co/go/tools/cmd/staticcheck@v0.8.2
GOBIN="$HOME/go/bin" go install github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0
```

升級時改這裡的版本號並重跑 `scripts/check.sh go`。`check.sh go` 會先把 `~/.local/go/bin`、`~/go/bin` 加進 PATH，依序跑 `go vet ./...`、`staticcheck ./...`、`exhaustive ./...`、`go test -race -count=1 ./...`（在 `godaemon/`）；明確跑 `scripts/check.sh go`，或改動含 `godaemon/` 時，缺任一工具直接 exit 2 並印出缺哪個。full／default／all 模式傳 `scripts/check.sh go lenient`，缺工具只印 `go: 略過（缺 X）` 並繼續，避免沒裝 Go 的主機整個失敗。`-race` 需要 gcc。`godaemon/` 有改動時 `scripts/check.sh changed` 與 ubuntu-ci 只跑 go 段。

### 本機名額（Go，使用者 2026-12-16）

正式機 PATH 上的 `go`（`~/.config/agents-manager/go-shim.sh`，安裝在 `~/.local/go/bin/go`）對 `build`／`vet`／`test` 一律在本機沙箱跑（同目錄的 `go-shim-local.sh`）：3060 遠端建置機已於 2026-12-16 退役，不再送遠端；名額滿時直接等本機沙箱空位，最多 900 秒（`AGM_GO_LOCAL_WAIT`）。`go build` 不限額（使用者 2026-12-13 裁示），`vet` 維持下表 4／4；負載、可用 RAM 與磁碟檢查照常，不足時不開新的。整套測試（heavy）用 `-p 12` 與 `GOMAXPROCS=12`、`MemoryMax=10G`；其他測試、build 與 vet（light）用 `GOMAXPROCS=6`、`MemoryMax=5G`，CPU 與 IO 權重 20。正式版建置中（`~/.cache/agents-manager/deploy-building` 30 分鐘內）不開新的 test／vet 名額（使用者 2026-12-17：更新建置優先）；這段期間的 `go build` 不等負載閘（RAM 與磁碟仍檢查），CPU 與 IO 權重提到 100，不會卡在已經在跑的 `-race` 測試後面（使用者 2026-12-21）。兩支腳本不進 git，改完要 `install -m 755` 到兩處。2026-12-16 放寬名額：Rust 已自 repo 移除，本機 16 核、62 GB RAM 只剩 Go 測試在跑。

| 類別 | 週末、假日、19:00–08:00（+8） | 平日白天 | 記憶體上限 |
|---|---|---|---|
| 整套測試（`./...` 或 40 個以上套件） | 3 | 2 | 10 GB |
| 其他測試 | 8 | 6 | 5 GB |
| build | 不限 | 不限 | 5 GB |
| vet | 4 | 4 | 5 GB |

- 可用 RAM 低於 16 GB、磁碟低於 40 GB、一分鐘負載到 16（白天 14）時不在本機開新的；正式版建置中的 `go build` 只看 RAM 與磁碟。整套 `-race` 也在本機沙箱跑。
- 沙箱是 bwrap＋systemd scope：獨立的 PID 與網路、空的家目錄與 `/run`、原始碼唯讀、CPU 權重 20。所以碰不到正式 daemon、herdr 與憑證，也不能連外。要寫回原始碼（更新 golden 檔、`go generate`）時不適用。
- 快取是 `~/.cache/agents-manager/go-local/gocache`，各工作樹共用同一個沙箱路徑；每小時最多一次清掉一天沒用到的檔。
- `go build -o <檔>` 與 profile 類旗標不進沙箱，維持直接在本機執行。
- 實測（16 核、62 GB）：一份整套測試 358 秒、2.0 GB；三份同時 385 秒、各約 2.0 GB。

### `-race` 的分片與順序

`scripts/race-shards.sh` 把 `cmd/agents-managerd-go` 分成 5 片，和「其餘套件」那一個 `go test` 同時跑；16 核以上的機器，其餘套件以 `-p=16` 同時跑 16 個（測試多半在等待，沙箱預設的 12 個用不滿 CPU）。`scripts/race-weights.tsv` 是實測秒數（`pkg <秒> <套件相對路徑>`、`test <秒> <測試名>`）：5 片用「秒數長的先放進目前最空的那片」分配，沒列到的測試算 0.2 秒；其餘套件照秒數由慢到快傳給 `go test -p`（它照引數順序開跑），沒列到的排在後面、維持原順序。權重檔過期、空白或不存在只會讓分配變差，不會漏測：5 片併集必須剛好等於 `go test -list`，否則直接失敗。只列套件約 15 秒以上、測試約 1 秒以上的；明顯失衡時照最新的 `ubuntu-ci` 完整 log 更新。

### `-race` 不檢查 SQLite 函式庫

`-race` 會把 `modernc.org/sqlite`（C 轉成的 Go）也加上檢查，資料庫多的測試因此慢約 6 倍。`scripts/race-shards.sh` 的 `RACE_GOFLAGS`、`.github/workflows/ci.yml` 與本機沙箱的 `go-shim-local.sh` 都以 `GOFLAGS` 關掉 `modernc.org/...` 的 race 與 checkptr，只留驅動層 `modernc.org/sqlite` 本身；我們自己的程式與其他依賴照常檢查。三處的值要一致，否則編譯快取不共用。自己設了 `GOFLAGS` 就以自己的為準；要連 SQLite 一起檢查時用 `GOFLAGS=-mod=readonly`。

### Go 檢查走遠端建置機（#2507）

3060 遠端建置機已於 2026-12-16 退役（正式機的 `go-remote.env` 已停用），`scripts/check.sh` 預設全在本機跑；`scripts/go-remote.sh` 仍留在 repo 作為可選工具，日後若另設遠端建置機再依下文設定。

本機負載高時 `go test -race ./...` 會拖到逾時，`scripts/check.sh` 的 go 段可以改在遠端建置機跑。設定放 repo 外，不進 git：環境變數 `AGM_GO_REMOTE`（`user@host`）與 `AGM_GO_REMOTE_SSH_OPTS`（額外 ssh 參數，例如 ControlPath），或寫成 `~/.config/agents-manager/go-remote.env`（shell 語法，`scripts/go-remote.sh` 每次執行自動 source；路徑可用 `AGM_GO_REMOTE_ENV` 改，不存在就當沒設定）。遠端要有同版 Go（`~/.local/go/bin`）與 gcc。

- `scripts/go-remote.sh <指令…>`：把目前工作樹（`git ls-files -co --exclude-standard`，含未提交與未追蹤未忽略的檔；`godaemon/` 以外的圖片、字型等媒體檔不送）打包送到遠端 `~/agm-ci/<AM_AGENT_NAME 或使用者>-<工作樹路徑雜湊>/`（每棵工作樹固定一個目錄，先清再解），在其中的 `godaemon/` 執行指令，stdout／stderr 與結束碼原樣帶回；順手清掉遠端超過 24 小時沒動的 `~/agm-ci/*`。`--probe` 只測連線、`--sync-only` 只送檔、`--no-sync` 沿用上次送的目錄。結束碼：3 未設定、75 連不上（ssh 一律 `BatchMode=yes`、`ConnectTimeout=10`）。
- `scripts/check.sh` 的 go 段：遠端可用時 gofmt 留在本機，其餘（vet、staticcheck、exhaustive、三平台 build／vet、`go test -race`）先送一次檔再逐步走遠端；遠端缺 staticcheck／exhaustive 或版本不同，就照本機那支的版本（本機沒有就用上面釘住的版本）在遠端 `go install`。受影響套件仍在本機用 `go list` 算。沒設定或連不上時印一行說明，退回本機原行為。走遠端時，`changed` 只有 go 部分（或明確跑 `check.sh go`）就不等 `CHECK_MAX_LOAD` 負載閘；還有其他部分時照常等。
- ops 測試由 `check.sh` 以 `AGM_GO_REMOTE_ENV=/dev/null AGM_GO_REMOTE=` 執行，測試裡的 check.sh 不會碰到真的遠端。

### 合併 Go 分支（`scripts/go-merge.sh`，#2564）

`scripts/go-merge.sh <分支>`（go-p3 階段內用這個）：分支先推到 origin；腳本把它併進最新的 `origin/go/stage1`（merge commit），遠端 `gofmt -l` 乾淨、`go build ./...` 編得過就推。不跑測試、`vet` 與 `ci-rules_test.sh`，也不查 `ci-rules.tsv` 重複樣式；撞到別人先推自動重併重編，最多 5 次。`--stage [基底] <分支>` 是同一個模式的別名，可另外指定基底（不可以是 `main`；只給一個名字時那是分支）。衝突處理、暫時 worktree、遠端目錄與結束碼同下。

**推 main 必須明確帶 `--main`**（階段結束才用）：`scripts/go-merge.sh --main [--checked] <分支>`。在暫時的 worktree 把 `origin/<分支>` rebase 到最新 `origin/main`，跑 `scripts/ci-rules_test.sh` 與遠端 Go 全套（`gofmt -l`、`go build`、`go vet`、`go test -race -count=1`，都是 `./...`），綠了直接推上 `origin/main`（不 force），印出 hash。主樹不動，可以多人同時跑。

- 衝突：列出檔案、還原、exit 3。只有 `docs/GO-DAEMON.md` 與 `scripts/ci-rules.tsv` 兩邊都留；但 `ci-rules.tsv` 合出同一樣式兩列不同內容時只有第一列會生效，一樣 exit 3。
- 改動屬於 web、ops、ob、go 的檢查範圍（照 `scripts/ci-rules.tsv`；`ci-rules.tsv`、`ci-rules-golden.tsv`、`p3_pending*` 除外）就 exit 6：先在分支上跑 `scripts/check.sh changed`，綠了再加 `--checked`。`--checked` 只放行這一關，Go 全套照跑。
- 別人先推了主幹：重接、只重跑受影響的套件（`scripts/check-go-affected.sh`，與上一輪驗過的內容比），最多 3 次，再撞就 exit 5。推送被拒但主幹沒變也是 exit 5，不重試。
- 遠端設定同上；沒設定 exit 2，連不上或中途斷線 exit 75，**不退回本機**。每次用新的 `~/agm-merge/run.*`，跑完就刪；`~/agm-merge/w/<k>.d` 是固定名額路徑（8 個），讓 Go 編譯快取不隨目錄失效。不碰 `go-remote.sh` 的 `~/agm-ci`。
- 檢查失敗 exit 4。staticcheck、exhaustive 與三平台 build 不在這裡跑，分支自己的 `scripts/check.sh changed` 才有。

### schema 守門（Go 版）

`godaemon/internal/schemaguard` 移植 Rust `schema_guard` 的正規化、約束子句、`dump`、FNV-1a 指紋與漂移核對。釘住的版本與指紋不手抄：`cd godaemon/internal/schemaguard && go generate` 從 `schemaguard.History()`（凍結的基底版加上 `Migrations`）的最後一版產生 `pinned_gen.go`；`TestPinnedMatchesHistory` 會核對，過期就重跑 generate。

標準答案是 `internal/schemaguard/fresh.sql`，即全新 DB 的 `sqlite_master`（依 `sqlite3 -readonly <db> "SELECT sql || ';' FROM sqlite_master WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite_%' ORDER BY CASE type WHEN 'table' THEN 0 WHEN 'index' THEN 1 ELSE 2 END, name;"` 匯出）。`TestFreshDBFingerprintMatchesPinned` 要求它的指紋等於釘住的值；schema 升版時必須重新匯出，否則測試會紅。

`schemaguard.Check(ctx, db)`：`PRAGMA user_version` 不等於釘住版本就拒絕啟動（Go 版不跑 migrate）；與標準答案有漂移就拒絕並印出差異。SQLite 驅動暫用 `modernc.org/sqlite`（純 Go）；W2 結論若採 mattn，只換 blank import。
