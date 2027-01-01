# agents-manager 驗證規則

這是 `AGENTS.md` 的驗證細則；開始驗證前依任務讀取。與收尾入口共用同一套政策，不另設 CI 判斷。

## 建置引擎

正式版是 Go；收尾入口 `scripts/check.sh` 與 Ubuntu CI 只驗 web／ops／ob／go。main 沒有 Rust 原始碼，也沒有 Rust 驗證模式。安裝與背景 worker 不會由驗證入口自動啟動。

## 哪種改動跑什麼

不是每個改動都跑全部測試（使用者 2026-12-26）。這張表是唯一的規則，別處只指到這裡。

| 改動 | worker 推送前 | lead 合併時 | 背景 `ubuntu-ci` | 全部測試 |
|---|---|---|---|---|
| 文件（`docs/`、`reports/`、一般 `.md`） | `check.sh quick`（自己判斷不用跑） | 不跑 | 不跑 | 不跑 |
| web | `check.sh quick` 一次 | 不重跑 | 只有 web 段 | 安靜時 |
| ops 腳本 | `check.sh quick` 一次 | 不重跑 | 只有 ops 段 | 安靜時 |
| Go（含只改測試檔） | `check.sh quick` 一次 | 不重跑 | 只有 go 段：靜態檢查全樹；測試只跑改到的套件、直接 import 它們的、挑出的 `cmd` 測試，加固定守門套件 | 安靜時 |
| 核心路徑：`schemaguard`、`auth/policy`、`db`、`ports`、`go.mod`／`go.sum`、套件挑選對不到的檔案（見下「套件挑選」） | `check.sh quick`（自動退回 `changed`） | `check.sh changed` 一次 | go 段跑全部套件 | 當下的 go 段 |
| CI／檢查腳本：`check.sh`、`race-shards.sh`、`check-go-*.sh`、`ci-rules.tsv`、`ci-changed-parts.sh`、`ci-go-guards.txt`、`ubuntu-ci.sh`；沒有規則的路徑 | 同上 | `check.sh changed` 一次 | 命中的段（沒有規則的路徑四段都跑），go 段跑全部套件 | 當下的 go 段 |

- **lead 不重跑 worker 在同一個 commit 跑過的檢查**。只有三種情況跑一次 `check.sh changed`：合併帶進別人對同一批套件的改動、合併有衝突、改到上表最後兩列。
- **全部測試只在三種時候跑**：上表最後兩列、main 安靜 20 分鐘後的背景補跑、最遲每 24 小時一次。背景補跑不擋部署；補跑中有新的 push 就停下先驗新的（24 小時那次不停）。補跑紅了 main 就是紅的，訊息點名測試與「上次全部綠..HEAD」的範圍；之後的 push 會跑全部 Go 套件，直到修好。
- 固定守門套件（讀別的套件原始碼，從 import 看不出來）列在 `scripts/ci-go-guards.txt`，CI、`quick`、`changed` 只要有 go 段就都跑（清單只由 `scripts/check-go-ci-plan.sh` 讀；清單空、不存在或列了不存在的項目就紅）。實測改 `internal/voicecall` 一行：`quick` 多約 20 秒（193→213 秒），`changed` 量不出差異（275／287→244／248 秒，`cmd` 本來就全跑）。漏列時 `internal/repoguard` 的測試會紅並說要加哪個。

