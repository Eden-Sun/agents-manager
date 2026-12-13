# Rust 建置引擎與快取

## Blaze 開發建置

`scripts/project-cargo.sh` 是本專案開發用的 Cargo 入口，Linux／Mac 預設 `AGM_RUST_ENGINE=blaze`，對 build/run 要求 Blaze；缺工具／工具鏈時直接失敗，不自動退回 Cargo。明確設 `AGM_RUST_ENGINE=cargo` 才切換原生 Cargo；相容用的 `auto` 也須明確設定，才允許缺工具時 fallback。受管 Cargo shim 會往目前目錄的祖先找 `.cargo/agm-blaze` 與這支腳本，兩者同時存在才轉交；其他專案不受影響。轉交發生在拿名額之前，再以 `cargo blaze …`（舊版 release 用 `cargo ra-jit …`）進入既有 shim，仍只租一個建置名額，不直接呼叫加速器繞過排程。`cargo dev` 的 xtask 建 daemon 也使用此入口。daemon 換版後新寫入／刷新過的 shim 才會有自動轉交；換版前或非受管 shell 直接使用腳本。

```sh
scripts/install-blaze.sh --source
AGM_RUST_ENGINE=blaze scripts/project-cargo.sh build -p agents-managerd
AGM_RUST_ENGINE=blaze scripts/project-cargo.sh run -p agents-managerd -- serve
scripts/project-cargo.sh test -p xtask
AGM_RUST_ENGINE=cargo scripts/project-cargo.sh build -p agents-managerd
```

安裝器固定上游 installer 的 commit，下載的 release 依上游 SHA256SUMS 校驗。工具放 `~/.local/share/agents-manager/blaze/bin`，不寫使用者 Cargo 設定、不執行 `blaze enable`；`AGM_BLAZE_INSTALL_HOME` 可改安裝位置，執行時以 `AGM_BLAZE_BIN` 指到對應 bin。入口把這個目錄加在 PATH 尾端，不蓋掉受管 Cargo shim。安裝器可能下載 Rust 1.99.0 與 rust-src；入口以 `rustup which --toolchain 1.99.0 rustc` 解析並確認編譯器是可執行的一般檔案，不為每次暖建置額外啟動 rustc 查版本；執行仍指定 `RUSTUP_TOOLCHAIN=1.99.0`，使 rustc 輸出與 Blaze 的 ABI 一致，不以其他版本的產物拼接。升級 Blaze 時需重新核對其工具鏈要求。10/20 nightly 不支援 `RA_JIT_MEMORY_MAX`；預設 archive 安裝遇到它會失敗，不寫能力標記。`--source` 改以 Git commit hash 核對同一個固定 revision，在負載／記憶體閘後透過受管 Cargo 建置；六個程式以暫存檔 rename 更新，不覆寫正在執行的舊程式。安裝器檢查引擎含記憶體預算支援後，才寫入 `.agm-blaze-memory-v1`；入口要求標記存在且不早於引擎 binary，未核對的舊工具 auto 退回 Cargo、明確 blaze 則失敗，不能默默沿用無預算服務。

| 路徑 | 執行方式 |
|---|---|
| 預設 profile 的 `build`／`run` | Blaze；完整保留參數與退出碼 |
| `--release`／`-r`、顯式 `--profile`／`--target`、JSON 診斷、`-Z` | 原生 Cargo |
| `test`（含明確要求 blaze）、`check`、Clippy、fmt、顯式 `+toolchain`、其他 Cargo 子指令 | 原生 Cargo |
| `scripts/check.sh`、Ubuntu CI、macOS 原生驗證、正式打包 | 原生 Cargo／rustc，作為最終驗證 |

明確設定 `AGM_RUST_ENGINE=auto` 才會在不支援的主機、缺工具或缺 Rust 1.99.0 時明講並回到 Cargo；`AGM_RUST_ENGINE=blaze` 遇到這些條件則失敗，方便確認實際有走加速器。支援主機是 Linux x86-64／aarch64 與 macOS arm64。編譯或測試已執行而失敗時，入口不重試成另一條成功路徑。Blaze 自身的相容性 fallback 由上游管理；看到 `[ra-jit]` 才表示該輪由引擎建置。`test` 一律原樣交回 Cargo，保留 #1853 的遠端 worker 選擇（包含 r7）、遠端 target 池與測試執行緒上限；即使 `AGM_RUST_ENGINE=blaze` 也不改此路徑。這個取捨避免把多 agent 測試由 r7 移回 Ubuntu 16 核主機；本導入不以未量測的 JIT 測試負載取代既有分流。Blaze build/run 留在呼叫主機，以重用當地記憶體快取。

