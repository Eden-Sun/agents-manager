# agents-manager 驗證規則

這是 `AGENTS.md` 的驗證細則；開始驗證前依任務讀取。與收尾入口共用同一套政策，不另設 CI 判斷。

## 建置引擎

Linux／Mac 開發 `build/run` 預設以 `AGM_RUST_ENGINE=blaze` 透過受管 shim 或 `scripts/project-cargo.sh` 要求 Blaze（缺工具時失敗，切換 Cargo 須明確設定），詳見 [BUILD-CACHE.md](BUILD-CACHE.md)。收尾入口 `scripts/check.sh` 與 Ubuntu CI 強制 `AGM_RUST_ENGINE=cargo`，連其下的 Cargo shim／xtask 都維持原生 rustc；macOS 原生驗證、release／打包、check／Clippy／fmt 同樣使用原生 Cargo。`test` 一律保留原生 Cargo 與 r7 等設定的遠端分流。Blaze 開發建置不算最終驗證，仍須執行以下收尾檢查。安裝與背景 worker 不會由驗證入口自動啟動。

### Windows GNU 交叉檢查

在 Linux 裝好 `gcc-mingw-w64-x86-64`，並執行 `rustup target add x86_64-pc-windows-gnu`。用以下指令驗證。

```sh
CHECK_MAX_LOAD=40 scripts/check.sh windows-gnu
```

這一步會執行 `cargo check --locked --workspace --exclude agents-manager-desktop --target x86_64-pc-windows-gnu`，並編譯 `am-base` 的 `windows_platform` fixture。Desktop 需要先打包 `agents-managerd-x86_64-pc-windows-gnu.exe` sidecar。B0 用 GNU 驗編譯，MSVC 留待正式發行。Fixture 的執行需要 Windows 真機。

Linux 的 `CHECK_RUST=1 scripts/check.sh changed` 在 Rust 原始碼或建置輸入有改動時執行此步（沒設 `CHECK_RUST=1` 就略過並印未驗證）。Ubuntu CI 以 daemon 段上次成功的 SHA 比較，沒有可用基準時先驗一次。使用 MinGW 的 Cargo 留在已配置工具鏈的 Linux 主機，避免派到缺少目標工具鏈的共用建置池。