## 驗證（收尾前必跑）
- **不建置、不測試 Rust**（使用者 2026-12-12）：`scripts/check.sh changed` 只跑 web／ops／ob／go，結束碼只反映這些部分。路徑沒有命中規則時照舊走 FULL（全部跑，仍不含 Rust）。不要自己補跑 `cargo check`／`test`／`clippy`。
- **隔離 daemon 測 agy 的收尾順序**：清 data dir 之前，必須先還原 agy 全域設定，即移除 `~/.gemini/config/hooks.json` 裡該隔離 daemon 加的 hook 區塊，並把 `~/.gemini/antigravity-cli/settings.json` 的 `statusLine` 改回正式 daemon 的 `agy-hook.sh state` dispatcher；否則 agy 所有工具呼叫都會因指向已刪除腳本的 hook 而 exit 127（2026-12-03 事故）。
- **瀏覽器簡稱（使用者 2026-10-14）**：對話與派工中的 `ab` 一律指 `agent-browser`；實際 CLI 指令仍用 `agent-browser`，沿用自己的 `--session <agent 名>`，做完 `close`。
- Claude 端另有 project skill `verify`（`.claude/skills/verify/`，issue #747）在 commit 前叫起同一個 `scripts/check.sh`（worker 用 `quick`，lead 照上表才用 `changed`）；它只是這條規則的入口，不另有判斷，Ubuntu Full CI 仍非同步。
- **`quick` 與 `changed` 各跑什麼**（`scripts/check.sh quick`／`scripts/check.sh changed`）：
  - `scripts/check.sh quick`：偵測改動範圍與靜態檢查（`gofmt`、`go vet`、`staticcheck`、`exhaustive`、三平台 build、web typecheck／lint／test／build）與 `changed` 相同；Go 測試只對**改動的套件與直接 import 它們的套件**跑 `-race`（`GOMAXPROCS=4 -p=4 -parallel=8`），`cmd/agents-managerd-go` 只跑相關測試且不開 `-race`（改到 `cmd` 核心檔時不開 `-race` 跑整個 `cmd`）。改到 `schemaguard`、`auth/policy`、`db`、`ports`、`go.mod`／`go.sum` 或 `full` 時自動退回 `changed`。最多 3 份同時跑，不進重型排隊。
  - `scripts/check.sh changed`（issue #716）：維持既有完整受影響測試（含遞移相依與 `cmd/agents-managerd-go` 5 片 `-race`），什麼時候由 lead 跑見上表。隔了一層以上的跨模組影響由 `ubuntu-ci` 的全部測試補齊。
- **套件挑選**（`scripts/check-go-affected.sh`，`quick` 與 `changed` 共用同一份 import 圖）：圖是 linux、linux＋`race`、darwin、windows 四次 `go list` 的聯集。
  - 非測試的 `.go` 或 `//go:embed` 檔改到套件 P：`changed` 跑「沿非測試 import 往上的全部套件」，再加上測試 import 到這些套件的套件（後者不再往上擴）。`quick` 只取 P 與直接 import（含測試 import）P 的套件。
  - 只改 `_test.go`、`testdata/` 或測試才 embed 的檔：只跑 P 自己。
  - 別的套件用路徑讀的檔案列在 `scripts/go-cross-reads.tsv`（`<路徑>|<讀它的套件>|code 或 test`），改到就一起選。漏列時 `internal/repoguard` 會紅並印出要加的列。掃描只看得到字面路徑；用 `runtime.Caller` 的套件要另外列在 `crossreads_test.go`。
  - 改到 `cmd` 的 `testdata`、embed 檔或它讀的別人檔案時，`quick` 跑整個 `cmd`。
  - `quick` 改到 `cmd` 的 `_test.go` 時，檔案刪了、或它宣告的非 `Test`／`Fuzz`／`Example` 名稱被別的 `cmd` 測試檔用到（含 `init`、`TestMain`、`_`、別檔型別的方法），跑整個 `cmd`。
  - `godaemon/` 下任何檔案（含 `.md`）都觸發 go 段（`ci-rules.tsv` 裡 godaemon 的列排在 `*.md` 之前）。
  - 任何一項不能確定就跑全部套件：import 圖不完整（`godaemon/` 下有 `.go` 的目錄不在圖裡，或某次 `go list` 沒有輸出）、其他非 `.go` 檔、整個套件目錄不見、`testdata` 沒有所屬套件、樹裡有 `//go:linkname`、`go list` 失敗、清單檔不存在。
