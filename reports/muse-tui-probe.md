# Muse Code TUI 畫面特徵探勘（#2561）

- 版本：Muse Code 1.4.28（`1.4.28-R10562.1`），Linux x86-64，2026-12-11 實測。
- 畫面一律是 `herdr pane read --source visible` 的原始輸出（103 欄 × 53 列）；樣式取自 `--ansi`。工作目錄路徑以 `<ws>` 代替。
- 模型回合用 `muse-ember-1.1`／`low`；不需要模型的畫面用 `--provider echo --echo-delay-ms 8000`（不需登入、不吃額度）。
- 沒做到的：額度用完、API 錯誤、自動 context 壓縮三種畫面沒能重現（見 §10）。

## 0. 實測方式與踩到的三件事

1. **herdr 會把跑著 muse 的 pane 自動認成 agent pane**：直接在 shell pane 跑 `muse` 之後，`herdr pane send-text`／`send-keys`／`close` 全被 daemon 擋（`agent_pane_forbidden`，要求改用 `herdr agent prompt`），`herdr pane get` 的 `agent_status` 變成 `idle`。第一個 pane 在 muse 結束後還整個消失。實測改成 shell pane 裡掛一個自有 tmux（`tmux -L museprobe`，`status off`），鍵盤由 tmux 送、畫面仍由 `herdr pane read` 讀；這種包法下 herdr 的 `agent_status` 是 `unknown`。**含意：herdr 原生就有 muse 的狀態偵測（至少 idle），daemon 可以拿到 herdr 的 `agent_status`；未經 `herdr agent start` 起的 muse pane 會變成沒人認領的 agent pane。**
2. **設定目錄只認 `XDG_CONFIG_HOME`**（`$XDG_CONFIG_HOME/muse/{settings.json,auth.json,trust.json}`），資料目錄認 `XDG_DATA_HOME`（`muse/sessions`、`session-index.db`、`tui-history.jsonl`）。`MUSE_AUTH_PATH` 只有外層 launcher 腳本（自動更新）在讀，二進位不讀：換了 `XDG_CONFIG_HOME` 就是未登入（出現登入選單，§1.2）。所以需要模型的畫面是用預設設定目錄跑，全部靠 `-c key=value` 單次覆寫，`settings.json` 的 sha256 前後一致。
3. **這台 Ubuntu 的沙箱起不來**：預設（沙箱開）下任何 shell 工具都失敗 `bubblewrap setup failed … bwrap: loopback: Failed RTM_NEWADDR: Operation not permitted`（§7.3）。要跑 shell 得帶 `--disable-sandbox`（或 `--yolo`）。

## 1. 啟動

### 1.1 啟動完成、待輸入（已信任、已登入）

```

  Muse Code 1.4.28

───────────────────────────────────────────────────────────────────────────────────────────────────────
❯
───────────────────────────────────────────────────────────────────────────────────────────────────────
  muse-ember-1.1 · low · <ws> · Auto-review
```

結構與 claude 相同：整列 `─` 規則線／`❯` 列／整列 `─`／一列狀態列。沒有外框（不是 grok 的 `│ ❯ │`）。`❯` 是 U+276F、色碼 `38;5;75`。啟動約 3–5 秒。

第一個回合結束後，空輸入框會出現灰字佔位提示（純文字分不出來，要看樣式）：

```
❯ Type @ to search and insert workspace file paths
```

ANSI：`\e[38;5;75m❯ \e[0m\e[38;5;242mType @ to search and insert workspace file paths`。使用者打的字是 `38;5;252`（§2）。**佔位字＝242，真字＝252。**

### 1.2 啟動時的攔路畫面

未信任的工作目錄（沒帶 `--trust-workspace`，也沒存過信任）：

```
Do you trust this workspace?
Workspace: <ws>

Trusting allows project-local skills, rules, hooks, and plugin config to load before the model runs.
Only trust this workspace when you trust its contents.
⟩ 1  Trust and continue
  2  Quit

Use Up/Down or 1/2, then Enter. Esc quits.
```

Enter 接受後寫進 `trust.json`（不是 `settings.json`）。`--trust-workspace` 只在這次有效、不寫檔。

未登入：

```

  Muse Code 1.4.28

  Log in with browser · Enter to choose
  Set an API key

  ↓↑ to select · Esc to quit
```

Esc 直接結束行程。這兩個畫面都**沒有** `❯` 輸入框。

模型目錄更新失敗時，標題下多一段（不擋輸入）：

```
  Could not refresh the model catalog (transport error: error sending request for url
  (…/muse-code/models)). Using the current model list.
```

## 2. 輸入框有字