Mac 同樣預設要求 Blaze；缺工具時失敗，須明確設 `AGM_RUST_ENGINE=cargo` 才切換。執行編譯前，agent 仍須依共用負載／記憶體閘等到 normal；Mac 原生驗證一律走 `scripts/check.sh macos-local`，不能略過閘門。

Blaze 把分析資料與機器碼留在每個使用者共用的背景服務；首次建置、依賴／manifest／建置輸入變動仍可能走 Cargo，局部函式修改才適合快路徑。本專案 daemon 的 `build.rs` 會輸出 commit SHA 與髒樹標記；切換 commit 或 clean→dirty 改變這些輸出時，Blaze 會要求 Cargo 重建再重新載入，所以不能把小型 xtask 的加速倍數套到每一輪 daemon 建置。每個 target dir 照舊獨立，既有 sccache wrapper 照舊處理 rustc 呼叫。背景 worker 可吃數 GiB，且命令結束後仍存在。

- **已知：Blaze（`ra-jit`）debug 建置的 `agents-managerd serve` 啟動後立刻 `Illegal instruction`（rc 132，2026-12-03 實測）**；同一棵樹 `AGM_RUST_ENGINE=cargo` 的 debug 建置正常運行。排查 debug serve 的啟動問題時先用 `AGM_RUST_ENGINE=cargo` 重建再判斷（#2268）。

### 首次 warm build 的正確性 guard

固定 c8 引擎保存的 dep-info 只有 crate 根檔案，可能漏掉模組修改，讓新載入的 worker 把舊 rustc 產物當作目前來源。入口強制 `RA_JIT_RUSTC_BASE=0` 與 `BLAZE_RUSTC_BASE=0`，由 Blaze 先編自己的完整基底，再對後續修改做增量 patch。`[ra-jit]` 或退出碼 0 不足以證明內容更新，驗證須核對程式輸出。這不改 build/run 的 Blaze 預設，也不改 test／release 的 Cargo 路徑或 SHA／dirty 身分。

此設定不在上游 worker 身分鍵內，因此使用 `native-base-v1` 子目錄隔離先前 worker。入口不殺舊共享服務、不預熱；舊服務照既有閒置政策退出。過渡時兩個 namespace 可能暫時並存，記憶體預算分別計算。首次載入須編完整基底，成本依 workspace 與 worker 狀態而異；暖修改仍使用 Blaze patch。一次隔離完整 daemon 實測中，原生 Cargo 冷建置 279.84 秒，Blaze 426.00 秒（慢約 52%），採樣合計 RSS 峰值分別為 5.40／15.77 GiB；同一 leaf 模組連續三次暖修改為 0.524／0.415／0.382 秒，逐次立即執行均得到新值。該私有實測使用 60 秒閒置，預載 daemon 曾在 Cargo 階段退出，因此冷成本不等同正式 600 秒設定；未做原生暖建置對照，也不外推其他模組或 Mac。

Linux 可明確執行 `python3 scripts/project-cargo_blaze_fixture.py --run` 驗證小型真實 fixture；需已安裝 Blaze。它先過負載／記憶體閘，使用私有 namespace、記錄並清理自己的 PID，逐次驗 build/run、模組修改、語法錯誤與修復後輸出，失敗立即停，不以等待或重跑掩蓋首次錯誤；有界等待只用於確認私有程序收尾退出。此檢查不自動加入 ops；JSON 與 log 留在它印出的暫存目錄。

### 背景服務預算與清理

入口在啟動 Blaze 前設定 `RA_JIT_MEMORY_MAX=8G`、`RA_JIT_IDLE_SECS=600`（並同步同名 BLAZE 前綴值）。`AGM_BLAZE_MEMORY_MAX`／`AGM_BLAZE_IDLE_SECS` 可明確覆寫。`RA_JIT_HOME` 與 `BLAZE_HOME` 同值，固定到專案共用 namespace `~/.cache/agents-manager/blaze/native-base-v1`（`AGM_BLAZE_RUNTIME_HOME` 可覆寫基底目錄，仍加上 `/native-base-v1`），避免接到已用上游「半台記憶體、30 分鐘」預設啟動的使用者全域服務。工作樹共用這個 namespace，不是一個 worktree 一顆服務；設定在服務啟動時讀取，修改後須等它正常閒置退出，或先協調所有使用者再重啟。