- **公平排隊與負載閘**（`scripts/check-queue.sh`＋`scripts/wait-load.sh`，issue #813）：`changed` 在負載閘前先進入 `~/.cache/agents-manager/check-queue` 的先來後到（FIFO）排隊，一次只放行一份重型檢查，依票號順序印出排隊名次與目前執行者；持有者或排隊者異常終止（含 `kill -9`）時由核心自動釋放 `flock`（macOS 沒有 `flock` 指令時退回 `python3 fcntl.flock`），逾時（預設 1800 秒，可用 `CHECK_QUEUE_TIMEOUT` 調）印明原因並回 124。`quick` 不進重型排隊，改用獨立的 3 個名額（`CHECK_QUICK_SLOTS=3`）。排到之後再過 `CHECK_MAX_LOAD=16` 負載閘（不調高負載門檻），本機跑重工作前也可接 `scripts/wait-load.sh --max 16 && …`。逾時（`CHECK_LOAD_TIMEOUT`／`--timeout`，預設 1800 秒）一律回非 0、後面的指令不跑——手寫迴圈逾時回成功、在 load≈152 照跑的事故就是這樣來的（#789）。記憶體一樣有閘（issue #1783）：`scripts/wait-load.sh --min-free-mem <百分比>` 等可用記憶體夠（macOS 另要壓力不是 critical；warn 在 mac_builder 是常態，放行）才放行。
- **正式版建置優先**（使用者 2026-12-17）：`daemon-update-kick.sh` 建置期間寫 `~/.cache/agents-manager/deploy-building`，`scripts/wait-load.sh`（含 `CHECK_MAX_LOAD` 負載閘）與 PATH 上 `go` 包裝的 test／vet 名額都會等它消失才開新的（超過 30 分鐘的標記視為殘留）；已在跑的測試 CPU 權重 20，讓給建置。負載閘門檻用 16，不用 40。
- **Go 段走本機沙箱**：`scripts/check.sh` 的 go 段與單獨跑的 Go 指令都經 PATH 上的 `go` 包裝在本機 bwrap 沙箱跑，包括整套 `-race`（見 BUILD-CACHE「本機名額」；只有 go 部分的 `changed` 仍照常等 `CHECK_MAX_LOAD` 負載閘）。`check.sh` 的 race 步把最大套件 `cmd/agents-managerd-go` 按 `scripts/race-weights.tsv` 的秒數分 5 片跑（與其餘套件並行、每片與每套件 `-timeout 20m`，輸出整段依序印；清單為空或任一片紅就失敗）—單套件整跑在 `-race` 下超過 Go 預設 10m 上限，與 CI 的 `daemon_main` 分片同一規則。
- **Go 變異測試**（#2550）：守門類改動送審前跑 `scripts/go-mutation.sh`（預設只變異相對 origin/main 改到的 godaemon 非測試 .go 檔的改到的行；也可給 `A..B` 或檔案清單，給檔案就整檔）。它把「條件反轉、邊界、比較運算子、拿掉 return 前的 if 守門、布林／字串常數、整數 ±1」逐一套上，跑該套件的 `go test`；印出 `SURVIVED 檔:行: 變異` 與存活率，結束碼 0＝沒有存活、1＝有存活。存活的守門要補測試（拿掉它測試要紅）。在本機跑、整台同時一個變異工作、nice 19、整個工作只占一個 heavy 名額；每個變異逾時 60 秒、總時間 20 分（`--timeout`、`--budget` 調整，超時會輸出已跑的部分並回 4），預設不開 `-race`、跳過 SQL 字串（`--sql` 打開）。`--list` 只列出變異不跑。
- daemon 個別指令：Go 在 `godaemon/` 直接用 `go build`／`go vet`／`go test`（PATH 上的 `go` 包裝在本機沙箱跑，見 [BUILD-CACHE.md](BUILD-CACHE.md)「本機名額」）；正式版建置用 `scripts/ops/go-daemon-build.sh --build-web`。
- `changed` 的 ops 分支會依 `scripts/ci-rules.tsv` 跑對應的測試與共用守門測試。共用未知輸入、或測試檔不存在時維持完整檢查。
- ops 段（`scripts/*_test.sh`、`scripts/ops/*_test.sh`、`scripts/agm_test.py`）由 `check.sh` 以 `min(8, 核心數 − 一分鐘負載)` 個 worker 同時跑，`slowest` 清單裡的（量過最慢的）先開始，至少保留核心數的四分之一（最多 4 個、最少 1 個：這些測試多半在等，一次只跑 1 個會從 2 分鐘拖到 12 分鐘）；同機已有編譯工作時自動降低並行度（2026-10-23：68 支序列 565 秒 → 約 110 秒，瓶頸是最慢的單支，所以換版測試拆成 `daemon-swap{,-probe,-roster}_test.sh`、磁碟清理拆成 `disk-gc{,-worktree}_test.sh`，共用函式在 `*-testlib.sh`）。每支輸出各自收齊後照清單順序印。懷疑跨測試互相干擾時 `CHECK_OPS_JOBS=1 scripts/check.sh ops` 序列對照。
- 會 source `scripts/ops/ops-test-guard.sh` 的 ops 測試（換版、engine、啟動、安裝類）由 `check.sh` 包進 `scripts/ops/ops-sandbox.sh`：bwrap 獨立的網路／PID／IPC namespace、`/run`、`/tmp` 與真家目錄換成空的 tmpfs、`HOME` 改成沙箱裡的暫存目錄（只帶 PATH 上的工具與 `.gitconfig`，`~/.config`、`~/.cache`、`~/.claude`、`~/.ssh` 一律看不到）、工作樹唯讀。所以在正式機上也碰不到 7788、systemd user 與 `~/.config/agents-manager`，guard 照自己的條件放行。bwrap 不能用的環境（GitHub runner、Mac）照舊直接跑，由 guard 判斷要不要拒絕。
- web 的 `bun test` 由 `scripts/web-test-shards.sh` 切成 min(8, 核心數) 個 shard 平行跑（`quick` 預設 4 個；`CHECK_WEB_SHARDS` 可改）；跨檔順序相依的紅（`window is not defined`、`Unhandled error between tests`）用 `CHECK_WEB_SHARDS=1` 退回單程序對照，或 `bun test --shard=<i>/8` 重跑那一組。測試檔不要在模組載入時碰 `window`／`document`（前一檔 teardownDom 之後沒有 DOM），要放進 `before(setupDom)` 之後或 `setupDom()` 後動態 import。
- 平行跑時紅、單獨重跑才綠的 shard 仍算綠，但每條失敗的測試名會記進 `~/.cache/agents-manager/web-flakes.tsv`（`WEB_FLAKE_LOG` 可改；欄位：epoch、UTC 時間、shard、測試名；只留最近約 1000–2000 行），stderr 會印「近 7 天第 N 次」（`WEB_FLAKE_WINDOW_DAYS`）。同一條測試在視窗內第 `WEB_FLAKE_FAIL_AFTER` 次 flake（預設 3）就轉紅並點名；設 0 關掉。
- Go 測試結果會重用（`go test` 快取，各 worktree 共用）：`check.sh` 把可快取的那組放在只含 `godaemon/` 的臨時 repo 副本裡跑，讀 module 外的檔一律紅；讀外面或靠子行程讀檔的套件列在 `scripts/go-uncached.txt`，永遠 `-count=1`。機制、限制與退回不快取的條件見 [BUILD-CACHE](BUILD-CACHE.md)「Go 測試結果重用」。`CHECK_GO_UNCACHED=1` 整輪不用快取。直接跑 `go test` 不經這些步驟，要可信的結果請走 `check.sh` 或加 `-count=1`。
- `check.sh` 每步的 `==> 名稱` 行照舊，做完另印一行 `<== 秒數（開始時間）：名稱`；Go 測試後印「reused n of m package results」或「reuse off: 原因」；最後一行 `check-stats: {…}`（mode、排隊秒、負載閘秒、執行秒、選到的套件數、重用 n/m、exit），同一行附加到 `~/.cache/agents-manager/check-stats.jsonl`（分支只記短雜湊；不自動裁切；寫不進去不影響結果與 exit code）。ubuntu-ci 的 go 段停用重用時，status 文字加「go 快取停用」。
- `quick` 的小型改動不等 `CHECK_MAX_LOAD` 負載閘。刻意只看改動本身的計畫：沒有 cmd、最多 3 個 Go 套件、沒有 web／ops；固定附加的守門測試不計（所以實際會跑約 8 個套件與 cmd 守門，加全樹靜態檢查）。fall-back、`CMD_ALL`、base 不明、web 或 ops 一律照常等。仍佔 quick 名額，go 沙箱名額自己的負載限制照舊。
- 派工做出的 commit 加 trailer `Request: <request id>`（不強制）。
- Go 測試同樣只重試一次（`scripts/race-shards.sh`，`check.sh` 的 changed／quick／go 都走這裡）：只把紅掉套件裡具名的頂層測試單獨用 `-race -count=1` 重跑，全部看到 PASS 才算綠，stderr 印出重試了哪些，並記進同一份 flake 紀錄、套同一個 `WEB_FLAKE_FAIL_AFTER`。失敗超過 5 條、DATA RACE、panic、fatal error、編譯失敗、逾時、被 signal 殺掉、或紅的原因不只是具名測試，一律不重試。
- **The web part can run on a remote Mac** (`scripts/web-check-remote.sh`, used by `scripts/check.sh` for `web` and `changed`; `web-bundle`, `web-verify`, Go and ops tests always stay local). Enable it with `AGM_WEB_CHECK_SSH=<ssh target>` or one line holding the target in `~/.config/agents-manager/web-check-remote`; never put the address in the repo. The target must already work with `ssh -o BatchMode=yes` and needs perl, curl and a POSIX userland.
  - It sends `web/` and the two scripts as they are in the worktree (uncommitted and untracked included, ignored and secret-looking files excluded), then runs `scripts/check.sh web` there with a clean environment, `nice`, 5 test shards, and a private bun of the local version (checksum verified).
  - Over there it writes only under `~/.cache/agents-manager/web-check/`: `run-<id>` (removed after the run) and `cache/` (that bun and `node_modules` per lockfile hash, at most two, about 235 MB with one).
  - It runs locally instead when not configured, unreachable, another run holds the lock, the 1-minute load there is above 6, free+inactive memory is under 3 GB, setup fails, the connection drops, or the time limit passes (`AGM_WEB_CHECK_LIMIT`, default 900 s). A result counts only with the run's end marker; a failing check there is a failure and is not retried locally. `AGM_WEB_CHECK_LOCAL=1` forces local.
  - The remote `vite build` only verifies; `web/dist` here is not updated. The flake history is kept on the remote.
  - The CI checkout (`~/.cache/agents-manager/ci`) always runs locally.