```
───────────────────────────────────────────────────────────────────────────────────────────────────────
❯ hello muse probe
───────────────────────────────────────────────────────────────────────────────────────────────────────
  echo · <ws> · Auto-review
```

多行草稿：續行縮排兩格，沒有續行記號；尾端換行會留一列空白列在框內：

```
───────────────────────────────────────────────────────────────────────────────────────────────────────
❯ second

───────────────────────────────────────────────────────────────────────────────────────────────────────
```

回合進行中輸入框照樣可以打字（§4.3）。

## 3. 送出要幾次 Enter

- **一次 Enter 就送出**，前提是文字與 Enter 之間有間隔。
- **文字後緊接 Enter 會被當成貼上的換行**（不送出，草稿多一列）。實測：間隔 0／0.05 秒＝換行；0.15／0.3／0.5 秒＝送出。草稿殘留時再按一次 Enter 會把整段（含換行）送出。
- 建議 daemon：`send_text` 後等 ≥300 ms 再送 Enter，然後照 claude／codex 既有做法讀畫面確認「草稿清空＋出現回音列或活動列」，沒清空就補一次 Enter。
- **slash 補完選單不吃 Enter**（對照 #2560 與 `muse-cli-probe.md` §8 的「Enter 被選單吃掉」）：`/usage`、`/model`、`/hud`、`/compact`、`/resume` 都是字打完隔 ≥0.3 秒按一次 Enter 就執行。被吃掉的原因同樣是貼上判定：`/usage` 後緊接 Enter，Enter 整個被吞（框裡留著 `/usage`、沒有多一列），再按一次 Enter 才執行。不需要先 `Tab`。
- 補完清單把**完全同名**的指令排第一並反白（打 `/resume` 時第一列是 `/resume`，其後才是 `/resume-claude`、`/resume-codex`）；只打前綴時 Enter 執行的是清單第一列（`/mo`＋Enter＝`/model`）。daemon 送 slash 指令要送全名。
- 有參數的指令打完名稱後，框裡會接一段灰字參數提示：`❯ /resume [--last|<id-or-name>]`（指令名與字頭同色、提示是暗灰），純文字讀會把提示當成草稿的一部分。
- `Esc` 關掉 `/` 選單時，框裡的 `/` **不會被清掉**；接著打字會變成 `//hud` 當一般訊息送出。送 slash 指令前要先確認框是空的。
- 回合中按 Enter＝排進佇列（§4.3）；回合中按 `Esc`＝中斷回合（有佇列時＝立刻插話）。
- `Ctrl-C` 一次：狀態列右側出現 `Press Ctrl-C again to quit`；兩次才結束，結束時印 `To continue this session, run muse resume <session-id>`。

## 4. 處理中

### 4.1 活動列

活動列在輸入框上緣規則線的上方、隔一列空白：

```
❯ hello muse probe

◇ Thinking (1s · esc to interrupt)

───────────────────────────────────────────────────────────────────────────────────────────────────────
❯
───────────────────────────────────────────────────────────────────────────────────────────────────────
  echo · <ws> · Auto-review
```

- 字頭在 `◇`（U+25C7）、`◈`（U+25C8）、`◆`（U+25C6）三格之間輪播（約 0.3 秒一格）。**`◆` 同時是回覆與工具列的字頭，不能只靠字頭判忙。**
- 形狀：`<字頭> <標題> (<經過時間> · esc to interrupt)`。經過時間是 `0s`、`14s`、`1m 03s`。沒有 `…`，分隔是 `·`（U+00B7），不是 codex 的 `•`。
- 標題字有一段掃過的亮度漸層（每個字各自一組 `38;5;242…252`），純文字不受影響，但帶 ANSI 時字會被色碼切開，要先去色碼再比對。
- 看到的標題：`Thinking`、`Calling tools`、`Double checking`、`Running command · <說明> — running`、`Request user input <標題…> — running`、`Compacting context`。

工具執行中（第二列是提示，以 `└` 開頭）：

```
◈ Running command · Run sleep command — running (8s · esc to interrupt)
└ (ctrl+alt(option)+b to send to background)
```

回覆完成後的自我檢查階段（**仍算忙碌**，此時最終回覆已經在畫面上）：

```
◆ echo: hello muse probe

◇ Double checking (10s · esc to interrupt)
└ Checking that the task is finished · send a message to skip
```

echo provider 下這段會撐到 ~1 分鐘才逾時；真模型實測 2–8 秒。這段期間送訊息會跳過檢查、直接開新回合。

等使用者回答（§6）與 context 壓縮（§9）的活動列**沒有** `esc to interrupt`：

```
◇ Request user input Color, Fruit — running (10s)
◇ Compacting context (1s)
```

### 4.2 狀態列右側的暫時訊息

