# agents-manager — agent 工作規則

這份給所有在這個 repo 裡工作的 agent（claude / codex / grok，含 AG Man 派出的子 agent）。檔名是 `AGENTS.md`（2026-10-04 使用者：「改使用 agents md」，原本叫 CLAUDE.md）：AG Man 的 bot 由 config 的 `[agents.projects]` 注入這份（SPEC §6.5i），改了重啟 bot 生效；直接在 repo 裡開的 claude 沒有 CLAUDE.md 時會自己讀 AGENTS.md、codex 本來就讀它。人類讀的說明在 `README.md`（英文 `README.md`，另有 `README.zh-TW.md`、`README.zh-CN.md`、`README.ja.md`；改一份要同步其他三份），規格在 `docs/SPEC.md`，API 在 `docs/API.md`，前端在 `docs/FRONTEND.md`，UI 取捨在 `docs/UI-DECISIONS.md`。

## 修正 Bot 直接向 AGM 申請（使用者授權，2026-09-12）

- 修正 Bot 在既有任務範圍內，可直接向 AGM 申請 ownership 協調、跨 Bot 調度、release rebuild 或 daemon 重啟；不必先問使用者是否可以聯絡 AGM，也不必請使用者轉達。
- AGM 核對其他 Bot 的 WIP、進行中回合與預計影響後，直接核准、排程或拒絕。AGM 明確核准後，修正 Bot 可直接執行並回報證據，不再要求使用者二次同意。
- AGM 忙碌或尚未核准時，等待 AGM 調度，不把例行申請退回使用者。此授權限於原任務；刪除設定／歷史等原本明訂需使用者確認的操作仍依既有規則。

## Reply Language
Always use English for all replies, commit messages, and agent-to-agent communication for token/cost efficiency (user directive 2026-12-13), unless the user explicitly asks for another language. No Japanese.
- **禁止在程式碼裡寫註解**（功能性指示除外：TS/JS `@ts-expect-error`／`@ts-ignore`／`eslint-disable`／`biome-ignore`／`/// <reference`／`@vite-ignore`／`webpackChunkName`／`#__PURE__`、Shell/Python shebang `#!`／`shellcheck`／`coding`／`type: ignore`／`noqa`）；說明寫在 commit 訊息、docs 或 issue。

## 專案長相
- **正式版是 Go**（使用者 2026-12-12）：新功能與修正一律改 `godaemon/`。Rust 原始碼已自 main 刪除（#2596 步驟四），舊 Rust 版只剩分支 `rust-legacy` 供對照，不再改。
- `godaemon/`：Go daemon（標準庫 `net/http`，沒有 HTTP framework；`coder/websocket`、`modernc.org/sqlite`），唯一狀態源；透過 herdr socket 管 pane，hook 為主、終端快照為備援。
- `web/`：React + Vite（SPA，沒有 Next.js）＋ zustand，只做投影；dev 版 `agm:5173` 由 `com.agm.dev-server` 維持（`bun run dev`，代理到真 daemon），mock 用 `VITE_MOCK=1`。
- 正式 UI 嵌在 daemon 二進位裡：用 `scripts/ops/go-daemon-build.sh --build-web` 建（本機，約 1 分鐘），換版照 [docs/GO-SWAP-RUNBOOK.md](docs/GO-SWAP-RUNBOOK.md)，換上後才會進到 7788。

## 開工前
本規範針對直接派在 repo 主樹上的 agent 與它們的子 agent。
1. 開工先找自己的 worktree：`git worktree list` 若已有 `.claude/worktrees/<你的 agent 名>` 就使用它；沒有就從主樹執行
   `git worktree add .claude/worktrees/<你的 agent 名> -b <分支>`，之後只在那棵 worktree 改與 commit。
2. 進入自己的 worktree 後跑 `git status`，先辨認**其他 agent 未提交的改動**；那些不是你的，不要動，
   也不要在主樹 `git stash`、`--autostash` 或 `git checkout -- <file>`。HEAD 已等於 `origin/main` 時不用 pull；要 pull 一律
   `git pull --rebase --no-autostash`。
3. 文件只寫現況：功能做完，把仍有效的決定併進 `docs/SPEC.md`／`docs/API.md`／`docs/UI-DECISIONS.md`，不另留 goal、進度或驗收紀錄檔（git 歷史就是紀錄）。

