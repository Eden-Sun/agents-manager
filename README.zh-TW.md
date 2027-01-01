# AG Man（agents-manager）

[English](README.md) | 繁體中文 | [简体中文](README.zh-CN.md) | [日本語](README.ja.md)

**每一顆 coding agent，都是一個聊天室——Claude Code、Codex、Grok、Antigravity、Meta Muse Code 與 API 顧問，全部收進同一個網頁，桌機、iPad、手機隨時打開就能用。**

不用在終端分頁間切換：每顆 agent 都是一個像通訊軟體的聊天室——傳訊息、收回覆、點確認卡片、引用一段原文，或直接用語音輸入，還能打電話給 Claude bot，邊做事邊聊。每顆 bot 都顯示執行中、完成或等你回應；需要你介入時，手機推播立刻通知。多顆 bot 還能互相協作分派工作，不用你介入也能繼續。

<table>
  <tr>
    <td width="76%"><img src="docs/screenshots/readme/zh-TW/desktop-light.png" alt="桌機畫面：左側專案與 bot 列表、中間對話區、頂部額度列、右側 outbox" /></td>
    <td width="24%"><img src="docs/screenshots/readme/zh-TW/mobile-light.png" alt="手機畫面：同步對話、額度晶片、bot 切換與綠色通話鈕" /></td>
  </tr>
</table>

> 截圖使用內建假資料後端（`VITE_MOCK=1`）；帳號、bot 與訊息皆為示範資料。

## 運作方式

AG Man 由一個輕量本機 Go daemon（`agents-managerd-go`，原始碼在 `godaemon/`）與內嵌網頁介面組成。你像在使用通訊軟體一樣跟每顆 agent 對話——訊息串、好點的確認與選擇卡片、引用回覆、語音轉文字，bot 完成或需要你時也會推播通知你。Claude Code、Codex、Grok、Antigravity 與 Meta Muse Code 以 CLI bot 形式跑在你的機器上；API 顧問（Anthropic、OpenAI）則用你的 API key 直接在 daemon 裡執行。AG Man 的資料存在你自己的機器上；你和 bot 送給雲端 AI 供應商的內容，供應商會收到。

AG Man 不是 IDE：不提供程式碼編輯器、diff 檢視或 git worktree 管理，這些交由 agent 依各 repo 慣例自行處理。

## 支援的 agent

| kind | 說明 |
|---|---|
| `claude` | Anthropic Claude Code CLI |
| `codex` | OpenAI Codex CLI |
| `grok` | xAI Grok CLI |
| `agy` | Google Antigravity CLI |
| `muse` | Meta Muse Code CLI |
| `muse-claude` | 透過 Claude Code CLI 執行 Meta API |
| `claude-api` | 直連 Anthropic API（不需 CLI；擔任顧問） |
| `openai-api` | 直連 OpenAI API（不需 CLI；擔任顧問） |

CLI bot 可執行指令與編輯檔案；API bot 專責問答與第二意見；每回合成本上限在 Claude API bot 必填，在 OpenAI bot 可不設。可用模型與 effort 等級來自各 CLI 或供應商，支援時可直接在網頁切換。每種 CLI 皆支援多帳號。

## 主要功能

**用手機或瀏覽器打電話給 Claude bot**
- 按下電話鈕就能開口說。AG Man 會在 bot 正在跑的對話裡啟動 Claude Code 自己的 `/voice call`，再接上你的麥克風與喇叭。bot 的對話脈絡、權限模式和手上的工作都不變。
- 支援跑 AG Man 的那台 Linux 主機上的 Claude bot，以及已連線的 Mac 主機（Apple 晶片、macOS 14.2 以上）。不支援遠端 Linux 主機、Mac 上的 AG Man 打給同一台的 bot、子 agent、分享出去的 bot，以及使用 API key 或自訂 API 位址的 bot。
- 在 Linux 上通話需要 glibc 2.17 以上，以及系統的 ALSA 函式庫與設定檔（`/usr/share/alsa`）。Mac 主機要安裝 BlackHole 2ch（先執行 `brew install --cask blackhole-2ch`，再執行 `sudo killall coreaudiod`），並允許麥克風與系統音訊錄製；通話期間，那台 Mac 的預設輸入會換成 BlackHole。
- 瀏覽器要用 HTTPS（或 `localhost`）開啟才能使用麥克風。通話用的是 bot 自己的 Claude 登入，帳號能不能通話由 Claude Code 決定。每台主機同時一通，最長 30 分鐘；權限確認仍要在畫面上按。
- 你和 Claude 說的話會以文字顯示在對話和通話列。bot 正在做事時，文字可能晚幾分鐘才出現。
- 頁面切到背景時通話保留最多 10 分鐘。接通時 AG Man 會播一句簡短的中文開場白（聲音由已連線的 Mac 產生，沒有時改播提示音）。