狀態列右側會短暫出現右對齊的灰字，同時左側的路徑會被縮短讓位：

```
  muse-ember-1.1 · low · …/ws · Launch overrides · ctx 4% · 5h 7% · week 2%   steering the running turn
  muse-ember-1.1 · low · …/ws · Launch overrides · ctx 3% · 5h 7% · week 2%            interrupting run
  muse-ember-1.1 · Auto-review · ctx 4% · git ma… · tokens 252,803 · 5h 6% · week 2% compacting context
  echo · /t/c/s/1/scratchpad/ws · Auto-review         model selection is not available for this session
  echo · /…/scratchpad/ws · Auto-review · ctx — · git master · tokens 0      Press Ctrl-C again to quit
```

### 4.3 回合中打字與佇列

回合中輸入框可以打字；按 Enter 後訊息進佇列，顯示在活動列下方、緊貼輸入框上緣（中間沒有空白列）：

```
◇ Running command · Run sleep command — running (10s · esc to interrupt)
└ (ctrl+alt(option)+b to send to background)

◆ Queued input · ↑ to edit · esc to send now
└ queued message while busy
───────────────────────────────────────────────────────────────────────────────────────────────────────
❯
───────────────────────────────────────────────────────────────────────────────────────────────────────
```

此時按 `Esc`＝中斷目前工具、立刻把佇列送進去：

```
◆ Ran command · Run sleep command · ⊘ · cancelled · 11s · ctrl+o

  Model interrupted to submit steer instructions.

❯ queued message while busy

◆ Thinking (1s · esc to interrupt)
```

## 5. 回覆完成、閒置

```
❯ Read a.txt and tell me its content in one short sentence.

◆ Reading a.txt now.

  Read a.txt

◆ It says hello.




───────────────────────────────────────────────────────────────────────────────────────────────────────
❯ Type @ to search and insert workspace file paths
───────────────────────────────────────────────────────────────────────────────────────────────────────
  muse-ember-1.1 · low · …/ws · Auto-review · ctx 4% · git master · tokens 83,048 · 5h 6% · week 2%
```

- 使用者回音列：`❯ <內容>`，整列有底色 `48;5;237`（輸入框那列沒有底色）；多行內容續行縮排兩格。
- 回覆：`◆ <內容>`（字頭 `1;38;5;252`），續行縮排兩格；回覆之間隔一列空白。
- 工具列：`  Read a.txt`（縮排、沒有字頭）、`◆ Ran command · <說明> · ✓ · 16s · ctrl+o`、`◆ Wrote c.txt (+1) · ctrl+o`、失敗是 `◆ Ran <指令> — failed` 加 `  └ <錯誤>`、取消是 `· ⊘ · cancelled ·`。
- 活動列消失就是回合結束；回覆與輸入框之間會留下數列空白（活動列原本的位置）。
- **回合超過約 1 分鐘**才會多一列完成標記（灰字 `38;5;242`）；短回合沒有，不能當成唯一的完成訊號：

```
◆ Worked for 1m 01s · 4:14 PM · 11/Dec
```

- 中斷（Esc）後：粉紅字（`38;5;211`）

```
◆ Interrupted · Report issues with /feedback
```

## 6. 互動提問（`request_user_input`）

面板出現在**輸入框上方**，輸入框仍是空的 `❯`、狀態列照舊——只看輸入框會誤判成閒置。

```
◇ Request user input Color, Fruit — running (10s)

  Which color do you prefer?

  ⟩ 1. Red (Recommended)             Pick red.
    2. Green                         Pick green.
    3. Blue                          Pick blue.
    4. None of the above             Optionally, add details in notes (tab).
    5. Tell Muse what to do instead  Type a direct instruction instead of answering.

  1 of 2
  Enter to select · ↑/↓ to move · ←/→ to switch question · Tab for an optional note · Esc to interrupt

───────────────────────────────────────────────────────────────────────────────────────────────────────
❯
───────────────────────────────────────────────────────────────────────────────────────────────────────
  muse-ember-1.1 · low · …/ws · Auto-review · ctx 4% · git master · tokens 122,199 · 5h 6% · week 2%
```

- 游標是 `⟩`（U+27E9，`1;38;5;75`），不是 `❯`。最後兩個選項（`None of the above`、`Tell Muse what to do instead`）是 muse 自己加的。
- **數字鍵只移動游標，不會選定**；`Enter` 才選定並跳到下一題。`Tab` 在選中列下方開一列 `      Note (optional): ▌`，`Esc` 關掉備註（不中斷）。
- 多題時每題一頁（`1 of 2`），全部答完還有一頁確認，要再按一次 Enter：

