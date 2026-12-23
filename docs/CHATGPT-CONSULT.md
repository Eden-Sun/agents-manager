# OB（網頁 GPT 外腦）

「問 OB」「請 OB review」指透過 ego lite 的 ChatGPT 網頁取得第二意見，原稱 GPT 外腦。worker **不呼叫任何 LLM**（#1919：以前的 Sonnet 操作員只被要求呼叫一次 consult、輸出整個丟掉，沒有判斷，只花訂閱額度），只負責把問題交給網頁並取得回答；原任務 bot 決定如何採納，仍須自己查程式與驗證。設計取捨、review 分歧、根因第二意見適合 OB，查得到的事實與例行進度不必問，也不必先向 AGM 申請一般諮詢。

## 專案隔離

- 索引只用 **AG Man project ID**，不用 project label／目錄名／worktree 名。同 ID 改名或換 bot 仍沿用對話；不同 ID 即使同名也不能共用 URL。
- 每專案一個 ChatGPT 對話、一個分頁。首則新對話訊息寫 `OB｜專案名稱｜project ID`；ChatGPT 自動產生的側欄標題不是索引依據。

### 對話輪替（使用者 2026-09-16）

一個 project 一串，但**那一串會輪替**：問滿 `OB_ROTATE_TURNS`（預設 20）題、或開了 `OB_ROTATE_DAYS`（預設 14）天之後，
下一題會在**同一個分頁**開新的一串，舊的收起來但查得到（`conversations` 表，`retired_at` 有值）。
不輪替的話那串只會愈長愈慢，而且 GPT 回答新題目時帶著整段不相干的舊脈絡——不同題目擠在同一個對話正是這樣來的。

- `projects.url` 永遠是**目前**那一串。歷史在 `ob.py status --project-id <id>` 的 `conversations`，
  同一個欄位也會說下一題會不會換（`rotate_next`）。
- 換串是**派送前**決定、記在那一單的 `rotate` 欄位上：`remember_url`／`finish` 靠它分辨「刻意換串」與
  「別的分頁冒充這個 project」——後者仍然一律 `conversation_changed`。所以 `collect` 一筆換串中的舊單也還原得回去。
- 手動：`python3 scripts/ob.py rotate --project-id <id>`——標記「下一題換」，不會現在就開一個沒人問過問題的空對話。
- 分頁不會跟著變多：換串時重用這個 project 原本那個分頁，把它導到新對話。
- 共用一個 worker（不是每個 project 一顆常駐程序）。worker 領到一筆就直接呼叫 `browser_consult()`（`ego-browser nodejs` 跑固定的 `chatgpt-consult.mjs`），不啟動 `claude`、沒有 MCP 層；ego-browser 的環境只帶基本 shell 變數，不繼承 caller 的 bot 憑證、API key 或 Claude session。
- 專案、request ID 與正文都從 DB 的那一列取，沒有任何東西能改收件專案或正文。瀏覽器 journal 的收據才是 `answer`，ego 的 stdout 不算數。
- **每個 claim 只試一次**：同一個行程對同一個 claim 再被要求操作瀏覽器時回 `already_attempted` 並停止（以前由 MCP 層擋，現在是 `ob_operator.attempt`）；加上 journal 判斷（已送出就 `unknown`／`delivery_unknown`），不會重送。
- 請求、結果與 project→URL 對應在 `~/.config/agents-manager/ob/ob.sqlite3`。SQLite 交易、唯一鍵與 OS worker/browser lock 防止重複派送、跨專案 JSON 覆蓋與同時操作網頁。
- 保留期：worker 啟動時（持 `worker.lock`）刪掉 `done`／`failed` 且超過 90 天沒更新的請求列與它的 `<id>.browser.json` journal（`OB_RETENTION_DAYS` 可改，`0` 關掉）。`pending`／`running`／`unknown`／`waiting_quota` 不論多舊都不刪；`projects`、`conversations`（含已輪替的舊對話 URL）與設定不動。被刪掉的 request ID 之後再送，會當成新題目。
- `browser.lock` 會**等**（最多 720 秒，跟瀏覽器逾時同級）：`collect`／`resolve` 正在操作瀏覽器時，worker 的請求排隊等，等不到就**放回佇列**（`pending`）下一輪重排，不標 `failed`（那筆連送都沒送出去）。
- 結束碼：只有 `work` 撞到「已經有一顆 worker」時回 0（被 kick 出來的重複 worker 安靜退場）；其他子命令撞到忙碌一律非 0，stdout 是空的——用退出碼判斷的呼叫端不會把它當成對帳成功。