**讓 bot 進語音會議**
- 目前只支援 AG Man 適配過的那一家網頁會議服務，Google Meet、Zoom、Microsoft Teams 不能用。加入時 bot 會替自己同意會議頁面的錄音與逐字稿條款，請先問過會議裡的其他人。
- 先到「環境設定 → 語音與翻譯」選一個可以加入會議的專案，沒選之前不會出現這個功能。再從你自己的行事曆腳本送來的清單挑一場。預設是加入並聆聽、點名才發言，也可以靜音加入。沒播出的回答會標出來，最新一句可以請它再說一次。
- 另需能接電話的 bot、AG Man 主機上的 Chrome for Testing（`agent-browser install`）、開放訪客的會議，以及一台已連線的 Mac 產生報名字和請它重說的聲音。一次一場；會議裡所有人說的話 bot 都聽得到。

**像通訊軟體一樣跟 agent 聊天**
- 每個 CLI 工作階段都變成按專案分組的聊天室，狀態一目瞭然（執行中、完成、等你回應）。
- 回合執行中最多可排隊三則訊息；確認與多選題自動轉成可點擊卡片。
- 隨時中斷、倒回（rewind）、fork 接續脈絡，或一鍵切回原始終端分頁。
- 可把回覆中的一段引用到下一則訊息；倒回（rewind）也支援 AG Man 啟動的 Antigravity（agy）bot，只倒對話、不動檔案。
- 可用語音轉文字輸入訊息（OpenAI 或 Gemini API，可互為備援），並選擇語音輸入的語言；也可用 Claude、OpenAI 或 Gemini API 翻譯回覆。
- Codex 收在「f2 to view」後面的警告，會直接顯示在對話裡。

**任何裝置都掌握進度**
- 支援桌機、iPad（直／橫向，支援 Apple Pencil 懸停預覽）與手機，區網或 Tailscale 皆可連。
- 手機的輸入卡片平常只佔一行，留更多空間給對話；雙擊畫面可截圖，裁切、畫框後放進檔案暫存。
- 網頁推播（Web Push）通知回合完成、等待回答、排程結果與額度用完；你正在看畫面時自動靜音。
- 網頁推播會標示是哪一顆 bot 與哪個專案，點了直接開啟該 bot。
- 換上新版後，頁面會先列出更新內容，再由你重新載入。從原始碼安裝並自動更新時，有人在用手機或通話中會先等。

**讓多顆 bot 組隊協作**
- **團隊角色（專家模式）**：為專案指派管理者 bot，由它派工給執行者並諮詢顧問。
- 管理者可代專案執行者回答選擇題，讓工作沒有你介入也能繼續；也可以從 Codex 或 Claude 成員分岔（fork）出新成員，沿用原本的脈絡。
- **群集派工**：將同規格執行者組成群集，自動分配給閒置成員。
- **工作模式**：在專家模式的專案開啟後，你工作時閒置的顧問會保溫；兩小時沒有你的訊息就自動關閉。
- **子 agent 與總管**：子 agent 會縮排掛在父 bot 下，完成或卡住時自動回報；另可選配總管 bot 巡檢。
- 管理者可在輸入框上方看到自己派出、進行中的工作；專家也看得到自己派給執行者的工作。

**帳號、額度與餘額**
- 頂部單一額度列即時顯示各帳號的訂閱額度、重置倒數與 Anthropic、OpenAI 與 Gemini API 餘額（同一彈出視窗）；API 餘額可能是估算值。
- 在「身份（Identities）」頁新增與登入隔離帳號。
- Antigravity 的 Claude／GPT 額度獨立成一條；週額度重置後會自動確認並開新窗口（可在身份頁按身份關閉）。Codex 公布重置時間時會顯示倒數。

**自動化與主機健康**
- 專案排程（單次、間隔、每日、每週、多時段）並保留執行紀錄；每日與每週排程可略過台灣國定假日。
- 單鍵更新 herdr 與各 agent CLI。
- 閒置 bot 自動休眠並保留恢復脈絡；側欄即時顯示各主機記憶體與 CPU 使用率。
- 主力 Claude、Codex 與 Antigravity bot 閒置時會保溫，context 變大時自動壓縮；達 30 萬 token 會提示建議壓縮。
- 內建防護攔截廣域 `pkill`/`killall`，避免誤殺其他 agent。