```
◆ Request user input Color, Fruit — running (32s)

  Review answers before submit · Enter to edit or submit · ↑/↓ to move · Esc to go back
    Color: Green
    Fruit: Apple (Recommended)
  ⟩ Submit answers
    Interrupt turn
```

- 送出後對話裡留下一列：`  Structured user input answered — Color: Green; Fruit: Apple (Recommended)`。
- 兩題的鍵序：`↓`／數字 → `Enter` → `Enter` → `Enter`（確認頁）。

## 7. 權限確認

### 7.1 shell 指令（`--approval-mode untrusted --approval-judge off --disable-sandbox`）

對話框**取代輸入框**（夾在兩條規則線之間，沒有 `❯` 列），上方活動列是 `Calling tools`：

```
◆ Running your command now.

◇ Calling tools (14s · esc to interrupt)

───────────────────────────────────────────────────────────────────────────────────────────────────────
Would you like to run the following command?

  $ echo probe > b.txt && cat b.txt
  Stage 1/2
  Current argv: ["echo","probe"]

⟩ 1. Allow this stage once (y)
  2. Abort the entire command (esc)
Change approval defaults in /permissions
───────────────────────────────────────────────────────────────────────────────────────────────────────
  muse-ember-1.1 · low · <ws> · Launch overrides · ctx 4% · 5h 7% · week 2%
```

複合指令**逐段核准**（`Stage N/M`），每段各按一次；有的段多一個「永遠允許」：

```
⟩ 1. Allow this stage once (y)
  2. Always allow in this workspace: cat ... (p)
  3. Abort the entire command (esc)
```

- 快捷鍵：`y` 允許一次、`p` 永遠允許、`Esc` 放棄整個指令（放棄後回合以 `◆ Interrupted · …` 結束）。選項數量與編號會變，要按快捷鍵字母，不要按數字。
- 帶旗標啟動時，狀態列的權限欄從 `Auto-review` 變成 `Launch overrides`。

### 7.2 不會問的情況

- 預設（`Auto-review`，approval judge 開）：讀檔、工作目錄內寫檔都不問；實測沒有出現任何確認。
- `untrusted` 模式下，用檔案工具在工作目錄內寫檔（`◆ Wrote c.txt (+1) · ctrl+o`）也不問；只有 shell 問。

### 7.3 沙箱失敗（這台預設就會發生）

```
◆ Ran curl -sI https://example.com | head -1 — failed
  └ environment failure: bubblewrap setup failed before command execution: bwrap: loopback: Failed RTM_
    NEWADDR: Operation not permitted

    The execution environment is broken: the command was never started and every later command will fai
    l the same way. Do not retry and do not fabricate command output; report this environment failure.
```

## 8. 狀態列（框底）

固定一列，輸入框下緣規則線的下一列，縮排兩格，欄位以 ` · ` 分隔：

```
  muse-ember-1.1 · low · …/ws · Auto-review · ctx 4% · git master · tokens 83,048 · 5h 6% · week 2%
  echo · … · Auto-review · ctx — · git master · tokens 0 · session 01a265dd-…-3ebd0721f0c4
```

| 欄位（`/hud` 名稱） | 預設 | 畫面 | 設定鍵 |
|---|---|---|---|
| Model | 開 | `muse-ember-1.1`（藍 `38;5;75`） | `tui.hud.model` |
| Effort | 開 | `low`（藍；echo provider 沒有這欄） | `tui.hud.effort` |
| Path | 開 | 完整路徑，不夠寬時依序縮成 `/t/c/s/1/scratchpad/ws`、`/…/scratchpad/ws`、`…/ws`、`…` | `tui.hud.path` |
| Permissions | 開 | `Auto-review`／`Launch overrides`（藍） | `tui.hud.permissions` |
| Context | **關** | `ctx 4%`；還沒有回合時是 `ctx —` | `tui.hud.context` |
| Branch | **關** | `git master`（不夠寬時 `git ma…`） | `tui.hud.branch` |
| Tokens | **關** | `tokens 83,048`（累計、千分位） | `tui.hud.tokens` |
| Cost | **關** | 訂閱帳號下沒出現 | `tui.hud.cost` |
| Quota | **關** | `5h 6% · week 2%` | `tui.hud.quota` |
| Session ID | **關** | `session <uuid>` | `tui.hud.session_id` |