8G 是 worker **軟預算，不是 RSS 硬上限**：上游不會為此終止正在載入／處理請求的 worker，最後使用的 worker 亦可能保留。預算不能取代負載／記憶體閘，也不能當成保證峰值低於 8 GiB。daemon 本身負責閒置 600 秒後退出並回收 worker；agent 負責結束自己啟動的前景 build/run 與暫存工作樹。共享服務仍有其他使用者時不得由單一 agent 擅自清掉；隔離實測服務由啟動者記錄 PID，完成後只清自己的 PID。

### 三工作樹 RSS 實測與預設取捨

Ubuntu 16 vCPU、約 63 GiB RAM，Rust 1.99.0、上游固定 source `c8e5f6a88ae3eb61179d3fd20bd6afc871ca48e5`（blaze 0.1.0）。三個隔離 worktree／target 同時以明確 blaze 模式建置 `agents-managerd`，每秒採樣自己的 daemon、worker 與其子行程 RSS；前景 Cargo／rustc 另計。三次冷建置與三次暖建置均成功，各工作樹均由引擎服務。

| 指標 | RSS |
|---|---:|
| 背景服務與子行程峰值 | 23.33 GiB |
| 六次建置完成後，30 秒穩態中位數 | 20.76 GiB |
| 前景 Cargo／rustc 合計峰值（不同時間點，不能相加） | 14.95 GiB |

最後一個 worker 同時持有多個 worktree 的資料時，不會因 8G 軟預算被驅逐；因此這個預算不足以界定本專案的常駐 RSS。Linux／Mac 的 build/run 採預設加速；實際記憶體使用仍須按此量測與主機狀態評估，不能以 8G 預算推定實際 RSS。大型量測服務完成穩態採樣後由啟動者以記錄的 PID 清理，600 秒閒置退出另以輕量隔離服務驗證，避免長時間占住約 21 GiB。

狀態查詢須帶相同 namespace，例如 `RA_JIT_HOME="$HOME/.cache/agents-manager/blaze" ~/.local/share/agents-manager/blaze/bin/ra-jit status`。遇到產物／診斷差異，以 `AGM_RUST_ENGINE=cargo` 重現，最終以 `CHECK_RUST=1 scripts/check.sh changed`（推送前不跑，由 lead 安排）與 CI 結果為準。


## sccache 相依快取

`.cargo/config.toml` 的 `build.rustc-wrapper` 指到 `scripts/sccache-wrapper.sh`。這一層與 Blaze 的記憶體編譯快取不同：它快取 rustc 呼叫的產物，不能省掉 Cargo 本身的調度與連結。

- 帶 `-C incremental=…` 或 `-Cincremental=…` 的 workspace crate 原樣交給 rustc，不經過 sccache，也不做 server 探測，保留同一工作樹內的 Cargo 增量編譯。
- 其餘呼叫在 sccache 已安裝且 `--show-stats` 探測成功時使用快取；缺工具或探測失敗就原樣執行 rustc。真正的編譯錯誤仍原樣傳回。
- 預設 `SCCACHE_DIR=~/.cache/agents-manager-sccache`、`SCCACHE_CACHE_SIZE=10G`，呼叫端可覆寫。每台主機的工作樹共用此快取，各自的 `CARGO_TARGET_DIR` 與 Cargo 建置名額保持獨立。
- 不假設換工作樹就會命中；Rust 的產物與建置輸入含有路徑差異，實際收益以 `sccache --show-stats` 為準，不共用或手動搬移不同設定的 target 產物。

### 決策紀錄