**工作區加值工具**
- 對話旁直接預覽 bot 的本機 dev server；桌機還能用手機或 iPad 尺寸預覽 AG Man 本身，並叫出模擬螢幕鍵盤。
- 跨 bot **檔案暫存**與每顆 bot 的 **Outbox**，支援 `.html` 一鍵網頁預覽與產圖內嵌聊天。
- **分享連結**：透過獨立入口將受限或受信任的 bot 分享給團隊成員使用。

提供中英文介面（於「環境設定 → 顯示」切換）。完整行為與限制見 [`docs/SPEC.md`](docs/SPEC.md)。

## 支援平台與需求

- **macOS（arm64）**、**Linux（x86_64、arm64）**與 **Windows 11 x64**（可原生執行，部分功能不支援；需要完整功能請用 WSL2）。
- **[herdr](https://herdr.dev)**——Homebrew 會自動安裝；若使用預編譯執行檔或從原始碼建置，請先從 [herdr.dev](https://herdr.dev) 安裝 `herdr`。
- **至少一個上表支援的 agent CLI 或 API key**。
- 從原始碼建置另需 Go 工具鏈（`go`）、[Bun](https://bun.sh) 與 Python 3。

設定頁會自動檢查各主機環境，缺少選用輔助工具（`rtk`、`zsh`、`jq`、`gh`）時主動提示。

## 快速開始

> **想先看介面、不裝 daemon 或 herdr：**
> ```bash
> git clone https://github.com/Eden-Sun/agents-manager.git
> cd agents-manager/web && bun install && VITE_MOCK=1 bun run dev
> ```

**從 v0.5.0、v0.4.0、v0.3.3 或 v0.3.2 升級？** 用同一個資料目錄啟動 v0.6.0 即可。它會先備份資料庫，再從 schema 129（v0.5.0）、126（v0.4.0）、122（v0.3.3）或 118（v0.3.2）升到 133。舊版打不開升級後的資料庫，退版時要用這份備份。詳見 [v0.6.0 升級注意事項](https://github.com/Eden-Sun/agents-manager/blob/v0.6.0/docs/releases/v0.6.0.md)。

**方式一：Homebrew**（macOS 與 Linux，會自動安裝 `herdr`）

```bash
brew install eden-sun/tap/agents-manager
brew services start agents-manager    # 停止：brew services stop agents-manager
```

服務會於登入時自動啟動，但只看得到 Homebrew 的 `bin` 與 `~/.local/bin`；若你的 agent CLI 裝在其他位置，請改在 shell 執行 `agents-managerd serve`。

**方式二：預編譯執行檔**（已內嵌網頁介面；release 封存檔內含 `agents-managerd`、README、`LICENSE` 與 `THIRD_PARTY_NOTICES.md`，不含 `herdr`，請先從 [herdr.dev](https://herdr.dev) 安裝 `herdr` 並確認在 `PATH` 中）。Linux 執行檔需要 glibc 2.34 以上。從 [Releases](https://github.com/Eden-Sun/agents-manager/releases/latest) 下載最新版：

```bash
VERSION=v0.6.0          # 請改為 Releases 頁最新版號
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

**Go daemon 可直接在 Windows 11 x64 原生執行並提供網頁 UI。** v0.6.0 的 zip 內含未簽章的執行檔。CI 會在打包前跑冒煙測試，真機驗證有限。

1. 用 `winget install --id Herdr.Herdr -e` 安裝 [Windows 版 herdr](https://herdr.dev/docs/windows-beta/) 0.9.5 以上版本，並至少安裝一種 agent CLI。
2. 從 [Releases](https://github.com/Eden-Sun/agents-manager/releases) 下載 `agents-managerd-v0.6.0-windows-x64.zip` 並解壓縮。
3. 雙擊 `agents-managerd.exe`（SmartScreen 擋下時按「其他資訊 → 仍要執行」），瀏覽器會開啟 **http://127.0.0.1:7788**；關閉主控台視窗就會停止 daemon。啟動時會列出缺少的 herdr／CLI 與安裝指令，缺少時仍會啟動。資料放在 `%APPDATA%\agents-manager`，只有你的 Windows 帳號能讀取。

Windows 尚不支援：預覽、SSH 遠端主機、一鍵更新、分享資料夾、受管的子 agent、打電話給 bot、語音會議。需要完整功能請在 WSL2 內照 Linux 快速開始安裝。全部限制與回報方式見 [Windows 說明](docs/README-windows.md)。

## 資料與安全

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