- **額度百分比是「已用」**：`/usage` 同時顯示 `Current 6% used`／`Weekly 2% used`，與 claude 狀態列的「剩餘」方向相反。
- **ctx 是已用比例**（壓縮後由 4% 降到 3%）。
- 這些欄位可以不改 `settings.json`、每次啟動用 `-c` 打開：`-c tui.hud.context=true -c tui.hud.quota=true -c tui.hud.session_id=true`。daemon 啟動 muse 時帶上，就能從畫面讀 context、額度與 session id。
- 模型欄不驗證：`--model no-such-model-9` 照樣啟動、狀態列顯示這個假 id、回合照常回覆。畫面上的模型名不能當成「這個模型存在」的證據。
- 各種選單（`/model`、`/effort`、`/hud`）開著時狀態列會被選單蓋掉或擠到選單最下面一列。

## 9. slash 指令

### 9.1 補完選單

打 `/` 就出現，位置在輸入框列與下緣規則線之間（框被撐高），沒有游標記號，選中列只靠粗體藍字（`1;38;5;75`）：

```
───────────────────────────────────────────────────────────────────────────────────────────────────────
❯ /
  /bug                                         Report a bug to the team
  /clear                                       Clear terminal and start a fresh session
  /compact                                     Summarize the conversation to free up context; add text…
  /copy                                        Copy a response, code block, table, or ran command to t…
  /cron                                        List or delete scheduled cron jobs
  /deep-research                               Research a question across sources with cross-checking …
  /effort                                      Set the model's effort level
  ↓ 46 more
───────────────────────────────────────────────────────────────────────────────────────────────────────
  echo · <ws> · Auto-review
```

過濾後：

```
❯ /mo
  /model  Choose model
```

共 53 個；看到的有 `/bug /clear /compact /copy /create-plugin /create-skill /cron /deep-research /effort /fork /goal /help /hud /import /init /keymap /loop /manage-settings /migrate /model /plan /recap /resume /resume-claude /resume-codex /rewind /rules /settings /side /usage /vim /voice /workflows`，另外畫面提到 `/permissions /feedback /status`。技能類的列會多 ` · built-in · default skill`。`Enter` 執行選中的指令，`Esc` 關選單但留下框裡的字。

### 9.2 `/model`

選單出現在輸入框**下方**、蓋掉狀態列；輸入框仍是空的 `❯`：

```
───────────────────────────────────────────────────────────────────────────────────────────────────────
❯
───────────────────────────────────────────────────────────────────────────────────────────────────────
  Choose model

  muse-wonder-1.0
⟩ muse-ember-1.1
  muse-ember-1.0
  muse-spark-1.3
  muse-spark-1.2

  ↑↓ move · enter confirm · esc go back
```

- 游標 `⟩` 起始停在目前的模型。選同一個模型按 Enter：選單直接關掉，對話裡**沒有任何確認列**，`settings.json` 沒變。
- **沒測**：選別的模型（會不會接強度選單、有沒有確認列、會不會寫 `settings.json`）——`settings.json` 由別的執行者獨佔，隔離設定目錄又沒有登入態。切換成功與否目前只能靠狀態列的模型欄確認。
- echo provider 下只在狀態列右側出現 `model selection is not available for this session`。

### 9.3 `/effort`

```
───────────────────────────────────────────────────────────────────────────────────────────────────────
❯
───────────────────────────────────────────────────────────────────────────────────────────────────────
  Effort  |  Select Meta reasoning effort
  filter

  minimal
⟩ low                   current
  medium
  high
  xhigh
  max

  ↑↓ move · type to filter · enter confirm · esc go back
```

目前值那列有 `current`。這類選單可以打字過濾（`filter` 列），所以**選單開著時送進去的文字會變成過濾字**。

### 9.4 `/hud`

```
  HUD
  filter

⟩ Model                 On
  Effort                On
  Path                  On
  Permissions           On
  Context               Off
  Branch                Off
  ↓ 4 more
  Current model name
  ↑↓ move · enter/space toggle · type to filter · esc close
  echo · <ws> · Auto-review
```

切換立即寫進 `settings.json` 的 `tui.hud.*`。

### 9.5 `/usage`

印在對話區的外框表格（不是選單，不用關）：

```
┌───────────────────────────────────────────────────────┐
│  Session usage                                        │
│                                                       │
│    Input      250,855                                 │
│    Cached     199,608                                 │
│    Output       1,948                                 │
│    Total      252,803                                 │
│                                                       │
│    Turns             6                                │
│    Subagents      none                                │
│    Observers  3 completed (17,695 tokens)             │
│                                                       │
│  Subscription · Muse Code Everyday Usage              │
│    Current        6% used · Resets at 8:57 PM         │
│    Weekly         2% used · Resets Dec 14 at 12:00 AM │
└───────────────────────────────────────────────────────┘
```

### 9.6 `/compact`（context 壓縮）

```
◇ Compacting context (1s)

───────────────────────────────────────────────────────────────────────────────────────────────────────
❯
───────────────────────────────────────────────────────────────────────────────────────────────────────
  muse-ember-1.1 · Auto-review · ctx 4% · git ma… · tokens 252,803 · 5h 6% · week 2% compacting context
```