- **Test memory**: `web/test/assert-dom.ts` (preload) keeps a failing `node:assert` equality on a DOM node to a short description; without it the message prints the whole React tree and bun can grow to tens of GB. As a net, every `bun test` a bot starts is limited to `WEB_TEST_MEM_CAP_MB` (6144, 0 turns it off) for its whole process tree, on any branch: the daemon puts `bun` and `bunx` shims (`godaemon/internal/herdrshim/assets/bun.sh`) in each bot's `bin/`. It also covers `bun run <script>` when the script runs `bun test`; other bun commands pass straight through, as does a call by the absolute path of bun. The limit is a user systemd scope where available, otherwise an RSS watcher (macOS). `scripts/web-test-shards.sh` uses the same file, so CI and the remote run are capped per shard and a capped shard is not retried. Reproduce such a failure only under a cap (`systemd-run --user --scope -p MemoryMax=3G -p MemorySwapMax=0 timeout 60 bun test <file>`).
- web 個別指令：`cd web && bun run typecheck && bunx oxlint src && bun run build`（既有 warning 不算，新增的要清）。
- shell 腳本裡變數後面接全形標點一律寫 `${VAR}`：macOS 的 bash 3.2 會把標點併進變數名，`set -u` 下直接 unbound variable 而中止。`scripts/ops/lint-shell-vars.sh`（`scripts/check.sh ops` 與 CI 的 ops job 都會跑）會擋住。
- 改動 shell／行程／signal 或 BSD 與 GNU 工具差異時，仍要在 Mac 原生驗證對應的測試，用下一條的 `scripts/mac-test-remote.sh`（跑不了才標「Mac 未驗證」由 lead 安排）；不要為了驗證去等或觸發 GitHub Actions（使用者 2026-09-28：CI 一律在 agm-host 或 Mac 本機跑）。
- **Browser tests of the meeting joiner** (`godaemon/internal/meeting/joiner`): plain `go test` skips them, because the Go sandbox hides the installed Chrome. Run `scripts/meeting-browser-check.sh [-test.v -test.run X]`: same isolation (no outside network, no real home, no daemon), plus the Chrome for Testing that agent-browser installed. `MEETING_TEST_RACE=1` adds the race detector, `AGM_MEETING_MEASURE=3m` measures memory and CPU.
- **Go and single shell tests on the Mac** (`scripts/mac-test-remote.sh`, user 2026-12-26): from the repo root, `scripts/mac-test-remote.sh ./internal/trust ./internal/cmd/hook [-- -test.run X -test.v]` (package paths as from `godaemon/`) or `scripts/mac-test-remote.sh --shell scripts/ops/some_test.sh`. It uses the ssh target of the web check; never put the address in the repo.
  - The darwin/arm64 test binaries are built here (no Go on the Mac) and sent with the tracked files as they are in the worktree; untracked files are not sent (`git add -N` sends them), secret-looking ones never. Up to 4 packages run side by side (`AGM_MAC_TEST_JOBS`), fewer when the load there passes 6; no `-race`.
  - Everything runs in `sandbox-exec`: no signal outside the sandbox, no write outside the run directory `/private/tmp/agm-mt-<uid>/<id>` (the parent is mode 700 and refused if it is a link, not ours or more open), no read of the real home, no network except localhost. Each run first proves these four refusals; if one does not hold, nothing runs. Do not loosen the profile to make a test pass.
  - Exit code: 0 passed, 1 a test failed or did not build, 2 wrong usage, 75 not run (not configured, unreachable, busy, an audio test (`agm-call`) running there, lock held, proof failed, connection lost, or over `AGM_MAC_TEST_LIMIT`, default 900 s). 75 is not a pass.
  - Known to fail because of the sandbox, not the product: fixed paths in `/tmp` (also the fallback when a test clears `TMPDIR`), bash here-documents (macOS bash 3.2 always writes them to `/var/tmp`), `ps` (setuid), and tests that need the Go toolchain. The summary names the causes it sees; no hint does not prove a product fault. A test that treats a failing `ps` as "process gone" passes without proving it; the summary marks packages whose tests call `ps`.