- **保留工作樹與 target 隔離（#91）**：各 worktree 使用自己的 `CARGO_TARGET_DIR`，避免 Cargo 鎖與半成品互相干擾；sccache 只作額外快取層，不以共用 target 取代隔離。
- **sccache 0.18.0 的跨 target 限制**：以無 build.rs 的 `once_cell` 重現，同一 target 重編命中 2/2，換 target 後命中 0/2。這個版本的 Rust 快取鍵與各 worktree 獨立 target 的安排存在路徑相關衝突，不能預期跨工作樹命中；`SCCACHE_BASEDIRS` 的 Rust 路徑也未實作，單改此設定不能解決。保留 wrapper 與可選依賴設計，不承諾跨 target 的收益；實際命中仍以統計為準。
- **保留 workspace incremental（#1440）**：sccache 不支援 Rust 增量編譯。2026-10-11 把 workspace crate 送進 sccache 後，ubuntu-ci daemon 段中位數由 **1m44 增至 8m12**。因此遇到兩種 `-C incremental=…` 寫法都直接呼叫 rustc，連快取健康探測也省掉；不刪除或改寫 incremental 旗標。registry 依賴仍可使用 sccache。
- **退回不掩蓋失敗**：缺 sccache 或編譯前的健康探測失敗時使用原生 rustc；真正編譯開始後的失敗照實回傳。Blaze 加在 Cargo 入口，沿用這些決定。

```text
開發 build/run → project-cargo → 受管 Cargo shim／名額 → Blaze
                                                         └ 首次／相容性 fallback → Cargo → sccache wrapper → rustc
原生 test／驗證／release → 受管 Cargo shim／既有遠端流程 → Cargo → sccache wrapper → rustc
```

`bash scripts/project-cargo_test.sh` 驗證入口選擇、參數與錯誤傳遞；`bash scripts/sccache-wrapper_test.sh` 驗證相依快取的退回與增量行為。Cargo shim 的原生測試另外驗證 Blaze 只租用一個名額，以及測試執行緒不能超過名額上限；Mac 收尾入口見 [AGENT-VERIFY.md](AGENT-VERIFY.md)。

## Go（遷移中）

Go 版 daemon 在 `godaemon/`（module `github.com/Eden-Sun/agents-manager/godaemon`），P0 只有骨架，尚未接正式流量。工具鏈裝在 `~/.local/go`，不用 sudo、不改系統套件：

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

前端 `/` 由 `embed` 內嵌 `godaemon/internal/webui/dist`（Go 的 embed 不能跨模組外的路徑，所以要先複製）。`bun run build` 後執行 `rm -rf godaemon/internal/webui/dist/* && cp -r web/dist/. godaemon/internal/webui/dist/`；未複製時 `/` 回 503。`scripts/go-remote.sh` 直接執行 Go 指令時，會編出 `agents-managerd-go` 才多送這個被忽略的目錄，遠端沒有 `index.html` 就印警告。透過 `sh`、`bash` 或 `zsh` 的 `-c` 執行時，指令字串只要同時含有 `go` 和 `build`、`install`、`run` 其中之一就送，即使只出現在 `echo` 文字裡也一樣，缺檔時不警告。執行：`go run ./cmd/agents-managerd-go --port 7791`（`--port` 不得為 7788；預設 7791（7790 是 Rust daemon 內部在用），`--data-dir` 為 `~/.config/agents-manager`）。`GET /healthz` 回 `{"ok":true,"impl":"go"}`。

### 靜態檢查工具（`scripts/check.sh go` 與 ubuntu-ci 的 go 段）

版本釘住如下，工具裝到 `~/go/bin`，不用 sudo：

```sh
GOBIN="$HOME/go/bin" go install honnef.co/go/tools/cmd/staticcheck@v0.8.2
GOBIN="$HOME/go/bin" go install github.com/nishanths/exhaustive/cmd/exhaustive@v0.18.0
```

升級時改這裡的版本號並重跑 `scripts/check.sh go`。`check.sh go` 會先把 `~/.local/go/bin`、`~/go/bin` 加進 PATH，依序跑 `go vet ./...`、`staticcheck ./...`、`exhaustive ./...`、`go test -race -count=1 ./...`（在 `godaemon/`）；明確跑 `scripts/check.sh go`，或改動含 `godaemon/` 時，缺任一工具直接 exit 2 並印出缺哪個。full／default／all 模式傳 `scripts/check.sh go lenient`，缺工具只印 `go: 略過（缺 X）` 並繼續，避免沒裝 Go 的主機整個失敗。`-race` 需要 gcc。`godaemon/` 有改動時 `scripts/check.sh changed` 與 ubuntu-ci 只跑 go 段。