完成（約 5–25 秒）：

```
◆ Context compacted

───────────────────────────────────────────────────────────────────────────────────────────────────────
❯
───────────────────────────────────────────────────────────────────────────────────────────────────────
  muse-ember-1.1 · low · …/ws · Auto-review · ctx 3% · git master · tokens 252,803 · 5h 6% · week 2%
```

`Compacting context (Ns)` 沒有 `esc to interrupt`；`Context compacted` 的字是灰色 `38;5;246`。自動壓縮沒能觸發，推測同一組字樣。

## 10. 沒重現的畫面

- **API／網路錯誤**：`--base-url` 指到不通的位址只影響模型目錄（§1.2），回合照常；`HTTPS_PROXY` 不被採用；不存在的模型 id 也照常回覆。沒有找到不動帳號就能逼出錯誤的方法。
- **額度用完**：帳號 5h 只用 7%，無法重現。
- **自動 context 壓縮**：沒有把 context 灌滿。
- 二進位裡找得到的相關字樣（**未經畫面驗證**，只能當搜尋線索）：`muse: retrying model turn in `、`the subscription's usage limit is reached (`、`This restriction applies to the account, not just this request; retrying will not help.`、`No subscription allowance (`、`muse: subscription allowance unavailable: `。
- 選別的模型後的畫面（§9.2）。
- 帶 hooks 時畫面有沒有額外列（hooks 由另一位執行者負責）。

## 11. 對照 daemon 現有判讀

| 現有程式 | claude／codex 的假設 | muse 的實況 | 結論 |
|---|---|---|---|
| `composer_parse::prompt_echo_prefix`（`crates/am-base/src/composer_parse.rs:584`） | claude／grok `❯ `、codex `› `、agy `> ` | 輸入框與回音列都是 `❯ ` | 加 `"muse" => "❯ "` |
| `pane_awaits_input`（同檔 :596）／`ClaudeCapture::awaits_input`（`capture/claude.rs:20`） | 最後 12 列有一列只剩 `❯` | 空框成立；但**提問面板、`/model`／`/effort`／`/hud` 選單開著時框也是空的 `❯`**，而且第一回合後空框有灰字佔位（純文字讀法會當成有字） | 可沿用，但要先排除 §12 的「選單開著」，並用帶樣式的讀法去掉 242 色的佔位字 |
| `composer_top`／`composer_visible`（`capture/claude.rs:177`） | `❯` 之後只剩空白、規則線、狀態列 | 一般情況成立；`/` 補完清單、輸入框下方的選單、權限確認框（沒有 `❯`）不成立 | muse 版要認「`❯` 列＋下緣規則線＋一列狀態列」，其餘視為選單 |
| `is_activity_shape`（`capture/mod.rs:28`） | `<Verb>… (3s · …)`，要有 `…` | `◇ Thinking (5s · esc to interrupt)`，沒有 `…` | **不會命中**，要新規則 |
| `is_codex_working_line`（`lifecycle/poller.rs:2119`） | `•`／`◦` 開頭、` • ` 分隔、`… to interrupt` | 字頭 `◇◈◆`、分隔 ` · ` | **不會命中**；形狀相近，可照它寫 muse 版 |
| `is_spinner_glyph`（`capture/claude.rs:169`） | 字頭集合 | `◇◈◆` 不在集合裡，而且 `◆` 也是回覆字頭 | 不要把 `◇◈◆` 加進共用集合；muse 另判 |
| `ClaudeCapture::extract_reply` | 回覆字頭 `⏺ `／`● ` | 回覆字頭 `◆ `，工具列也是 `◆ ` | 新寫；備援擷取要濾掉 `◆ Ran `、`◆ Wrote `、`◆ Worked for `、`◆ Context compacted`、`◆ Queued input`、`◆ Interrupted` |
| `is_done_row` | `✻ Crunched for 9s` | `◆ Worked for 1m 01s · 4:14 PM · 11/Dec`，只有長回合才有 | 可當正面證據，缺席不代表沒完成 |
| `codex_live::picker_open`／`model_menu_open`（`codex_live.rs:547`） | 選單在最後一個輸入框列之後、落在畫面尾端 | `/model`／`/effort`／`/hud` 同樣在輸入框之後；提問面板在輸入框**之前**；權限框**取代**輸入框 | 同一個原則可用，字樣見 §12 |
| `BoxState`（`composer_parse::box_state`） | claude：`❯` 列到下一條規則線之間有沒有字 | 同樣是兩條規則線夾一個框 | claude 分支可沿用，加上 242 色佔位字的排除（類似 agy 的 `is_agy_placeholder`） |
| 狀態列判讀（`is_status_chrome` 的 `% left`） | claude 狀態列寫「剩餘」 | muse 寫「已用」，而且預設不顯示 | 另寫解析，方向相反 |