## bot 怎麼問

```sh
python3 scripts/ob.py ask --project-id 01M1Y7BNVPQHSFAY3KYBR922Z6 \
  --request-id design-review-001 --wait 600 "背景、選項、代價與需要第二意見的問題"
python3 scripts/ob.py ask --project-id <project-id> --request-id <stable-id> -f question.md
python3 scripts/ob.py status <回傳的id>
python3 scripts/ob.py status --project-id <project-id>
```

不給 `--project-id` 時，必須有 `AM_BOT_ID`，CLI 從本機 daemon 找到該 bot 的 project；找不到就拒絕，不猜 cwd。明給的 ID 也會核對 project 存在。本機 daemon 固定 `127.0.0.1:7788`，遠端專案需在對應主機提交。`--request-id` 必填：同 project＋request ID＋相同正文／來源只回原單；換內容回 `request_mismatch`。

`ask` 先持久化，再啟動共用 worker；不帶 `--wait` 立即回收據，等待逾時也不取消、不重送。`--no-start` 只排隊。`OB_DATA_DIR`／全域 `--data-dir` 可指定隔離資料目錄。其他 repo 可用已安裝 CLI 的絕對路徑；父 bot 派工／重用 child 時帶入 CLI 路徑、文件與同一 project ID。

舊入口 `scripts/chatgpt-consult.sh` 現在轉交 `ob.py ask`，`-p` **改為 ID**、必須附 `--request-id`，不再直接操作瀏覽器。移除自動猜 label 與 `--new`，避免不知情地建立第二串對話。

## 狀態與額度

- `pending`：已持久化待送（未 configure 也能排隊，回 `operator_configured:false`）。
- `running`：已由 worker 領取。
- `done`：瀏覽器回答與 URL 已保存，可由任何原呼叫者查原單。
- `waiting_quota`：**已不再產生**（worker 不吃模型額度）。只為升級前留在 DB 的舊列保留：仍可被撿起，或 `retry <id>`。
- `failed`：沒有送出收據，檢查登入／ego-browser／瀏覽器後可 `retry <id>`。
  ego lite 根本沒在跑時（GH #65）會標成 `browser_not_running`，訊息直接講「請先開啟 ego lite 再重試」；
  這種一定連送都沒送出，留在 `failed` 讓人直接 retry，不會誤判成要 collect 的 `unknown`。
- `unknown`：可能送出過（journal phase 已是 `dispatching`／`sent`）或 worker 中斷。journal 停在 `opened`／`preparing`（還沒真正送出）標成可 retry 的 `failed`，不會擋同 project 的佇列。該 project 的後續單在 `unknown` 時暫停，其他 project 可繼續。用 `collect <id>` **只讀取原回答、不再送出**，依 request marker 配對，不拿最後一則不相關回答冒充。尚無 URL 或對話狀態無法確認時，先人工／bot 查看 journal 指向的原分頁；確定根本沒送出才 `resolve <id> --confirmed-not-sent`，並保留原 journal 作為對帳紀錄。不要用新 request ID 繞過。

worker 意外退出留下的 `running`，在重放 `ask`、`ask --wait`、`status`、`collect` 或執行 `recover` 時，以 `worker.lock` 確認沒有存活 worker 後轉為 `unknown`；保留原單與瀏覽器 journal，絕不重新送出。存活 worker 持鎖時不改狀態。`recover` 回 `{worker_running,recovered[]}`，無 id 的 `status` 也列出本次恢復的 id。`collect` 等待原 request marker 對應的完整回答，不以頁面目前渲染的歷史訊息數判斷完成。

問題先整理專案、現況、選項與取捨；ChatGPT 看不到 repo，只看得到提供的內容。不要送 token、密碼、ui-token 或客戶資料——入口（`Store.submit`）會擋明確長得像憑證的內容（目前的 ui-token、PEM 私鑰、GitHub／Anthropic／AWS／Slack 的 token 格式、`X-AM-Token`／`X-AM-Bot-Token`／`X-AM-Service-Token: <值>`、`AM_BOT_TOKEN=`／`AM_HOOK_TOKEN=<值>`、`Bearer <值>`、JWT），回 `secret_in_question`、不入佇列，錯誤訊息只講種類不回顯值；拿掉再送。回報區分「OB 建議」與「本機已驗證」，附對話 URL 方便查證。OB 不替代使用者授權或 AGM 的 ownership／運維裁示。