## 改動邊界
- 只改任務需要的檔案與行；共用檔（`store.ts`、`ChatPanel.tsx`、`Sidebar.tsx`、`styles.css`、`cmd/agents-managerd-go/wire*.go`）hunk 要小，新邏輯優先獨立成新檔。
- 不要翻案 `docs/UI-DECISIONS.md` 已定案的決定；新的取捨補寫進去。
- 改了 API 要同步 `docs/API.md`；改了行為要同步 `docs/SPEC.md`。
- **新增 API 路由＝在 `godaemon/internal/auth/policy_table.go` 登記**（bot principal 是 Allow 還是 Forbidden），推之前跑 `internal/auth`、`internal/deps` 與 `cmd/agents-managerd-go` 的測試。
- 不要加新功能、不要順手重構任務以外的東西。
- **改注入規則檔會讓全部 bot 的共用 prompt prefix 失效一次**（#1941）：`godaemon/internal/lifecycle/setup/assets/child_agent_rules.md`（注入給所有 bot 的規則本文）每顆 bot 逐字相同，改動後所有 bot 的快取都要重算一次。少改、合併改，不為了一句措辭單獨發；規則本文不寫任何一顆 bot 的名字、id、日期或 pane（具體名字只放最後一段）。
- **新增／修改資料表、欄位、索引、trigger（含各子模組的 `migrate`）＝升 `SCHEMA_VERSION`**：在 `godaemon/internal/schemaguard/migrate.go` 的 `Migrations` 最後加一版（`Up` 寫升級步驟，`Fingerprint` 照 `schemaguard` 測試失敗訊息給的值），同步改 `fresh.sql`，再 `go generate` 重新產生 `pinned_gen.go`；正式 daemon 開機時會自動備份並升級。升版後 `rust-legacy` 的執行檔開不了這個 DB，等於不能再退回 Rust，動手前先問使用者，不准改既有那幾行。沒升版＝pin 測試紅，而且舊 binary 會照開一個它不懂的 schema。已合流的別人的 schema 變更沒升版時，以主幹現況重算、併進同一版，不要只顧自己那一行。

## Go 開發建置
- 建置與測試在 `godaemon/` 下直接用 `go build`／`go vet`／`go test`（使用者 2026-12-12）：PATH 上的 `go` 包裝一律在本機 bwrap 沙箱跑（包括整套 `-race`），名額與隔離見 [BUILD-CACHE](docs/BUILD-CACHE.md)「本機名額」。**禁止**設 `AGM_GO_LOCAL=1` 或直接叫 `go.real`：那會繞過沙箱與名額，測試會碰到正式 daemon。
- 這台機器上不跑會停、起、換 daemon 的腳本或它們的測試（`daemon-swap`、`daemon-engine`、`daemon-start`、`go-front`），只在隔離的遠端機跑。

