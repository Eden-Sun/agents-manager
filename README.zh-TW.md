# AG Man：用手機指揮你所有的 coding agent

[English](README.md) | 繁體中文 | [简体中文](README.zh-CN.md) | [日本語](README.ja.md)

**AG Man 是架在你自己電腦上的網頁，把 Claude Code、Codex 等 coding agent 變成一個個聊天室，任何裝置打開就能用。**

```mermaid
flowchart TD
  P["你的手機"] --> AG["AG Man<br/>一個網頁，跑在你的機器上"]
  D["你的電腦"] --> AG
  AG --> A["Claude Code bot<br/>帳號 A<br/>你的機器"]
  AG --> B["Claude Code bot<br/>帳號 B<br/>你的機器"]
  AG --> C["Codex bot<br/>帳號 C<br/>另一台機器（SSH）"]
```

<table>
  <tr>
    <td width="76%"><img src="docs/screenshots/readme/zh-TW/desktop-light.png" alt="桌機畫面：左側專案與 bot 列表、中間對話區、頂部額度列、右側 outbox" /></td>
    <td width="24%"><img src="docs/screenshots/readme/zh-TW/mobile-light.png" alt="手機畫面：同步對話、額度晶片、bot 切換與綠色通話鈕" /></td>
  </tr>
</table>

> 截圖使用內建假資料後端（`VITE_MOCK=1`）；帳號、bot 與訊息皆為示範資料。

## 為什麼要用 AG Man

你讓幾個 agent 同時開工，然後離開座位。一個做完了，一個有問題要問你，另一個卡住了。一小時後你回到電腦前，找出對應的終端視窗，才發現這些事。

每個終端跑的是一家廠商的 CLI、一個登入，想讓 Claude 和 Codex 合作同一件事，除非自己想辦法串起來，不然就得在視窗之間複製貼上。帳號一多，還得自己記哪個還有額度。

```mermaid
flowchart TD
  subgraph BF["以前：坐在電腦前"]
    Y1["你，在電腦前"] --> T1["終端 1<br/>Claude Code"]
    Y1 --> T2["終端 2<br/>Claude Code"]
    Y1 --> T3["終端 3<br/>Codex"]
  end
  subgraph AF["用 AG Man：人在哪都行"]
    Y2["你，拿著手機"] --> W["AG Man"]
    W --> B1["Claude Code"]
    W --> B2["Claude Code"]
    W --> B3["Codex"]
  end
  T2 ~~~ Y2
```

### 1. 用手機控制所有 agent

打開一個網頁，就看得到你在 AG Man 裡的所有 agent，不管跑在哪台已連線的機器上：哪個在做事、哪個做完、哪個在等你。可以交代下一件事、點選答案，或叫停做錯的 agent。你離開電腦，它們仍然繼續工作。