- 工作樹裡別人的 WIP 讓編譯掛掉時，對**你 staged 的內容**驗：`git archive` 出來或用 `git stash --keep-index` 以外的方式，總之不能碰別人的檔。
- UI 改動要看真畫面：**一律用 agent-browser**（CLI，使用者 2026-10-13 裁示；`agent-browser --session <你的 agent 名> open <網址>`、`screenshot`、`snapshot`，用法看 `agent-browser skills get core`；用完 `close`）。禁止用 ego lite、禁止自己另起 Chrome／其他 headless（AG Man 硬規則）。repo 裡要量座標、拖曳或逐步截圖的腳本（`scripts/pinned-drag-shots.mjs`、`rewind-shots.mjs`、`auth-login-shots.mjs`、`verify-blocked-mobile.mjs`）透過 `scripts/ab-cdp.mjs` 接上自己的 agent-browser session（`AGENT_BROWSER_SESSION`，沒設就用 `AM_AGENT_NAME`）的 CDP，不另起瀏覽器，跑完會關掉那個 session；新腳本照這個寫法；截圖放 `docs/screenshots/<feature>/`。主機沒裝 agent-browser 就只做 DOM／純函式測試，回報時講清楚沒看過真畫面。
- daemon 的 loopback 位址只適用於 **daemon 所在主機**。本機 Bot 用注入的 `AM_PORT`；遠端 Bot 沒有 `AM_PORT` 是設計，依共用啟動指引的部署入口連線，不猜遠端 localhost、不另開 daemon。Bot 使用自己的 `X-AM-Bot-Id`／`X-AM-Bot-Token`，不讀共用 ui-token。模型查詢另帶實際執行 child 的 `host`／`identity`，詳見 [API §12.1](API.md#121-get-apimodelskindclaudecodexgrokagyhostnameidentitynamerefresh1)。
- **完整 CI 在 ubuntu 背景跑，不要等**（issue #716，使用者 2026-09-28）：agm-host 上的 `scripts/ops/ubuntu-ci.sh` 每分鐘撿最新的 main HEAD，依各段成功祖先到 HEAD 的累積差異挑受影響部分（go 段的測試再縮到 `scripts/check-go-ci-plan.sh` 列的套件），全部測試只在上表的時候補跑（同時只跑一輪、中間的 sha 不補跑；基準失效或未知路徑仍全跑），結果寫成 commit status `ubuntu-ci`。推完就去做下一件事；之後用 `gh api repos/Eden-Sun/agents-manager/commits/<sha>/status -q '.statuses[]|select(.context=="ubuntu-ci")'` 看結果。GitHub Actions 只剩 PR 與每日排程，**任何收尾、驗收、restart 判斷都不等它**（使用者 2026-09-28）。