## 安裝與帳號

只需 Python 3、Node 與 ego-browser，不需要 Claude Code 帳號、Rust rebuild 或 daemon 重啟。worker 不是 AG Man pane，不開 remote control；由 `ask` 啟動的一個本機服務程序承接佇列，沒有請求時只做本機輪詢。

將 `ob.py`、`ob_store.py`、`ob_operator.py`、`agm.py`、`chatgpt-consult.mjs`、`chatgpt-consult.sh` 放在同一個穩定目錄（例如 `~/.config/agents-manager/ob/bin/`），不要指向之後會刪掉的 worktree。先 configure，再交給 bots 使用：

```sh
python3 scripts/ob.py configure            # 只記 ego-browser 路徑（--ego-binary 可指定）
python3 scripts/ob.py work --once  # 手動處理一筆；work 不帶 --once 持續處理
```

configure 只存 ego-browser 路徑，不保存 token；升級前設定裡殘留的 `claude_binary`／`claude_config_dir` 不再被讀取（下次 configure 就會被覆寫掉）。worker 運行中禁止 configure；先 `stop`，等 `status` 的 `worker_running:false`，再改設定。更新安裝檔前也先等佇列閒置並停止 worker，避免執行半套版本；不須重啟 daemon。

既有 `chatgpt-consult.json` **不刪、不依相似名稱自動合併**。由維護者明確指定原 entry 與 project ID，保留已有脈絡：

```sh
python3 scripts/ob.py link --project-id <project-id> --legacy-key <舊登錄key>
# 或明確指定原對話
python3 scripts/ob.py link --project-id <project-id> --url https://chatgpt.com/c/<conversation-id>
```

一個 URL 不能同時綁兩個 project，也不覆寫已綁定 project 的不同 URL。先 link，再讓該專案送第一題。
`--legacy-key` 找不到時各自回明確的錯，什麼都不寫：`legacy_file_not_found`／`legacy_file_invalid`（舊檔不在或不是 JSON）、`legacy_key_not_found`（key 不在檔裡，訊息列出現有的 key）、`legacy_entry_has_no_url`（entry 沒有 url）。

## 瀏覽器保留與驗證

沿用唯一 task space **「ChatGPT 決策顧問」**，不因簡稱 OB 改名。任何 bot、AGM、browser-gc 都不能關它或它的分頁、刪除 OB 資料庫／journal／舊登錄檔（SPEC §18.4）。已知對話的分頁消失會回原 URL；新專案不用他人的空白 ChatGPT 草稿頁。使用者接手、登入問題或網頁改版時停止，不另開 space 規避。

`scripts/check.sh ob` 跑隔離的 Python 佇列／operator 測試與 Node 瀏覽器契約測試，不消耗網頁額度。真實驗證另以明確指定專案的短問題測試，確認回傳 `done` 與相同對話 URL。

**入口的資源與權限界線**（對抗式審查）：`ask --file` 只收 UTF-8 的一般檔案、至多 256 KiB（FIFO、`/dev/zero`、目錄、超大檔在讀之前就拒絕，不會卡死或吃光記憶體）；一題至多 10 萬字（`question_too_long`）；資料目錄（預設 `~/.config/agents-manager/ob`）一律收成 `0700`（既有的較寬也會被收緊），檔案另有 umask 077。送去瀏覽器的網址只有固定的 `https://chatgpt.com/` 與 `https://chatgpt.com/c/<id>`（Python `fullmatch` 與 JS 兩邊各驗一次，journal 裡瀏覽器那端寫的網址讀進來也驗），`file://`、`javascript:`、`chrome://`、帶 userinfo 的假網域、換行／fragment 一律拒絕；瀏覽器端的腳本是固定的（只有 JSON 參數進去），不執行呼叫端給的任何程式碼，也不讀 profile 或 cookie。同一時間只有一顆 worker、一把 `browser.lock`，ego 逾時 720 秒，逾時殺整個行程群組。