- bot 需要你時，或你標星號的主力 bot 做完你交代的事時，手機會收到推播。推播會寫明是哪個 bot、哪個專案，點一下就進到那個對話。
- 可以打字或用語音輸入（語音輸入需要 OpenAI 或 Gemini 的 API key），也可以打電話給 Claude bot，邊讓它做事邊聊（[需要的條件](#call-requirements)）。

手機經由你自己的區網或 Tailscale 連到電腦。請先開啟「環境設定 → 主機 → 允許其他裝置連線」，並看一下[安全說明](#security)：連線不需要密碼。這個開關給的是 `http` 網址；推播和麥克風需要 HTTPS，例如在前面加一層 `tailscale serve`，iPhone 還要先把網頁加入主畫面。

### 2. 不用盯著終端機

每個 agent 就是一個聊天室，像通訊軟體裡的聯絡人：打字、附檔案就好。問題，以及 CLI 仍會要求的確認，都會變成可以點的卡片，回覆是排版好的文字，可以引用。新增專案和 agent、登入、換模型，也都在同一個網頁。底下跑的仍是原本的 CLI，想看終端畫面，點一下就有。

以前在終端機裡的麻煩，在 AG Man 怎麼做：

| 在終端機裡 | 在 AG Man 裡 |
|---|---|
| 長文字、多行文字不好打，手機上更難 | 就是一般的輸入框，用手機鍵盤打，或用講的。草稿會存起來，換一台裝置接著打 |
| 先排好的訊息只在那個視窗裡 | 它還在做時，最多先排三則訊息，哪台裝置都看得到 |
| 能不能貼圖片，要看你的終端機程式 | 直接貼上或附加圖片和檔案 |
| agent 做的檔案躺在那台機器的資料夾裡 | 它做給你的檔案會在對話旁邊放一小時，可以預覽網頁、PDF 和圖片，或下載 |
| 想講前面哪一段，得自己重打一次 | 回覆某一則訊息，或引用其中一段 |
| 好主意和沒做完的事，一捲動就不見了 | 在訊息上按「追蹤」，留在追蹤清單裡 |
| 要回到前面某一步，得用快捷鍵或指令再從選單挑（Claude Code 還能一起還原檔案） | 在你之前的訊息上按「倒回這裡」（Claude Code 和 Antigravity；檔案不會跟著還原） |
| 要用方向鍵和數字鍵回答問題 | 點一下答案 |
| 得一個一個視窗看誰做完了 | 一張清單列出所有 agent，附未讀標記，標星號的做完時手機會通知你 |
| 要找上星期講過的話，得先知道在哪個工作階段 | 一次搜尋所有 bot，看哪些對話提到那個詞 |
| 關掉視窗，工作就停住，要自己再接續 | 關掉網頁沒關係，agent 繼續跑，回來時對話都還在 |
| 要記得用哪個快捷鍵才能停下它 | 按「中斷」 |

安裝 AG Man 時可能還是要用終端機，偶爾重新登入時也是。

### 3. 不同帳號、不同模型的 agent 可以互相交辦

你可以請 Claude Code 規劃修改方式，交給 Codex 寫，再請你另一個帳號的 Claude 審查。它們直接把工作交給對方，結果會回到各自的聊天室，不必由你複製貼上。也可以把專案切到專家模式，指定一個管理者 bot，由它自己派工、請教顧問。

```mermaid
sequenceDiagram
  participant M as 管理者 bot<br/>Claude Code<br/>帳號 A
  participant E as 執行者 bot<br/>Codex<br/>帳號 C
  participant V as 顧問 bot<br/>Claude Code<br/>帳號 B
  M->>E: 1. 做登入頁
  E-->>M: 2. 結果
  M->>V: 3. 這樣安全嗎？
  V-->>M: 4. 建議
```

- **模型和訂閱自由混搭。** 每個 agent（這裡叫 **bot**）都有自己的 CLI、帳號、模型和思考強度，由你選，之後也能改（有些改動會重啟 bot）。每個帳號各自登入。
- **請求與結果。** AG Man 負責送達請求，對方在忙就先排隊，再把答案送回來。雙方說了什麼你都看得到。
- **哪些 bot 可以。** Claude Code、Codex、Antigravity、Muse Code 的 bot 都能發問和回答。Grok bot 可以回答；由 Grok bot 發問的做法相同，但還沒有實際用過。Claude 和 OpenAI 的 API bot 以顧問身分回答。
- **幫手。** 在專家模式以外，bot 也可以自己開一個幫手，用別種 CLI 或別的帳號，做完會收到通知。

誰可以找誰，由專案的模式決定。bot 互相交辦需要 Linux、macOS 或 WSL2，Windows 原生版還做不到。

<a id="主要功能"></a>

## 因此還能做到的事

**讓 bot 組隊**
- **專家模式**：指定一個管理者 bot 負責專案，由它把工作派給執行者、請教顧問，也能代你回答執行者的選擇題。它還能從 Codex 或 Claude 成員分岔（fork）出新成員，沿用原本的脈絡。
- **群集**：把規格相同的執行者編成一組，工作會交給有空而且還有額度的那一個。
- **工作模式**：開啟後，你工作時會讓專家模式專案裡閒置的顧問保持暖機；兩小時沒有你的訊息就自動關閉。
- bot 開的幫手會列在側欄裡它的下方。另外可以選配一個總管 bot 巡視全部。

**帳號與額度**
- 一條額度列顯示每個帳號的訂閱額度和重置時間，以及 Anthropic、OpenAI、Gemini 的 API 餘額（可能是估算值）。
- 在「身份」頁新增並登入各自獨立的帳號。
- Antigravity 的 Claude／GPT 額度獨立成一條。週額度重置後會自動確認並開新窗口（可按身份關閉）。Codex 公布重置時間時會顯示倒數。

**聊天**
- 一回合還在跑時，最多可以先排三則訊息。可以從 Claude Code、Codex 或 Grok bot 分岔（fork）出新的 bot，接著原本的脈絡做。Antigravity bot 要由 AG Man 啟動才能倒回。
- 語音輸入可以選語言（OpenAI 或 Gemini API，可互為備援），回覆也能翻成繁體中文（Claude、OpenAI 或 Gemini API）。
- Codex 收在「f2 to view」後面的警告，會直接顯示在對話裡。

**語音**
- **通話**：透過 Claude Code 自己的 `/voice call` 跟 Claude bot 說話（[需要的條件](#call-requirements)）。
- **會議**：bot 可以加入語音會議，目前只支援一家網頁會議服務，Google Meet、Zoom、Microsoft Teams 都不能用（[需要的條件](#meeting-requirements)）。

**檔案與預覽**
- 每個 bot 有自己的 **Outbox**，放它做給你的檔案，可以預覽網頁，圖片直接顯示在對話裡。**檔案暫存**把檔案留在你的瀏覽器裡 30 分鐘，可以附到給任何 bot 的訊息。
- 在對話旁邊看 bot 的本機 dev server。桌機還能用手機或 iPad 尺寸預覽 AG Man 本身，並叫出模擬螢幕鍵盤。
- 在手機上雙擊畫面可以截圖，裁切、畫框後放進檔案暫存。
- **分享連結**：讓團隊成員從獨立入口使用受限或受信任的 bot。

**機器與維護**
- 透過 SSH 在其他 Linux 和 Mac 機器上跑 bot，側欄看得到每台機器的記憶體和 CPU 用量。
- 排程工作：單次、固定間隔、每日（可一天多次）或每週，並保留執行紀錄。每日和每週排程可以略過台灣國定假日。
- 閒置的 bot 會休眠，恢復時脈絡還在。主力的 Claude、Codex、Antigravity bot 會保溫，context 變大時自動壓縮，到 30 萬 token 會提示。
- 一鍵更新 herdr 和各家 agent CLI。AG Man 換上新版後，網頁會先列出更新內容，再由你重新載入。從原始碼安裝並自動更新時，有人在用手機或通話中會先等。
- 排程結果和額度用完也會推播；你正在看畫面時不會響。
- 內建防護會擋下範圍太廣的 `pkill`／`killall`，避免誤殺其他 agent。

網頁支援桌機、iPad（直式與橫式，支援 Apple Pencil 懸停預覽）和手機，介面有中文和英文（「環境設定 → 顯示」）。完整行為與限制見 [`docs/SPEC.md`](docs/SPEC.md)。

## 和其他工具比較

截至 2027-01，依各專案的公開文件整理，沒有實際安裝或測試。「文件未提」是指在它的文件裡找不到，不代表做不到。這些產品更新很快，請以各自的網站為準。

|  | **AG Man** | [Orca](https://github.com/stablyai/orca) | [CLI Agent Orchestrator](https://github.com/awslabs/cli-agent-orchestrator) | [Sozoro](https://github.com/K9i-0/sozoro)（原 CC Pocket） | [Claude Code Remote Control](https://code.claude.com/docs/en/remote-control) | [Happy](https://github.com/slopus/happy) |
|---|---|---|---|---|---|---|
| **手機** | 網頁，沒有原生 app | iOS、Android app（beta）、網頁 | 網頁，含手機版面 | iOS、Android app | iOS、Android app、網頁 | iOS、Android app、網頁 |
| **平常要用終端機** | 不用 | 不用 | 啟動伺服器時要 | 裝好後不用 | 啟動時要，或改用桌面程式 | 不用 |
| **能用的 agent** | Claude Code、Codex、Grok、Antigravity†、Muse Code†；Anthropic、OpenAI API | 任何 CLI agent | 列出 14 種，含 Claude Code、Codex | Codex、Claude、Antigravity；Copilot（實驗） | 只有 Claude Code | Claude、Codex、Grok；其他為 beta |
| **同一家的多個帳號並用** | 可以，每個 bot 各用一個† | 部分：Codex 終端機 | 文件未提 | 文件未提 | 部分：每個帳號一個資料夾，要自己設定 | 可以，還有帳號池 |
| **每個 agent 自選模型與強度** | 可以，依各 CLI 支援 | 可以，限主要 agent | 可以；部分 CLI 可設強度 | 可以 | 可以，限 Claude 模型 | 可以 |
| **agent 互相派工並收回結果** | 可以，跨廠商、跨帳號† | 可以，跨廠商；各自指定帳號文件未提 | 可以，跨廠商；帳號文件未提 | 可以，跨廠商；帳號文件未提 | 部分：Claude 對話之間 | 可以，跨廠商；可指定帳號 |
| **角色** | 管理者、執行者、顧問、專家† | 部分：協調者與工作者、有用途的 bot | 主管與工作者，可限制工具 | 部分：有角色的 bot 與工作者 | 部分：子代理；團隊為實驗功能 | 部分：各有職責的 bot |
| **額度顯示** | 所有帳號在同一列† | 有，支援多家 | 文件未提 | 有 | 部分：目前登入的帳號 | 個人版文件未提 |
| **依額度挑選** | 部分：自動挑人†會跳過用完的帳號；執行中的 bot 不換帳號 | 部分：可選擇到上限時切換 | 文件未提 | 部分：靠自己寫的規則 | 文件未提 | 部分：帳號用完時帳號池換下一個 |
| **其他機器** | SSH（Linux、macOS）† | SSH、Orca 伺服器、雲端 VM | 遠端伺服器、多機 | 每台機器一個橋接程式 | 任何正在執行它的機器 | 遠端伺服器、runner |
| **語音** | 語音輸入；打電話給 Claude bot†；一家網頁會議服務† | 部分：語音輸入 | 文件未提 | 部分：語音輸入；與 Codex bot 通話（實驗） | 部分：終端機裡的語音輸入；桌面程式與雲端對話可通話 | 手機 app 的語音助理（免費分鐘數有限） |
| **手機通知** | 有，網頁推播 | 有 | 部分：透過外掛 | 有 | 有 | 有 |
| **連線方式** | 自己的網路或 Tailscale，沒有中繼 | 你的機器；可選用中繼 | 自架 | 自架，沒有中繼 | 經過 Anthropic | 加密中繼或直連 |
| **授權** | MIT | MIT | Apache-2.0 | MIT | 專有 | MIT |

† 在原生 Windows 上受限或不能用，見 [Windows](#windows)。

**別人做得比較多的地方。** AG Man 沒有原生手機 app，也沒有內建中繼，人在外面要靠 Tailscale 這類工具連線。它沒有程式碼編輯器、diff 檢視或 worktree 管理；Orca 和 Sozoro 有 diff 審查與 worktree。Orca 和 CLI Agent Orchestrator 支援的 agent 更多。執行中的 bot 額度用完時，不會自動換到別的帳號。開放其他裝置連線後，連得到 AG Man 的裝置不需密碼就有完整控制權。

### AG Man 和 herdr

AG Man 建在 [herdr](https://herdr.dev) 上，一定要有它。herdr 讓 agent 在終端裡持續執行，並讓程式能控制它們；AG Man 把這些變成聊天軟體，加上帳號、額度、角色，以及會送回來的結果。

| herdr 提供的 | 留給你自己處理的 | AG Man 加上的 |
|---|---|---|
| 斷線後仍繼續執行的終端 | 要在終端裡讀和打字 | 每個 agent 一個聊天室，答案用點的 |
| 透過 SSH app 在手機上使用 | 沒有手機 app 或網頁 | 手機、平板、桌機共用的網頁，加上推播 |
| 顯示哪些 agent 在做事、卡住或完成，並有桌面通知 | 沒有誰問了什麼的紀錄 | 排隊訊息、歷史紀錄、送達確認 |
| 啟動、送話、等待、讀取 agent 的指令 | 交接流程由你或 agent 自己組 | 請求的結果會送回發問的一方，可跨廠商、跨帳號 |
| agent 可以取名 | 文件沒有提到角色 | 專家模式與群集 |
| 可帶任何 CLI 參數啟動 agent | 文件沒有提到帳號、模型、額度畫面 | 每個 bot 各自的帳號、模型、強度，以及所有帳號的額度列 |
| 重啟後恢復支援的 agent 工作階段 | 文件沒有提到排程 | 排程與執行紀錄；閒置的 bot 會休眠、再接續 |
| 一個終端視窗連多台 SSH 機器 | 沒有跨機器的網頁畫面 | 其他機器上的專案也在同一個網頁 |
| 外掛與 socket API | 文件沒有提到語音 | 語音輸入、打電話給 Claude bot、分享連結、檔案交換 |

資料來源：[Orca docs](https://github.com/stablyai/orca/tree/main/docs/site/content/docs), [CLI Agent Orchestrator docs](https://github.com/awslabs/cli-agent-orchestrator/tree/main/docs), [Sozoro docs](https://github.com/K9i-0/sozoro/tree/main/docs), [Claude Code docs](https://code.claude.com/docs/en/remote-control), [Happy docs](https://github.com/slopus/slopus.github.io/tree/main/content/desktop), [herdr docs](https://herdr.dev/docs/how-to-work/)。

## 使用範例

**人在外面，工作照樣往前。** bot 停下來問能不能改資料庫，你的手機收到通知。點開、看問題、選答案，它就繼續做。

**請另一家公司的模型檢查。** 專案裡有一個 Claude bot，和一個執行中、叫 `reviewer` 的 Codex bot。你對 Claude bot 說：

> 把登入頁做完，然後請 `reviewer` 檢查，再修正它找到的問題。

Claude bot 會用下面的指令送出請求。答案會回到它的對話裡，它再接著做。

```bash
herdr agent prompt reviewer --expect-result "檢查這個分支上登入頁的改動"
```

**一個專案用兩份訂閱。** 新增兩個 Claude bot，各選一個帳號。額度列會同時顯示兩個帳號，下一件工作就交給剩得比較多的那個。

## 運作方式

AG Man 是一個輕量的本機 Go daemon（`agents-managerd-go`，原始碼在 `godaemon/`），內嵌網頁介面。CLI bot 跑在你的機器上，由 [herdr](https://herdr.dev) 管理它們的終端；API bot（Anthropic、OpenAI）用你的 API key 直接在 daemon 裡執行。AG Man 的資料存在你自己的機器上；你和 bot 送給雲端 AI 供應商的內容，供應商會收到。

AG Man 不是 IDE：不提供程式碼編輯器、diff 檢視或 git worktree 管理，這些交由 agent 依各 repo 慣例自行處理。

## 支援的 agent

**直接用你已經付費的訂閱。** Claude Code、Codex、Grok、Antigravity、Muse Code 的 bot 跑的是官方 CLI，用你自己的 Claude、ChatGPT、Grok、Antigravity 或 Muse 方案登入，不需要 API key。想改成用多少付多少，也可以用 API key：`muse-claude`、`claude-api`、`openai-api`。

| kind | 說明 | 使用 |
|---|---|---|
| `claude` | Anthropic Claude Code CLI | 你的 Claude 訂閱 |
| `codex` | OpenAI Codex CLI | 你的 ChatGPT 訂閱 |
| `grok` | xAI Grok CLI | 你的 Grok 訂閱 |
| `agy` | Google Antigravity CLI | 你的 Antigravity 訂閱 |
| `muse` | Meta Muse Code CLI | 你的 Muse 訂閱 |
| `muse-claude` | 透過 Claude Code CLI 執行 Meta API | Meta API key |
| `claude-api` | 直連 Anthropic API 使用 Claude 模型，不需安裝 CLI | Anthropic API key |
| `openai-api` | 直連 OpenAI API 使用 OpenAI 模型，不需安裝 CLI | OpenAI API key |

**API bot**（`claude-api`、`openai-api`）同樣在網頁上對話，費用由供應商依用量計算。它們也能在專案裡執行指令、編輯檔案：專案在 AG Man 這台機器上時，需要 Linux 和 `bwrap`（bubblewrap），在沙箱裡執行；在已連線的遠端主機上時，沒有沙箱，以你的 SSH 帳號的完整權限執行。使用方式：

- `openai-api`：把 key 存進「環境設定 → OpenAI API」顯示的金鑰檔，再啟用 API。每回合成本上限可不設。
- `claude-api`：在「環境設定 → Claude API」貼上 key 並啟用，再到 `config.toml` 的 `[claude_api.api_bot]` 設定 `enabled = true` 和每回合成本上限（`max_turn_cost_microusd`，必填）。
- 接著在專案裡新增這種 bot。

可用模型與 effort 等級來自各 CLI 或供應商，支援時可直接在網頁切換。每種 CLI 皆支援多帳號。

## 支援平台與需求

- **macOS（arm64）**、**Linux（x86_64、arm64）**與 **Windows 11 x64**（可原生執行，部分功能不支援；需要完整功能請用 WSL2）。
- **[herdr](https://herdr.dev)**——Homebrew 會自動安裝；若使用預編譯執行檔或從原始碼建置，請先從 [herdr.dev](https://herdr.dev) 安裝 `herdr`。
- **至少一個上表支援的 agent**：用訂閱登入的 CLI，或 API key。
- 從原始碼建置另需 Go 工具鏈（`go`）、[Bun](https://bun.sh) 與 Python 3。

設定頁會自動檢查各主機環境，缺少選用輔助工具（`rtk`、`zsh`、`jq`、`gh`）時主動提示。

## 快速開始

> **想先看介面、不裝 daemon 或 herdr：**
> ```bash
> git clone https://github.com/Eden-Sun/agents-manager.git
> cd agents-manager/web && bun install && VITE_MOCK=1 bun run dev
> ```

**要升級？** 用同一個資料目錄啟動 v0.6.1 即可。從 v0.6.0 升級時，資料庫不變。從 v0.5.0、v0.4.0、v0.3.3 或 v0.3.2 升級時，它會先備份資料庫，再從 schema 129（v0.5.0）、126（v0.4.0）、122（v0.3.3）或 118（v0.3.2）升到 133。舊版打不開升級後的資料庫，退版時要用這份備份。詳見 [v0.6.1 升級注意事項](https://github.com/Eden-Sun/agents-manager/blob/v0.6.1/docs/releases/v0.6.1.md)。

**方式一：Homebrew**（macOS 與 Linux，會自動安裝 `herdr`）

```bash
brew install eden-sun/tap/agents-manager
brew services start agents-manager    # 停止：brew services stop agents-manager
```

服務會於登入時自動啟動，但只看得到 Homebrew 的 `bin` 與 `~/.local/bin`；若你的 agent CLI 裝在其他位置，請改在 shell 執行 `agents-managerd serve`。

**方式二：預編譯執行檔**（已內嵌網頁介面；release 封存檔內含 `agents-managerd`、README、`LICENSE` 與 `THIRD_PARTY_NOTICES.md`，不含 `herdr`，請先從 [herdr.dev](https://herdr.dev) 安裝 `herdr` 並確認在 `PATH` 中）。Linux 執行檔需要 glibc 2.34 以上。從 [Releases](https://github.com/Eden-Sun/agents-manager/releases/latest) 下載最新版：

```bash
VERSION=v0.6.1          # 請改為 Releases 頁最新版號
ASSET=linux-x86_64      # 或 linux-arm64 / macos-arm64
curl -fLO "https://github.com/Eden-Sun/agents-manager/releases/download/$VERSION/agents-managerd-$VERSION-$ASSET.tar.gz"
tar -xzf "agents-managerd-$VERSION-$ASSET.tar.gz"
mkdir -p ~/.local/bin
install -m 755 "agents-managerd-$VERSION-$ASSET/agents-managerd" ~/.local/bin/
agents-managerd serve   # 請確認 ~/.local/bin 在 PATH 中
```

macOS 下載的執行檔首次執行可能需要 `xattr -d com.apple.quarantine ~/.local/bin/agents-managerd`。

**方式三：從原始碼建置**（需先安裝 `herdr`、Go、Bun 與 Python 3）

```bash
git clone https://github.com/Eden-Sun/agents-manager.git
cd agents-manager
bash scripts/ops/go-daemon-build.sh --build-web  # 建置網頁並內嵌至 Go daemon
./target/release/agents-managerd-go serve
```

啟動後開啟 **http://127.0.0.1:7788**（自動登入；新安裝預設僅監聽本機 `127.0.0.1`，要從手機或其他裝置連線請先到「環境設定 → 主機」開啟「允許其他裝置連線」並複製網址）。按 **新增 Project**、再按 **新增 Bot** 即可開始對話。

## Windows

**Go daemon 可直接在 Windows 11 x64 原生執行並提供網頁 UI。** 請搭配 Claude Code（2.1.139 以上，建議 2.1.295 以上）、Codex 或 Antigravity 使用。Grok 的 bot 也能啟動，但沒有擋下大範圍終止指令的守門。Muse Code 的 bot 無法在 Windows 原生啟動，請在 WSL2 裡跑。

1. 安裝 [Windows 版 herdr](https://herdr.dev/docs/windows-beta/) 0.9.5 以上版本：`winget install --id Herdr.Herdr -e`。
2. 安裝 Claude Code、Codex 或 Antigravity，然後開一個**新的** PowerShell 視窗，執行一次並登入。
3. 從 [Releases](https://github.com/Eden-Sun/agents-manager/releases) 下載 `agents-managerd-v0.6.1-windows-x64.zip`，解壓縮到會長期保留的資料夾，不要放在「下載」。
4. 雙擊 `agents-managerd.exe`。執行檔未簽章，SmartScreen 擋下時按「其他資訊 → 仍要執行」。瀏覽器會開啟 **http://127.0.0.1:7788**。

關閉主控台視窗就會停止 daemon。啟動時會列出缺少的 herdr／CLI 與安裝指令，缺少時仍會啟動。資料放在 `%APPDATA%\agents-manager`，只有你的 Windows 帳號能讀取。

沒有安裝程式、不會隨 Windows 自動啟動，也沒有一鍵更新。要更新時，關閉視窗，再換掉 `agents-managerd.exe`，然後重新啟動還在執行的 Antigravity bot。

Windows 另外還不支援：預覽、SSH 遠端主機、分享連結、打電話給 bot、語音會議，以及讀取 Claude 與 Antigravity 帳號的額度。Windows 上的 bot 沒有 `herdr` 和 `agm` 指令，所以不能開子 agent，也不能互相派工。可以從網頁登入額外的 Claude Code、Codex 和 Grok 帳號，但不支援獨立的 Antigravity 帳號。需要完整功能請在 WSL2 內照 Linux 快速開始安裝。

測試到什麼程度：每個版本打包前，都會在 CI 的 Windows 環境啟動一次，但沒有裝 herdr。另有一個流程測試 Claude Code 與 Codex 的訊息送達，並啟動一顆 Antigravity bot，都沒有用真的帳號。v0.6.1 沒有在實體 Windows 電腦上測過。全部限制與回報方式見 [Windows 說明](docs/README-windows.md)。

<a id="call-requirements"></a>

## 通話需要的條件

- 按下電話鈕就能開口說。AG Man 會在 bot 正在跑的對話裡啟動 Claude Code 自己的 `/voice call`，再接上你的麥克風與喇叭。bot 的對話脈絡、權限模式和手上的工作都不變。
- 支援跑 AG Man 的那台 Linux 主機上的 Claude bot，以及已連線的 Mac 主機（Apple 晶片、macOS 14.2 以上）。不支援遠端 Linux 主機、Mac 上的 AG Man 打給同一台的 bot、子 agent、分享出去的 bot，以及使用 API key 或自訂 API 位址的 bot。
- 在 Linux 上通話需要 glibc 2.17 以上，以及系統的 ALSA 函式庫與設定檔（`/usr/share/alsa`）。Mac 主機要安裝 BlackHole 2ch（先執行 `brew install --cask blackhole-2ch`，再執行 `sudo killall coreaudiod`），並允許麥克風與系統音訊錄製；通話期間，那台 Mac 的預設輸入會換成 BlackHole。
- 瀏覽器要用 HTTPS（或 `localhost`）開啟才能使用麥克風。通話用的是 bot 自己的 Claude 登入，帳號能不能通話由 Claude Code 決定。每台主機同時一通，最長 30 分鐘；權限確認仍要在畫面上按。
- 你和 Claude 說的話會以文字顯示在對話和通話列。bot 正在做事時，文字可能晚幾分鐘才出現。
- 頁面切到背景時通話保留最多 10 分鐘。接通時 AG Man 會播一句簡短的中文開場白（聲音由已連線的 Mac 產生，沒有時改播提示音）。

<a id="meeting-requirements"></a>

## 語音會議需要的條件

- 目前只支援 AG Man 適配過的那一家網頁會議服務，Google Meet、Zoom、Microsoft Teams 不能用。加入時 bot 會替自己同意會議頁面的錄音與逐字稿條款，請先問過會議裡的其他人。
- 先到「環境設定 → 語音與翻譯」選一個可以加入會議的專案，沒選之前不會出現這個功能。再從你自己的行事曆腳本送來的清單挑一場。預設是加入並聆聽、點名才發言，也可以靜音加入。沒播出的回答會標出來，最新一句可以請它再說一次。
- 另需能接電話的 bot、AG Man 主機上的 Chrome for Testing（`agent-browser install`）、開放訪客的會議，以及一台已連線的 Mac 產生報名字和請它重說的聲音。一次一場；會議裡所有人說的話 bot 都聽得到。

<a id="security"></a>

## 資料與安全

- 在網頁上建立的 bot 執行指令前不會先徵求許可。請只用在你能接受這點的專案和機器上。
- 設定與歷史紀錄存於 `~/.config/agents-manager/`（可用 `AM_DATA_DIR` 覆寫），遠端專案的對話紀錄也存在這裡；遠端專案的工作檔案留在各自的主機。
- 該目錄內的 `ui-token` 擁有完整網頁權限，請妥善保管。
- 新安裝只監聽 `127.0.0.1`。要讓手機經區網或 Tailscale 連線，到「環境設定 → 主機」開啟「允許其他裝置連線」，再複製網址。**連得到的裝置不需密碼就有完整管理權限。** 開關立即生效。既有直接執行的 Linux／macOS 安裝升級後維持外部連線。
- 付費第三方功能（Claude、OpenAI、Gemini 與 Meta API、訊息翻譯）與分享入口預設全部關閉，需手動啟用。
- 網頁推播經由各瀏覽器廠商推播服務傳遞（內容加密，但推播服務可見發送時間與對象）。

## 開發

```bash
scripts/check.sh changed    # 只驗證相對於 origin/main 的改動
./target/release/agents-managerd-go serve  # daemon (:7788)；Vite (:5173) 另跑 (cd web && bun run dev)
```

詳見 [`docs/FRONTEND.md`](docs/FRONTEND.md)、[`docs/AGENT-VERIFY.md`](docs/AGENT-VERIFY.md) 與 [`docs/BUILD-CACHE.md`](docs/BUILD-CACHE.md)。

## 為什麼先用 Rust，後來改用 Go

AG Man 的 daemon 從 2026-09-05 的第一個 commit 起就用 Rust 寫。Rust 讓我們只需要一個內嵌網頁介面的執行檔，漏處理某種狀態的程式碼也過不了編譯。

專案長到約 45 萬行 Rust 之後，建置成了瓶頸。這個 repo 有許多 agent 同時開發，各用各的 worktree，每次建置都要花時間、記憶體和硬碟空間。大型 async 函式造成的堆疊溢位，也讓我們修了好幾次。

daemon 大部分時間都在等 socket、子行程和 SQLite，用不到 Rust 的執行速度。在同一台 16 核機器上，daemon 的完整建置從 Rust 的約 7 分鐘降到 Go 的約 30 秒，建置時的記憶體峰值從約 3.4 GB 降到 1 GB。Rust 的數字取自先前的紀錄，差距請當成概略值。

代價是 Go 編譯器能擋下的錯誤比較少。我們用 `go vet`、`staticcheck`、`exhaustive` 和競態測試補上一部分。

Go 版在 2026-12-07 動工，2026-12-12 接手正式環境，2026-12-21 隨 v0.4.0 發布。最後的 Rust 版保留在 [`rust-legacy`](https://github.com/Eden-Sun/agents-manager/tree/rust-legacy) 分支。

## 文件索引

| 文件 | 內容 |
|---|---|
| [`docs/SPEC.md`](docs/SPEC.md) | 完整行為規格：bot、hook、主機、額度、身份、專家模式、排程 |
| [`docs/API.md`](docs/API.md) | HTTP／WebSocket API |
| [`docs/HOOK.md`](docs/HOOK.md) | 各 CLI hook 回報機制 |
| [`docs/UI-DECISIONS.md`](docs/UI-DECISIONS.md) | 已定案的介面取捨 |
| [`docs/PACKAGING.md`](docs/PACKAGING.md) | 打包與安裝 daemon |
| [`docs/README-windows.md`](docs/README-windows.md) | Windows 11 x64 安裝教學、手機連線、更新方式、限制與排錯 |

## 授權

[MIT](LICENSE)
