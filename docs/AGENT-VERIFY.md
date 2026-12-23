# agents-manager 驗證規則

這是 `AGENTS.md` 的驗證細則；開始驗證前依任務讀取。與收尾入口共用同一套政策，不另設 CI 判斷。

## 建置引擎

正式版是 Go；收尾入口 `scripts/check.sh` 與 Ubuntu CI 只驗 web／ops／ob／go。Rust 原始碼已自 main 刪除（#2644），舊版只剩 `rust-legacy` 分支；先前的 Blaze 開發加速、`fmt`／`clippy`、`macos-local`、`windows-gnu` 等 Rust 驗證模式都已隨之移除。安裝與背景 worker 不會由驗證入口自動啟動。

## 驗證（收尾前必跑）
- **不建置、不測試 Rust**（使用者 2026-12-12）：`scripts/check.sh changed` 只跑 web／ops／ob／go，結束碼只反映這些部分。路徑沒有命中規則時照舊走 FULL（全部跑，仍不含 Rust）。不要自己補跑 `cargo check`／`test`／`clippy`。
- **隔離 daemon 測 agy 的收尾順序**：清 data dir 之前，必須先還原 agy 全域設定，即移除 `~/.gemini/config/hooks.json` 裡該隔離 daemon 加的 hook 區塊，並把 `~/.gemini/antigravity-cli/settings.json` 的 `statusLine` 改回正式 daemon 的 `agy-hook.sh state` dispatcher；否則 agy 所有工具呼叫都會因指向已刪除腳本的 hook 而 exit 127（2026-12-03 事故）。
- **瀏覽器簡稱（使用者 2026-10-14）**：對話與派工中的 `ab` 一律指 `agent-browser`；實際 CLI 指令仍用 `agent-browser`，沿用自己的 `--session <agent 名>`，做完 `close`。
- Claude 端另有 project skill `verify`（`.claude/skills/verify/`，issue #747）在 commit 前叫起同一個 `scripts/check.sh changed`；它只是這條規則的入口，不另有判斷，Ubuntu Full CI 仍非同步。
- 收尾跑 `scripts/check.sh changed`（issue #716）：只跑改到的部分（跟 `origin/main` 比）。跨模組的連帶影響抓不到，交給 ubuntu-ci。改動範圍大、或改到共用基礎時，在回報註明需要整樹驗證，由 lead 安排 `scripts/check.sh`。
- **主機負載高時等它降下來，用共用的閘，不要自己手寫迴圈**（issue #813）：`CHECK_MAX_LOAD=16 scripts/check.sh changed`，或在本機跑重工作前接 `scripts/wait-load.sh --max 16 && …`。逾時（`CHECK_LOAD_TIMEOUT`／`--timeout`，預設 1800 秒）一律回非 0、後面的指令不跑——手寫迴圈逾時回成功、在 load≈152 照跑的事故就是這樣來的（#789）。記憶體一樣有閘（issue #1783）：`scripts/wait-load.sh --min-free-mem <百分比>` 等可用記憶體夠（macOS 另要壓力不是 critical；warn 在 mac_builder 是常態，放行）才放行。
- **正式版建置優先**（使用者 2026-12-17）：`daemon-update-kick.sh` 建置期間寫 `~/.cache/agents-manager/deploy-building`，`scripts/wait-load.sh`（含 `CHECK_MAX_LOAD` 負載閘）與 PATH 上 `go` 包裝的 test／vet 名額都會等它消失才開新的（超過 30 分鐘的標記視為殘留）；已在跑的測試 CPU 權重 20，讓給建置。負載閘門檻用 16，不用 40。
- **Go 段走本機沙箱**：`scripts/check.sh` 的 go 段與單獨跑的 Go 指令都經 PATH 上的 `go` 包裝在本機 bwrap 沙箱跑，包括整套 `-race`（見 BUILD-CACHE「本機名額」；只有 go 部分的 `changed` 仍照常等 `CHECK_MAX_LOAD` 負載閘）。`check.sh` 的 race 步把最大套件 `cmd/agents-managerd-go` 按 `scripts/race-weights.tsv` 的秒數分 5 片跑（與其餘套件並行、每片與每套件 `-timeout 20m`，輸出整段依序印；清單為空或任一片紅就失敗）—單套件整跑在 `-race` 下超過 Go 預設 10m 上限，與 CI 的 `daemon_main` 分片同一規則。
- **Go 變異測試**（#2550）：守門類改動送審前跑 `scripts/go-mutation.sh`（預設只變異相對 origin/main 改到的 godaemon 非測試 .go 檔的改到的行；也可給 `A..B` 或檔案清單，給檔案就整檔）。它把「條件反轉、邊界、比較運算子、拿掉 return 前的 if 守門、布林／字串常數、整數 ±1」逐一套上，跑該套件的 `go test`；印出 `SURVIVED 檔:行: 變異` 與存活率，結束碼 0＝沒有存活、1＝有存活。存活的守門要補測試（拿掉它測試要紅）。在本機跑、整台同時一個變異工作、nice 19、整個工作只占一個 heavy 名額；每個變異逾時 60 秒、總時間 20 分（`--timeout`、`--budget` 調整，超時會輸出已跑的部分並回 4），預設不開 `-race`、跳過 SQL 字串（`--sql` 打開）。`--list` 只列出變異不跑。
- daemon 個別指令：Go 在 `godaemon/` 直接用 `go build`／`go vet`／`go test`（PATH 上的 `go` 包裝在本機沙箱跑，見 [BUILD-CACHE.md](BUILD-CACHE.md)「本機名額」）；正式版建置用 `scripts/ops/go-daemon-build.sh --build-web`。
- `changed` 的 ops 分支會依 `scripts/ci-rules.tsv` 跑對應的測試與共用守門測試。共用未知輸入、或測試檔不存在時維持完整檢查。
- ops 段（`scripts/*_test.sh`、`scripts/ops/*_test.sh`、`scripts/agm_test.py`）由 `check.sh` 以 `min(8, 核心數 − 一分鐘負載)` 個 worker 同時跑，`slowest` 清單裡的（量過最慢的）先開始，至少保留核心數的四分之一（最多 4 個、最少 1 個：這些測試多半在等，一次只跑 1 個會從 2 分鐘拖到 12 分鐘）；同機已有編譯工作時自動降低並行度（2026-10-23：68 支序列 565 秒 → 約 110 秒，瓶頸是最慢的單支，所以換版測試拆成 `daemon-swap{,-probe,-roster}_test.sh`、磁碟清理拆成 `disk-gc{,-worktree}_test.sh`，共用函式在 `*-testlib.sh`）。每支輸出各自收齊後照清單順序印。懷疑跨測試互相干擾時 `CHECK_OPS_JOBS=1 scripts/check.sh ops` 序列對照。
- 會 source `scripts/ops/ops-test-guard.sh` 的 ops 測試（換版、engine、啟動、安裝類）由 `check.sh` 包進 `scripts/ops/ops-sandbox.sh`：bwrap 獨立的網路／PID／IPC namespace、`/run`、`/tmp` 與真家目錄換成空的 tmpfs、`HOME` 改成沙箱裡的暫存目錄（只帶 PATH 上的工具與 `.gitconfig`，`~/.config`、`~/.cache`、`~/.claude`、`~/.ssh` 一律看不到）、工作樹唯讀。所以在正式機上也碰不到 7788、systemd user 與 `~/.config/agents-manager`，guard 照自己的條件放行。bwrap 不能用的環境（GitHub runner、Mac）照舊直接跑，由 guard 判斷要不要拒絕。
- web 的 `bun test` 由 `scripts/web-test-shards.sh` 切成 min(8, 核心數) 個 shard 平行跑（472 檔序列 190 秒 → 約 40 秒）；跨檔順序相依的紅（`window is not defined`、`Unhandled error between tests`）用 `CHECK_WEB_SHARDS=1` 退回單程序對照，或 `bun test --shard=<i>/8` 重跑那一組。測試檔不要在模組載入時碰 `window`／`document`（前一檔 teardownDom 之後沒有 DOM），要放進 `before(setupDom)` 之後或 `setupDom()` 後動態 import。
- 平行跑時紅、單獨重跑才綠的 shard 仍算綠，但每條失敗的測試名會記進 `~/.cache/agents-manager/web-flakes.tsv`（`WEB_FLAKE_LOG` 可改；欄位：epoch、UTC 時間、shard、測試名；只留最近約 1000–2000 行），stderr 會印「近 7 天第 N 次」（`WEB_FLAKE_WINDOW_DAYS`）。同一條測試在視窗內第 `WEB_FLAKE_FAIL_AFTER` 次 flake（預設 3）就轉紅並點名；設 0 關掉。
- web 個別指令：`cd web && bun run typecheck && bunx oxlint src && bun run build`（既有 warning 不算，新增的要清）。
- shell 腳本裡變數後面接全形標點一律寫 `${VAR}`：macOS 的 bash 3.2 會把標點併進變數名，`set -u` 下直接 unbound variable 而中止。`scripts/ops/lint-shell-vars.sh`（`scripts/check.sh ops` 與 CI 的 ops job 都會跑）會擋住。
- 改動 shell／行程／signal 或 BSD 與 GNU 工具差異時，仍要在 Mac 本機原生驗證對應的測試（標「Mac 未驗證」由 lead 安排；`macos-local` 模式已隨 Rust daemon 驗證移除）；不要為了驗證去等或觸發 GitHub Actions（使用者 2026-09-28：CI 一律在 agm-host 或 Mac 本機跑）。
- 工作樹裡別人的 WIP 讓編譯掛掉時，對**你 staged 的內容**驗：`git archive` 出來或用 `git stash --keep-index` 以外的方式，總之不能碰別人的檔。
- UI 改動要看真畫面：**一律用 agent-browser**（CLI，使用者 2026-10-13 裁示；`agent-browser --session <你的 agent 名> open <網址>`、`screenshot`、`snapshot`，用法看 `agent-browser skills get core`；用完 `close`）。禁止用 ego lite、禁止自己另起 Chrome／其他 headless（AG Man 硬規則）。repo 裡要量座標、拖曳或逐步截圖的腳本（`scripts/pinned-drag-shots.mjs`、`rewind-shots.mjs`、`auth-login-shots.mjs`、`verify-blocked-mobile.mjs`）透過 `scripts/ab-cdp.mjs` 接上自己的 agent-browser session（`AGENT_BROWSER_SESSION`，沒設就用 `AM_AGENT_NAME`）的 CDP，不另起瀏覽器，跑完會關掉那個 session；新腳本照這個寫法；截圖放 `docs/screenshots/<feature>/`。主機沒裝 agent-browser 就只做 DOM／純函式測試，回報時講清楚沒看過真畫面。
- daemon 的 loopback 位址只適用於 **daemon 所在主機**。本機 Bot 用注入的 `AM_PORT`；遠端 Bot 沒有 `AM_PORT` 是設計，依共用啟動指引的部署入口連線，不猜遠端 localhost、不另開 daemon。Bot 使用自己的 `X-AM-Bot-Id`／`X-AM-Bot-Token`，不讀共用 ui-token。模型查詢另帶實際執行 child 的 `host`／`identity`，詳見 [API §12.1](API.md#121-get-apimodelskindclaudecodexgrokagyhostnameidentitynamerefresh1)。
- **完整 CI 在 ubuntu 背景跑，不要等**（issue #716，使用者 2026-09-28）：agm-host 上的 `scripts/ops/ubuntu-ci.sh` 每分鐘撿最新的 main HEAD，依各段成功祖先到 HEAD 的累積差異挑受影響部分，預設每 24 小時補整樹 `scripts/check.sh`（同時只跑一輪、中間的 sha 不補跑；基準失效或未知路徑仍全跑），結果寫成 commit status `ubuntu-ci`。推完就去做下一件事；之後用 `gh api repos/Eden-Sun/agents-manager/commits/<sha>/status -q '.statuses[]|select(.context=="ubuntu-ci")'` 看結果。GitHub Actions 只剩 PR 與每日排程，**任何收尾、驗收、restart 判斷都不等它**（使用者 2026-09-28）。