### 本機名額（Go，使用者 2026-12-12）

正式機 PATH 上的 `go`（`~/.config/agents-manager/go-shim.sh`，安裝在 `~/.local/go/bin/go`）對 `build`／`vet`／`test` 先試本機沙箱（同目錄的 `go-shim-local.sh`），沒空位就送遠端；遠端連不上時改等本機名額，最多 15 分鐘（`AGM_GO_LOCAL_WAIT` 秒）。`go build` 不再限額（本機與 3060 都不限，使用者 2026-12-13 裁示），`vet` 維持下表 4／2；負載、可用 RAM 與磁碟檢查照常，不足時仍送 3060。兩支腳本不進 git，改完要 `install -m 755` 到兩處。

| 類別 | 週末、假日、19:00–08:00（+8） | 平日白天 | 記憶體上限 |
|---|---|---|---|
| 整套測試（`./...` 或 40 個以上套件） | 3 | 1 | 10 GB |
| 其他測試 | 6 | 3 | 5 GB |
| build | 不限 | 不限 | 5 GB |
| vet | 4 | 2 | 5 GB |

- 可用 RAM 低於 16 GB、磁碟低於 40 GB、一分鐘負載到 14（白天 10）時不在本機開新的。整套 `-race` 預設送遠端。
- 沙箱是 bwrap＋systemd scope：獨立的 PID 與網路、空的家目錄與 `/run`、原始碼唯讀、CPU 權重 20。所以碰不到正式 daemon、herdr 與憑證，也不能連外。要寫回原始碼（更新 golden 檔、`go generate`）時不適用。
- 快取是 `~/.cache/agents-manager/go-local/gocache`，各工作樹共用同一個沙箱路徑；每小時最多一次清掉一天沒用到的檔。
- 只想用遠端：`AGM_GO_WHERE=remote go test …`。`go build -o <檔>` 與 profile 類旗標不進沙箱，維持直接在本機執行。
- 實測（16 核、62 GB）：一份整套測試 358 秒、2.0 GB；三份同時 385 秒、各約 2.0 GB。

### Go 檢查走遠端建置機（#2507）

本機負載高時 `go test -race ./...` 會拖到逾時，`scripts/check.sh` 的 go 段可以改在遠端建置機跑。設定放 repo 外，不進 git：環境變數 `AGM_GO_REMOTE`（`user@host`）與 `AGM_GO_REMOTE_SSH_OPTS`（額外 ssh 參數，例如 ControlPath），或寫成 `~/.config/agents-manager/go-remote.env`（shell 語法，`scripts/go-remote.sh` 每次執行自動 source；路徑可用 `AGM_GO_REMOTE_ENV` 改，不存在就當沒設定）。遠端要有同版 Go（`~/.local/go/bin`）與 gcc。

- `scripts/go-remote.sh <指令…>`：把目前工作樹（`git ls-files -co --exclude-standard`，含未提交與未追蹤未忽略的檔；`godaemon/` 以外的圖片、字型等媒體檔不送）打包送到遠端 `~/agm-ci/<AM_AGENT_NAME 或使用者>-<工作樹路徑雜湊>/`（每棵工作樹固定一個目錄，先清再解），在其中的 `godaemon/` 執行指令，stdout／stderr 與結束碼原樣帶回；順手清掉遠端超過 24 小時沒動的 `~/agm-ci/*`。`--probe` 只測連線、`--sync-only` 只送檔、`--no-sync` 沿用上次送的目錄。結束碼：3 未設定、75 連不上（ssh 一律 `BatchMode=yes`、`ConnectTimeout=10`）。
- `scripts/check.sh` 的 go 段：遠端可用時 gofmt 留在本機，其餘（vet、staticcheck、exhaustive、三平台 build／vet、`go test -race`）先送一次檔再逐步走遠端；遠端缺 staticcheck／exhaustive 或版本不同，就照本機那支的版本（本機沒有就用上面釘住的版本）在遠端 `go install`。受影響套件仍在本機用 `go list` 算。沒設定或連不上時印一行說明，退回本機原行為。走遠端時，`changed` 只有 go 部分（或明確跑 `check.sh go`）就不等 `CHECK_MAX_LOAD` 負載閘；還有其他部分時照常等。
- ops 測試由 `check.sh` 以 `AGM_GO_REMOTE_ENV=/dev/null AGM_GO_REMOTE=` 執行，測試裡的 check.sh 不會碰到真的遠端。