## 驗證（收尾前必跑）
- **推送前不跑 Rust 建置**（使用者 2026-12-12：太慢太吃資源）：`scripts/check.sh changed` 改到 Rust 時預設不跑任何會編譯的步驟（`cargo check`／`test`、crate 測試、windows-gnu；Rust 測試掛載檢查只用 git 與 grep，照跑），當下與結尾各印一次「Rust 建置已略過，未驗證；要跑設 CHECK_RUST=1」，結束碼只反映 web／ops／ob／go 與掛載檢查。Rust 改動推自己的分支並在 commit 與回報標「Rust 未驗證」，由 lead 安排統一驗。`CHECK_RUST=1 scripts/check.sh changed` 才跑下面寫的 daemon／crate 檢查，由 lead 指派時使用。明確指定的 `check.sh daemon`／`windows-gnu`／`macos-local`／`clippy`／`all`、無參數的整樹檢查與 ubuntu-ci 不受影響，但同樣會編 Rust，推送前不要自己跑。
- **隔離 daemon 測 agy 的收尾順序**：清 data dir 之前，必須先還原 agy 全域設定，即移除 `~/.gemini/config/hooks.json` 裡該隔離 daemon 加的 hook 區塊，並把 `~/.gemini/antigravity-cli/settings.json` 的 `statusLine` 改回正式 daemon 的 `agy-hook.sh state` dispatcher；否則 agy 所有工具呼叫都會因指向已刪除腳本的 hook 而 exit 127（2026-12-03 事故）。
- **瀏覽器簡稱（使用者 2026-10-14）**：對話與派工中的 `ab` 一律指 `agent-browser`；實際 CLI 指令仍用 `agent-browser`，沿用自己的 `--session <agent 名>`，做完 `close`。
- Claude 端另有 project skill `verify`（`.claude/skills/verify/`，issue #747）在 commit 前叫起同一個 `scripts/check.sh changed`；它只是這條規則的入口，不另有判斷，Ubuntu Full CI 仍非同步。
- 收尾跑 `scripts/check.sh changed`（issue #716）：只跑改到的部分（跟 `origin/main` 比）；daemon 部分要 `CHECK_RUST=1` 才跑，以下照此前提。daemon 若會跑改到模組的測試（`scripts/ci-daemon-filters.sh` 由路徑挑），由 `cargo test` 編譯 targets，不另跑重複的 `cargo check --all-targets`；`CHECK_TESTS=none` 或自動挑不到 daemon 測試時仍跑 check。跨模組的連帶影響抓不到，交給 ubuntu-ci。要明講跑哪些加 `CHECK_TESTS=<過濾字串>`（只收一個過濾字串），不跑測試用 `CHECK_TESTS=none`。改動範圍大、或改到共用基礎時，在回報註明需要整樹驗證，由 lead 安排 `scripts/check.sh`。
- **主機負載高時等它降下來，用共用的閘，不要自己手寫迴圈**（issue #813）：`CHECK_MAX_LOAD=40 scripts/check.sh changed`，或在任何 cargo 前面接 `scripts/wait-load.sh --max 40 && …`。逾時（`CHECK_LOAD_TIMEOUT`／`--timeout`，預設 1800 秒）一律回非 0、後面的指令不跑——手寫迴圈逾時回成功、在 load≈152 照跑的事故就是這樣來的（#789）。也不要為了快把 `~/.cargo/bin` 擺到 PATH 前面或設 `AM_REAL_CARGO` 繞過 cargo shim：那樣不佔名額，整樹 `cargo test` 直接疊在別人的名額上。記憶體一樣有閘（issue #1783）：`scripts/wait-load.sh --min-free-mem <百分比>` 等可用記憶體夠（macOS 另要壓力不是 critical；warn 在 mac_builder 是常態，放行）才放行；`scripts/check.sh macos-local` 開編前一律等可用記憶體 ≥ `CHECK_MIN_FREE_MEM`%（預設 30），編譯中壓力到 critical 就砍掉整個 cargo 行程群組、整輪失敗——mac_builder 編到記憶體耗盡曾整台卡死到 kernel panic。
- `check`／`test`／`clippy` 經 shim 轉到外部編譯主機（`[build.remote]`）時，同一個 repo 的呼叫各拿共用 target 池的一份（`shared`、`shared-<N>`，份數＝那台的名額數，#1956），可以平行增量；stderr 出現「第一次用 shared-N：從 shared 複製共用 target」是那一份第一次播種（拷一份 target，約十幾 GB），之後就是熱的。「等任何一份空出來」＝整池都在用，照等就好，不要繞過 shim 改在本機冷編。設了多台（`[[build.remote.hosts]]`，#1956）時 stderr 會講這次挑了哪台（「有空槽，這次在那裡編」／「都滿了，排 X」）；`host = "local"` 是本機執行器，一樣是共用 target、一樣有名額，不是繞過 shim。
- **Go 段走遠端建置機**（#2507）：設了 `AGM_GO_REMOTE`（或 repo 外的 `~/.config/agents-manager/go-remote.env`）且連得上時，`scripts/check.sh` 的 go 段除 gofmt 外都經 `scripts/go-remote.sh` 在遠端跑，只有 go 部分時不等本機負載閘；沒設定或連不上就印一行說明並退回本機。單獨跑 Go 指令直接用 `go`，會自動挑本機沙箱或遠端（見 BUILD-CACHE「本機名額」）；指定遠端：`scripts/go-remote.sh go test -race ./internal/xxx/...`（送的是目前工作樹，含未提交改動）。主機位址與 ssh 參數不得寫進 repo、commit 或 issue。設定方式見 [BUILD-CACHE.md](BUILD-CACHE.md)「Go 檢查走遠端建置機」。`check.sh` 的 race 步把最大套件 `cmd/agents-managerd-go` 按排序後測試名 modulo 4 分 4 片跑（與其餘套件並行、每片與每套件 `-timeout 20m`，輸出整段依序印；清單為空或任一片紅就失敗）—單套件整跑在 `-race` 下超過 Go 預設 10m 上限，與 CI 的 `daemon_main` 分片同一規則。
- **Go 變異測試**（#2550）：守門類改動送審前跑 `scripts/go-mutation.sh`（預設只變異相對 origin/main 改到的 godaemon 非測試 .go 檔的改到的行；也可給 `A..B` 或檔案清單，給檔案就整檔）。它把「條件反轉、邊界、比較運算子、拿掉 return 前的 if 守門、布林／字串常數、整數 ±1」逐一套上，跑該套件的 `go test`；印出 `SURVIVED 檔:行: 變異` 與存活率，結束碼 0＝沒有存活、1＝有存活。存活的守門要補測試（拿掉它測試要紅）。一律走遠端建置機、整台同時一個變異工作、nice 19、整個工作只占一個 heavy 名額；每個變異逾時 60 秒、總時間 20 分（`--timeout`、`--budget` 調整，超時會輸出已跑的部分並回 4），預設不開 `-race`、跳過 SQL 字串（`--sql` 打開）。`--list` 只列出變異不跑。
- 整樹測試「單跑都綠、整樹偶發紅」：`scripts/flaky-sweep.sh -n 5 -c 2`（高並行連跑 N 輪、可同時開多份製造負載，列出紅過的測試與次數、有紅 exit 1、一輪都沒跑到或少跑 exit 2）；修完要用它連跑證明不再紅。**本機預設禁跑**（協調者 2026-09-24 裁示）：它繞過 cargo shim、開高 `--test-threads` 又同時開好幾份，要驗 flaky 走遠端編譯主機或 CI；真的要在本機跑得在命令列加 `--i-know`（唯一的同意方式，沒有環境變數繞法）並先跟協調者講一聲。
- daemon 個別指令：`cargo build --release -p agents-managerd`、`cargo test -p agents-managerd`、`cargo clippy --workspace --exclude agents-manager-desktop --exclude agents-managerd --lib --bins` 加 `cargo clippy -p agents-managerd --all-targets`（既有 warning 很多，數字看 CI lint job 的 summary，暫不加 `-D warnings`；`scripts/check.sh clippy` 跑的就是這兩條）。
- `changed` 的 ops 分支會依 `scripts/ci-rules.tsv` 跑對應的測試與共用守門測試。無副檔名的 `project-transfer` 走自身測試；修改 `crates/am-base/src/db.rs` 仍跑 daemon 檢查，ops 保留實際讀 schema 的 `daemon-swap` 與 `project-transfer` 測試。閘門、共用未知輸入、或測試檔不存在時維持完整檢查。
- ops 段（`scripts/*_test.sh`、`scripts/ops/*_test.sh`、`scripts/agm_test.py`）由 `check.sh` 以 `min(8, 核心數 − 一分鐘負載)` 個 worker 同時跑，最慢的三支先開始，至少保留 1 個；同機已有編譯工作時自動降低並行度（2026-10-23：68 支序列 565 秒 → 約 110 秒，瓶頸是 `daemon-swap_test.sh` 單支 90 秒）。每支輸出各自收齊後照清單順序印。懷疑跨測試互相干擾時 `CHECK_OPS_JOBS=1 scripts/check.sh ops` 序列對照。
- web 的 `bun test` 由 `scripts/web-test-shards.sh` 切成 min(8, 核心數) 個 shard 平行跑（472 檔序列 190 秒 → 約 40 秒）；跨檔順序相依的紅（`window is not defined`、`Unhandled error between tests`）用 `CHECK_WEB_SHARDS=1` 退回單程序對照，或 `bun test --shard=<i>/8` 重跑那一組。測試檔不要在模組載入時碰 `window`／`document`（前一檔 teardownDom 之後沒有 DOM），要放進 `before(setupDom)` 之後或 `setupDom()` 後動態 import。
- web 個別指令：`cd web && bunx tsc -p tsconfig.app.json --noEmit && bunx oxlint src && bun run build`（既有 warning 不算，新增的要清）。
- shell 腳本裡變數後面接全形標點一律寫 `${VAR}`：macOS 的 bash 3.2 會把標點併進變數名，`set -u` 下直接 unbound variable 而中止。`scripts/ops/lint-shell-vars.sh`（`scripts/check.sh ops` 與 CI 的 ops job 都會跑）會擋住。
- 改動 shell／行程／signal 或 BSD 與 GNU 工具差異時，要在 Mac 本機跑 `scripts/check.sh macos-local`（會編 Rust，推送前先不跑，標「Mac 未驗證」由 lead 安排）；不要為了驗證去等或觸發 GitHub Actions（使用者 2026-09-28：CI 一律在 agm-host 或 Mac 本機跑）。新測試若散在其他模組，函式名加 `macos_local_` 前綴，讓入口自動納入。
- 工作樹裡別人的 WIP 讓編譯掛掉時，對**你 staged 的內容**驗：`git archive` 出來或用 `git stash --keep-index` 以外的方式，總之不能碰別人的檔。
- UI 改動要看真畫面：**一律用 agent-browser**（CLI，使用者 2026-10-13 裁示；`agent-browser --session <你的 agent 名> open <網址>`、`screenshot`、`snapshot`，用法看 `agent-browser skills get core`；用完 `close`）。禁止用 ego lite、禁止自己另起 Chrome／其他 headless（AG Man 硬規則；`scripts/ui-goal-shots.mjs` 會自己起 headless Chrome，不准用）；截圖放 `docs/screenshots/<feature>/`。主機沒裝 agent-browser 就只做 DOM／純函式測試，回報時講清楚沒看過真畫面。
- daemon 的 loopback 位址只適用於 **daemon 所在主機**。本機 Bot 用注入的 `AM_PORT`；遠端 Bot 沒有 `AM_PORT` 是設計，依共用啟動指引的部署入口連線，不猜遠端 localhost、不另開 daemon。Bot 使用自己的 `X-AM-Bot-Id`／`X-AM-Bot-Token`，不讀共用 ui-token。模型查詢另帶實際執行 child 的 `host`／`identity`，詳見 [API §12.1](API.md#121-get-apimodelskindclaudecodexgrokagyhostnameidentitynamerefresh1)。
- **完整 CI 在 ubuntu 背景跑，不要等**（issue #716，使用者 2026-09-28）：agm-host 上的 `scripts/ops/ubuntu-ci.sh` 每分鐘撿最新的 main HEAD，依各段成功祖先到 HEAD 的累積差異挑受影響部分，預設每 24 小時補整樹 `scripts/check.sh`（同時只跑一輪、中間的 sha 不補跑；基準失效或未知路徑仍全跑），結果寫成 commit status `ubuntu-ci`。推完就去做下一件事；之後用 `gh api repos/Eden-Sun/agents-manager/commits/<sha>/status -q '.statuses[]|select(.context=="ubuntu-ci")'` 看結果。GitHub Actions 只剩 PR 與每日排程，**任何收尾、驗收、restart 判斷都不等它**（使用者 2026-09-28）。