## 12. muse 判讀規則草案

以下都以去掉 ANSI 的可見畫面為準，除非註明要帶樣式。「框」指畫面最後一個「整列 `─`／`❯` 列…／整列 `─`」區塊。

**R1 輸入框定位**：由下往上找最後一條整列 `─`（下緣），其下只允許一列狀態列或選單內容；再往上找到上緣規則線，中間第一列以 `❯` 開頭（第 0 欄）。找不到 `❯` 列＝框不可用（權限確認、信任、登入畫面，或選單蓋住）。

**R2 框內容**（要帶樣式）：`❯ ` 之後的字，去掉前景色 `38;5;242` 的整段佔位字；續行是縮排兩格的列。以 `/` 開頭且框內第二列起是 `  /<名稱>  <說明>` 的列＝補完清單，不算草稿內容。空＝`BoxEmpty`。

**R3 忙碌**（任一成立）：
- 框上緣以上、往上最多 8 列內，有一列符合 `^[◇◈◆] .+ \((\d+m )?\d+s · esc to interrupt\)$`（`Thinking`／`Calling tools`／`Double checking`／`Running command … — running`）。
- 同範圍內有 `^[◇◈◆] Compacting context \((\d+m )?\d+s\)$`。
- 同範圍內有 `^[◇◈◆] .+ — running \((\d+m )?\d+s\)$`（等使用者回答；同時算 R4 的 blocked）。

只認「緊鄰框上方」的區域，避免對話裡引用到的同樣字串誤判（比照 `model_menu_open` 的教訓）。`Double checking` 算忙碌：這時回覆已在畫面上，但回合還沒結束。

**R4 等使用者（blocked）**：
- 權限確認：框的位置（兩條規則線之間）沒有 `❯` 列，而且有 `Would you like to run the following command?` 與 `Change approval defaults in /permissions`；選項列是 `^[⟩ ] \d+\. .+ \((y|p|esc)\)$`。
- 提問：框上方有 `Enter to select · ↑/↓ to move`（單題頁）或 `Review answers before submit ·`（確認頁），且上方有 `Request user input … — running (`。
- 啟動攔路：`Do you trust this workspace?`＋`Use Up/Down or 1/2, then Enter. Esc quits.`；`Log in with browser · Enter to choose`＋`↓↑ to select · Esc to quit`。

**R5 選單開著（不可送字）**：下緣規則線之後的列含 `esc go back` 或 `esc close`，並以 `Choose model`、`Effort  |  `、`HUD` 之一開頭。此時送進去的文字會變成過濾字或選擇；要先 `Esc`（一次即可關閉）再重讀確認。`/` 補完清單開著（R2）時 `Esc` 只關清單不清字，要另外清框。

**R6 閒置**：R1 找得到框、R3／R4／R5 都不成立。`pane_awaits_input` 等價條件＝R6 且框為 `BoxEmpty`。

**R7 回合結束的正面證據**（備援用，主訊號應該是 hooks）：活動列消失（R3 由真轉假）且最後一個回音列（`❯ ` 開頭、整列底色 `48;5;237`）之後有 `◆ ` 開頭的回覆；或出現 `◆ Worked for … ·`；`◆ Interrupted ·`＝被中斷。

**R8 回覆擷取**（備援）：最後一個回音列之後、框上緣之前，取最後一段連續的 `◆ <內容>` 與其兩格縮排續行；濾掉以 `◆ Ran `、`◆ Wrote `、`◆ Worked for `、`◆ Context compacted`、`◆ Queued input`、`◆ Interrupted` 開頭的列、縮排的工具列（`  Read a.txt`）、`└` 開頭的提示列、以及活動列（R3）。

**R9 狀態列解析**：下緣規則線後的第一列，去掉右側 3 個以上連續空白之後的暫時訊息（§4.2），再以 ` · ` 切欄：第 1 欄＝模型；第 2 欄若是 `none|minimal|low|medium|high|xhigh|max|ultra` ＝強度；`ctx (\d+)%`＝context **已用**（`ctx —`＝未知）；`5h (\d+)%`、`week (\d+)%`＝額度**已用**；`tokens ([\d,]+)`；`session ([0-9a-f-]{36})`；`git <分支>`（可能被截成 `…`）；`Auto-review`／`Launch overrides`＝權限模式。欄位預設多半關閉，daemon 啟動時要帶 `-c tui.hud.context=true -c tui.hud.quota=true -c tui.hud.session_id=true`（視需要加 `tokens`）。窄 pane 時欄位會被截斷或整欄省略，讀不到就當未知，不要當 0。