### 合併 Go 分支（`scripts/go-merge.sh`，#2564）

`scripts/go-merge.sh <分支>`（go-p3 階段內用這個）：分支先推到 origin；腳本把它併進最新的 `origin/go/stage1`（merge commit），遠端 `gofmt -l` 乾淨、`go build ./...` 編得過就推。不跑測試、`vet` 與 `ci-rules_test.sh`，也不查 `ci-rules.tsv` 重複樣式；撞到別人先推自動重併重編，最多 5 次。`--stage [基底] <分支>` 是同一個模式的別名，可另外指定基底（不可以是 `main`；只給一個名字時那是分支）。衝突處理、暫時 worktree、遠端目錄與結束碼同下。

**推 main 必須明確帶 `--main`**（階段結束才用）：`scripts/go-merge.sh --main [--checked] <分支>`。在暫時的 worktree 把 `origin/<分支>` rebase 到最新 `origin/main`，跑 `scripts/ci-rules_test.sh` 與遠端 Go 全套（`gofmt -l`、`go build`、`go vet`、`go test -race -count=1`，都是 `./...`），綠了直接推上 `origin/main`（不 force），印出 hash。主樹不動，可以多人同時跑。

- 衝突：列出檔案、還原、exit 3。只有 `docs/GO-DAEMON.md` 與 `scripts/ci-rules.tsv` 兩邊都留；但 `ci-rules.tsv` 合出同一樣式兩列不同內容時只有第一列會生效，一樣 exit 3。
- 改動屬於 Rust、web、ops 的檢查範圍（照 `scripts/ci-rules.tsv`；`ci-rules.tsv`、`ci-rules-golden.tsv`、`p3_pending*` 除外）就 exit 6：先在分支上跑 `scripts/check.sh changed`，綠了再加 `--checked`。`--checked` 只放行這一關，Go 全套照跑。
- 別人先推了主幹：重接、只重跑受影響的套件（`scripts/check-go-affected.sh`，與上一輪驗過的內容比），最多 3 次，再撞就 exit 5。推送被拒但主幹沒變也是 exit 5，不重試。
- 遠端設定同上；沒設定 exit 2，連不上或中途斷線 exit 75，**不退回本機**。每次用新的 `~/agm-merge/run.*`，跑完就刪；`~/agm-merge/w/<k>.d` 是固定名額路徑（8 個），讓 Go 編譯快取不隨目錄失效。不碰 `go-remote.sh` 的 `~/agm-ci`。
- 檢查失敗 exit 4。staticcheck、exhaustive 與三平台 build 不在這裡跑，分支自己的 `scripts/check.sh changed` 才有。

### schema 守門（Go 版）

`godaemon/internal/schemaguard` 移植 Rust `schema_guard` 的正規化、約束子句、`dump`、FNV-1a 指紋與漂移核對。釘住的版本與指紋不手抄：`cd godaemon/internal/schemaguard && go generate` 從 `schemaguard.History()`（凍結的 Rust 124 版加上 `Migrations`）的最後一版產生 `pinned_gen.go`；`TestPinnedMatchesHistory` 會核對，過期就重跑 generate。`TestBaseMatchesFrozenDbRs` 確認起點仍等於 `crates/am-base/src/db.rs` 的最後一行。

標準答案是 `internal/schemaguard/fresh.sql`，即全新 DB 的 `sqlite_master`（依 `sqlite3 -readonly <db> "SELECT sql || ';' FROM sqlite_master WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite_%' ORDER BY CASE type WHEN 'table' THEN 0 WHEN 'index' THEN 1 ELSE 2 END, name;"` 匯出）。`TestFreshDBFingerprintMatchesPinned` 要求它的指紋等於釘住的值；schema 升版時必須重新匯出，否則測試會紅。

`schemaguard.Check(ctx, db)`：`PRAGMA user_version` 不等於釘住版本就拒絕啟動（Go 版不跑 migrate）；與標準答案有漂移就拒絕並印出差異。SQLite 驅動暫用 `modernc.org/sqlite`（純 Go）；W2 結論若採 mattn，只換 blank import。