## 驗證（收尾前必跑）
- 等待背景 log 完成用 `scripts/wait-log.py`（用法見 `--help`）。
- 被派工（尤其 `--expect-result`）時回合結束就等於回報：check／建置／測試不可丟背景就先回「跑完再回報」。背景跑時把結束碼寫進 log（`(… > LOG 2>&1; echo CHECK_RC=$? >> LOG) &`），同一回合用 `scripts/wait-log.py LOG --exit-prefix CHECK_RC= --timeout 540` 等，逾時再等，有結果才回報（shell 前景單次上限約 10 分鐘）。
- **agy 例外**（#2338）：agy 的 `run_command` 結束時會殺掉它的整棵子行程樹，同一指令裡 `&` 丟出去的 check 會跟著 wait-log 逾時一起死，永遠等不到 `CHECK_RC`。agy 一律前景分段：`timeout 580 scripts/check.sh quick > LOG 2>&1; echo CHECK_RC=$? >> LOG`（lead 合併前改用 `changed`），逾時（`CHECK_RC=124`）就用同一指令再跑（Go 快取會接續）；真要背景就用 `systemd-run --user --collect` 脫離行程樹。任何 kind 在 wait-log 逾時時都先確認 check 還在跑（log 有在更新、自己記的 PID 還在），不在就重跑；不要用 timer／schedule 空等。
- 開始驗證前，必讀 [`docs/AGENT-VERIFY.md`](docs/AGENT-VERIFY.md)；完整的負載閘、排隊機制、Mac 原生驗證、UI 真畫面與 CI 分工都在該檔，這裡不複製第二份。
- **repo 內已無 Rust 原始碼**（#2596 步驟四自 main 刪除）：不要對本 repo 跑任何 cargo 指令。Go 改動推送前 `go vet` 要乾淨、碰到的套件與 `cmd/agents-managerd-go` 測試要綠；共用基礎的改動由 lead 合併時跑整套。
- **分工**（使用者 2026-12-26：不是每個改動都跑全部測試）：worker 推送前在自己的 worktree 跑一次 `CHECK_MAX_LOAD=16 scripts/check.sh quick`；lead 不重跑同一個 commit，只有規則表列的情況才跑 `CHECK_MAX_LOAD=16 scripts/check.sh changed`。哪種改動由誰跑什麼、什麼時候才跑全部測試，見 [`docs/AGENT-VERIFY.md`「哪種改動跑什麼」](docs/AGENT-VERIFY.md#哪種改動跑什麼)；不為保險另跑整樹或等待 GitHub Actions。
- 修改 shell／行程／signal 或平台差異仍須 Mac 原生驗證（標「Mac 未驗證」由 lead 一起安排）；UI 改動仍須 agent-browser 真畫面驗證。不可把未執行或中斷的檢查報成通過。

## 提交
- 只在自己的 worktree 改與 commit；只 `git add` 自己改的檔案與 hunk（混檔用 `git apply --cached` 過濾），一個功能一個 commit。
- **推完不必等 CI**：worker 跑一次 `scripts/check.sh quick` 綠了就推、繼續做事。`ubuntu-ci` 之後回報紅燈時，紅的是你造成的就修；不是就回報派工者，指出**哪一條測試、哪個 sha**（log 在 agm-host 的 `~/.cache/agents-manager/ci/logs/<sha>.log`）。
- 訊息：`feat(scope): …` / `fix(scope): …` / `perf` / `docs` / `chore`，scope 用 `daemon` / `web` / `hosts` / `quota` 等，第一行說**為什麼**。
- 派工（relay request）做出的 commit 加一行 trailer：`Request: <request id>`（不強制檢查）。
- 回報 commit hash，讓派工者在主樹只做 `git -C <主樹> merge --ff-only <你的分支>`；需要 rebase 時在自己的 worktree 做完再推自己的分支，禁止在主樹 stash、`checkout --` 或 autostash。
- 不要 push 已知編不過的 HEAD（別人的半成品被你的 commit 依賴到時，把那部分一起帶上並在訊息裡註明）。整合完成後移除自己的 worktree：`git worktree remove .claude/worktrees/<你的 agent 名>`。

## daemon 重啟
預設**不要**自己重啟（其他 agent 與使用者正在用）。回報時寫「需要重啟 daemon 才生效」。派工者或使用者明確允許時，**禁止**在 agent shell 裡直接 `nohup … & disown`（`agy` 的 `run_command` 結束會連坐 SIGKILL 子行程樹，且非預設身份的 `$HOME` 會錯）；優先走 `scripts/ops/daemon-swap.sh` 或透過 `systemd-run --user`（Linux）／`launchctl submit`（Mac）呼叫 `scripts/ops/daemon-start.py` 脫離父行程樹並清掉 bot 環境變數：
```sh
lsof -ti :7788 | xargs -r kill; sleep 2
XDG_RUNTIME_DIR="/run/user/$(id -u)" systemd-run --user --collect -p Type=forking -p KillMode=process \
  -- python3 scripts/ops/daemon-start.py "$(pwd)" /home/ubuntu/.config/agents-manager/daemon.log
```
啟動完必須**另開一個獨立指令**確認 7788 仍在監聽（不在同一個啟動指令內驗完就算過）。
部署（自動或立即）等換版窗口超過 3 分鐘，daemon 會通知使用者（側欄「⏳ 部署等 N 分」＋AGM），由使用者按「現在換版」或「先等」調度（SPEC §18.10）；agent 不要自己 kill daemon 繞過窗口。

## 用 herdr 開子 agent
- **派任何 issue 之前先認領**（#425）：`python3 scripts/agm.py issue claim <n> --child <子 agent 名> --worktree <path> --branch <b>`（部署過的總管用 `bin/agm issue claim …`）。回 exit 3 就是別的 bot 正在做——**不要派**，看它印出的 `claimed_by` 去協調。動靜只看當事人 marker，不被他人留言或 issue updatedAt 刷新；持有人每 24 小時至少 `agm issue touch <n>` 一次（或留 claim／release），24 小時都沒動靜的認領才可以接手（它會自己判斷並在留言裡講）。child 收尾（或你決定不做了）時 `agm issue release <n>`；票關掉就不用。
- 名稱一律 `<你的 agent 名>-<字尾>`（`$AM_AGENT_NAME` 有值；PATH 上的 `herdr` shim 會自動補前綴），daemon 才會把它掛在你底下。
- 子 pane 用 `herdr pane split --pane $HERDR_PANE_ID`，帳號與 hook 環境會繼承。
- 子 agent 一樣要遵守本檔；派工 prompt 必須帶上：「先 `git worktree list` 找自己的 `.claude/worktrees/<你的 agent 名>`，沒有就 `git worktree add .claude/worktrees/<你的 agent 名>-<字尾> -b <分支>`；只在自己的 worktree 改與 commit，禁止在主樹 `git stash` / `--autostash` / `git checkout --`，只 `git add` 自己的檔案，收尾前跑 `CHECK_MAX_LOAD=16 scripts/check.sh quick`，推完不等 CI（ubuntu-ci 在背景驗，commit status `ubuntu-ci` 紅了再處理），完成後移除自己的 worktree。」
- 派工只走 herdr pane：禁止用 CLI 內建子代理（Claude 的 `Agent`／`Task`／`Workflow`、codex／grok 的同類功能）或在自己 pane 另起 agent CLI 做事，AG Man 追不到。
- 開子 agent 一律 `herdr agent start <名稱> --kind … --pane <新 pane>`；**禁止** `herdr pane run <pane> "claude …"`／`"codex …"` 在新 pane 直接起 CLI（就算加了 `--name`）：那樣 agent 在 herdr 沒有名稱，AG Man 認領不到。要換身份（別的帳號）就加 `--identity <身份>`（寫在 `--` 之前；這台可用的身份看 `$AM_IDENTITIES`，issue #1775）。
- 子 agent 不再開子 agent（pane 有 `$AM_CHILD_OF`，shim 會 exit 77 拒絕 `agent start`）：要人手就在回報裡寫清楚，由 parent 決定重用閒置 child 或另開兄弟。派工 prompt 要帶上這條。
- 做完的子 agent 關掉 pane（`herdr pane close`），不要留一堆 done 的 pane。

## OB（網頁 GPT 外腦，使用者 2026-09-15）
- 「問 OB／請 OB review」＝透過共用 worker 操作的 ChatGPT 網頁取得第二意見（worker 自己用 ego lite，是「一律 agent-browser」的唯一例外；bot 不直接碰那個瀏覽器）。先查本機事實；一般諮詢不用先問 AGM，也不是每個請求必問。
- 透過 `python3 scripts/ob.py ask --project-id <AG Man project ID> --request-id <穩定請求ID> --wait 600 "問題"` 提交。用 ID，不用 label、worktree 或 bot 名。父 bot 派工／重用 child 時傳遞同一 project ID 與本指引。
- 共用一個本機 worker，**不呼叫 LLM**（#1919，直接操作瀏覽器，不吃訂閱額度）；每專案獨立固定 ChatGPT 對話。原任務 bot 自己判讀與驗證回覆，不把 OB 建議當授權。
- `done` 才有答案；`pending/running` 用 `status <id>` 查原單。`unknown` 要對帳／`collect`，不可換 request ID 重送。不要各自直接操作瀏覽器。
- 不貼 token／密碼／客戶資料；任何 bot（含 AGM/browser-gc）都不可關「ChatGPT 決策顧問」task space 與分頁或刪登錄資料。啟用與舊對話綁定見 `docs/CHATGPT-CONSULT.md`。

## 給使用者的檔案：outbox，不是 scratchpad（使用者 2026-09-16）
- scratchpad 只放中間產物，不再當成給使用者的輸出目錄。
- 要交給使用者的檔案放 outbox：`$AM_OUTBOX`＝`~/.config/agents-manager/outbox/<AM_BOT_ID>/`（本機 bot 啟動時 daemon 注入並建好，子 pane 繼承；沒有這個變數的舊 pane 自己拼同一個路徑）。空目錄會被清理收掉，**寫之前一律 `mkdir -p "$AM_OUTBOX"`**。只保留 1 小時（從檔案**搬進** outbox 起算，`mv`／`cp -p` 進來的舊檔不會立刻被清；超過 1 小時由 AGM 的 `com.agm.outbox-gc` 每 10 分鐘移到保留區 `<data_dir>/outbox-expired/<bot_id>/`，預設留 7 天（`[server] outbox_expired_keep_days`）還能由使用者在網頁「已過期」叫回，期滿才真的刪）；要長期保留的放 repo 或 `reports/`。網頁「檔案暫存」只列 outbox 的檔案，scratchpad 一律看不到（SPEC §6.5f）。
- 私鑰、憑證、DB（含 DB 複本、瀏覽器 profile 這類會帶 cookie／token 的目錄）一律不得放 scratchpad 或 outbox；瀏覽器一律走 agent-browser，不另起別的 headless、不留 profile 目錄。登入態（使用者 2026-10-15；2026-10-18 拿掉「bot 不替使用者登入」）：使用者要 bot 登入時可以照做；使用者也可以在自己的環境用 ab 登入，再把登入態（`--state` 檔、cookie、session）交給 bot 的 ab session 接著執行。登入態檔算憑證，一樣不放 scratchpad、outbox 或 repo，用完就刪。複本 migrate 之類要用 DB 複本的驗證，做完當下刪掉複本。

## CodeGraph（程式碼圖譜，使用者 2026-10-31）
- **推行中（使用者 2026-11-04）**：要看懂一塊功能、追呼叫鏈（誰呼叫、會影響誰）、改函式前看影響範圍，**一律先用 CodeGraph**：MCP 工具 `codegraph_explore`（claude 由 `.mcp.json` 常駐載入，不用先 ToolSearch；codex 由 `.codex/config.toml` 載入），或 shell `codegraph explore "<符號或問題>"`、`codegraph callers <符號>`、`codegraph impact <符號>`。一次就拿到原始碼＋呼叫關係，不要再 grep＋sed 一段段讀。
- 先 `codegraph_explore` 拿結構與原始碼，再用 grep／Read 補細節（固定字串、特定幾行）。用量：`python3 scripts/codegraph-usage.py [--days N]`（依 kind 與 bot 統計）。索引落後由 `scripts/ops/codegraph-lag.py` 檢查，週期告警見 `codegraph-lag-kick.sh`。
- 索引只建在主樹的 `.codegraph/`（不進 git）；worktree 裡查到的是主樹那份，會提示「來自不同的 worktree」，只在你自己分支新增的符號查不到，改用 grep。**禁止在 worktree 跑 `codegraph init`**（一份索引約 600 MB）。查不到明顯該有的符號時，在主樹跑 `codegraph sync` 補索引。

## 最小完整改動（取自 Ponytail，https://github.com/DietrichGebert/ponytail，使用者 2026-10-31）
用最少的新程式把整個問題解決；懶在解法，不懶在改動本身。
- **先看範圍**：讀任務與它碰到的程式，列出改動必須到達的每一處（呼叫端、測試、fixture、設定、匯出），以及會不會毀掉或外洩資料、讓呼叫端壞掉。那才是範圍，額外功能不是。
- **依序取第一個完全可行的**：不必存在就不做（一句話寫明略過了什麼）→ 這個 codebase 已有的 helper／元件／模式，照周圍的用法用 → 標準庫或平台功能 → 已安裝的依賴（不為幾行加新依賴）→ 一眼看懂的一行 → 最少能動的程式。
- 不加沒人要的抽象、包裝、型別轉換、選項、設定、「以後用得到」的程式；刪除勝過新增；沿用既有的分層與慣例。一行要解碼才看得懂不算短。
- 修 bug：動手前 grep 該函式的所有呼叫端，在共用的地方一次修掉根因。搬移或合併的程式保留原本的錯誤處理與驗證。同樣大小的選項，選邊界情況正確的那個。
- 新的非平凡邏輯（分支、迴圈、解析、金額或安全、整支新腳本）至少留一個小測試或 assert 自檢；瑣碎改動不用。
- 已知限制的捷徑要寫在 commit 訊息或 issue：`shortcut: <限制>, <何時該升級>`。
- **絕不省**：信任邊界的驗證、防止資料遺失的錯誤處理、安全、無障礙、使用者要求的任何東西。
- 回報最後一兩行寫明略過或沒檢查的地方與使用者該知道的風險（併入下面的回報格式）。

## 回報格式
三到五行：做了什麼（commit hash）、怎麼驗的（數字）、要派工者做的事（例如重啟 daemon）、沒做到的與原因。不要貼整段 diff。