**R10 送出**：`send_text` → 等 ≥300 ms → `Enter` → 重讀：框 `BoxEmpty` 且出現新的回音列或 R3 成立＝送達；框仍有字＝再按一次 `Enter`。送之前必須是 R6＋`BoxEmpty`（R5 選單或殘留的 `/` 會吃掉輸入）。回合中送＝進佇列（`◆ Queued input · ↑ to edit · esc to send now`），不要接著按 `Esc`（會中斷目前工具）。

**R11 切模型／強度**：先確認 R6＋`BoxEmpty`，送 `/model`＋Enter，等 `Choose model` 出現，以 `↑`／`↓` 移到目標列（游標 `⟩`），Enter；結果以狀態列第 1／2 欄驗證（選同一個模型不會有任何確認列）。選不同模型後的後續畫面要補測。啟動時直接帶 `--model`／`--reasoning-effort` 比事後切穩定。

## 12a. 已實作的部分（分支 `feat/muse-tui`）

`crates/am-base/src/capture/muse.rs`，fixture 是本報告的實錄畫面（`crates/am-lifecycle/src/lifecycle/fixtures/muse-1.4.28-*`，23 個）：

| 函式 | 對應規則 | 說明 |
|---|---|---|
| `is_working_line`／`still_busy` | R3 | 只看框上方第一列頂格的內容列；已接進 `poller::pane_still_busy`（所以 `is_screen_busy` 也認得） |
| `blocked` → `Trust`／`Login`／`Question`／`Approval`／`Menu` | R4、R5 | 以位置定錨（面板在框上、選單在框下、確認框取代輸入框），對話裡引用到同樣字串不算 |
| `box_state` | R1、R2 | 任何 `blocked` 畫面＝`Unready`；灰字佔位與參數提示不算草稿（要帶樣式的讀法，純文字一律 `NonEmpty`） |
| `awaits_input` | R6 | 空的 `❯` 而且沒有攔路畫面；回合中也成立，要搭配 `still_busy` |

`composer_parse` 的共用入口已認得 `"muse"`：`prompt_echo_prefix`、`pane_awaits_input`、`box_state`／`box_state_within`、`composer_text*`、`plain_without_hints`。

派送與啟動（R9 的前提、R10）：
- `delivery::submit_gap("muse")`＝300 ms：字進框確認後、按送出鍵前等這段（`type_text` 結尾）。muse 一律走 daemon 自己打字的路徑，不走 herdr `agent.prompt`；送達證據是回音列（`Proof::EchoRow`）。
- `agent_prompt_dialog_reason("muse")`：登入＝`needs_login`、框下選單＝`picker_open`、信任／提問／權限確認＝`dialog_open`。
- `setup::muse_hud_args()`：啟動帶 `-c tui.hud.context=true -c tui.hud.quota=true -c tui.hud.session_id=true`，接在 `injected_args` 的權限旗標之後。

沒驗證：herdr `agent.prompt` 對 muse 的送字與 Enter 間隔（daemon 不讓非認領的 pane 走這條路，無法實測），所以才固定走打字路徑；整條派送也還沒有對真的 muse bot 跑過端對端。

還沒做：R7／R8（回合結束證據、回覆擷取）、R9（狀態列解析）、R10／R11（送出與切模型的流程）要等 `feat/muse-kind` 的 kind 與 lifecycle 落地後接；`blocked` 目前只有判讀，沒有接到啟動流程（自動過信任畫面）與 `agent_status`。

## 13. 給後續階段的提醒

- herdr 原生狀態的對應見 `muse-cli-probe.md` §8：信任提示＝`blocked`、忙碌＝`working`、閒置＝`done`→`idle`、提問＝`blocked`。
- shell pane 直接跑 `muse` 會被 herdr 認成 agent：daemon 一律用 `herdr agent start --kind muse`；另外可以評估直接採用 herdr 原生的 `agent_status` 當備援訊號（本次只看到 `idle`，busy／blocked 的對應沒能驗證，因為 agent pane 不給送鍵）。
- 這台預設沙箱不可用：daemon 啟動參數若不帶 `--disable-sandbox`（或 `--yolo`），所有 shell 工具都會失敗。
- 權限模式預設 `Auto-review` 幾乎不問；要完全不問用 `--yolo`（同時關沙箱、信任工作目錄、開啟非同步提問）。
- `--trust-workspace` 要帶，否則新目錄第一次啟動會卡在信任畫面。
- 額度與 context 百分比方向（已用）跟 claude 狀態列（剩餘）相反，轉給前端前要統一。
