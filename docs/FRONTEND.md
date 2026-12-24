# 前端（`web/`）

Vite + React + TypeScript + Zustand + 自寫 CSS。API 契約以 [`API.md`](./API.md) 為準，UI 取捨見 [`UI-DECISIONS.md`](./UI-DECISIONS.md)。
前端只做 daemon 狀態的投影；程式碼是實作細節的權威，這份只記「讀程式看不出來」的約定。

## 執行與驗證

```bash
cd web
bun install
bunx vite                       # 5173，proxy 到真 daemon（127.0.0.1:7788）
VITE_MOCK=1 bunx vite           # 記憶體假 daemon，不需要 daemon 與 herdr
VITE_DAEMON=http://127.0.0.1:9999 bunx vite   # 指到別的 daemon

bun run typecheck               # 型別檢查（app 與 vite config），用 TypeScript 7 原生版；`typescript` 6 只留給 i18nScan.ts 的 JS API
bunx oxlint src
bun run build                   # typecheck && vite build → web/dist，release daemon 以 Go `embed` 內嵌（`godaemon/internal/webui`）
bun test                        # 單元測試（見下：走 bunfig.toml 的 preload）
```

- `bun test`（`scripts/check.sh web`／CI）經 `web/bunfig.toml` 的 preload 把 `node:test` 對到 `bun:test`：bun 1.3.14 內建的 node:test 墊片在一條 async 測試失敗後會讓之後每個檔都報 `test() inside another test()`（#426）。測試用到新的 node:test API 時要補進 `web/test/node-test-shim.ts`。
- 測試不要用固定毫秒等非同步結果（負載高就假紅，#426）：等條件成立——假 fetch 由測試手動放行、逾時由注入的 signal 手動 abort，只用 `setTimeout(r, 0)` 清一輪 macrotask。
- 同一 Bun process 內的 DOM 測試檔會依序取得 happy-dom lease，上一檔 teardown 完成並釋放後，下一檔才開始測試，避免共用的 global window 在 callback 執行時被拆除。teardown 會在 happy-dom 還存在時收束 2 秒內到期的 timeout callback 及其 Promise 後續；未清 interval 或短 timer 超過 2 秒仍未收束，會以測試名稱與排程堆疊讓當檔測試失敗。無論成功或失敗都會解除 DOM 並清掉剩餘 timer；較長 timeout（例如網路逾時與 Blob URL 清理）不阻塞 teardown，並在 teardown 前取消，避免 callback 跑進下一個測試檔。

- `vite.config.ts` 把 `/api`、`/hook` 轉 http、`/ws` 轉 ws，**`changeOrigin: true` 必要**（daemon 檢查 `Host`）；`server.host: true` 讓手機／LAN 連得到。proxy 把 Host／Origin 改成 daemon 自己的位址，所以不管用 IP、`.ts.net` 還是 `localhost` 連 5173，daemon 的 Host／Origin 檢查（含 `allow_lan` 的名稱白名單，API.md §0）都看到 loopback、不會 403；也因此 5173 自己才是擋 DNS rebinding 的那道：`server.allowedHosts`（`src/lib/devHosts.ts`，只放 IP／localhost／`agm`／`.ts.net`）擋一般 HTTP，proxy 的 WebSocket upgrade 不經過它，`/ws` 的 `bypass` 用同一份名單補上。`.env*`、`/@fs/` 越界、`../` 路徑 vite 預設就擋（fs.strict／fs.deny），ui-token 在 web 根目錄之外取不到。
- 有 AGM 的機器上 5173 由看門狗維護、只跟 `origin/main`（SPEC §18.1）；驗自己未提交的改動用自己的 port。
- UI 改動要看真畫面（一律 `agent-browser`，見 AGENTS.md），手機至少看 390px。

## 結構

```
web/src/
  api/        index.ts（對外的 API 門面）· types.ts（共用型別）· normalize.ts（共用的寬鬆解碼）· transport.ts（fetch + WS 重連）
              mock.ts（VITE_MOCK 假 daemon）· mentions.ts（@mention 規則，與 daemon 同一套）
              自成一組的 API 各自帶型別與解碼：preview.ts（`toPreview*`）· supervisor.ts · judge.ts · deploy.ts · changelog.ts
  store/      store.ts（單一 Zustand store：server state 鏡像 + UI state + WS 事件）· selectors.ts（唯讀 selector，store.ts 原樣 re-export，照舊從 `store/store` import）· routeSync.ts（網址 ↔ store）
              WS frame 一族一檔，匯出「frame data → 通知或 patch」的純函式，store.ts 的 switch 只留呼叫：noticeFrames.ts · prefsFrames.ts · botReadFrame.ts · herdrUpdate.ts · cliUpdate.ts …
              unread.ts · shelf*.ts · quotaHide.ts · queuedSend.ts 等（有 .test.ts 的是純函式）
  lib/        純函式：routes · tuiChoices（終端快照 → 選單）· choiceDraft／draftPreload（多分頁問卷草稿）
              agmQuote（轉述來源）· shortModel · updateBatch（與 daemon bulk_restart::plan 同規則）· runtimeDrift …
  i18n/en/    英文字典，一個區塊一個檔（見〈多語系〉）；工具在 lib/i18n/
  hooks/      useTerminalSnapshot · usePaneKeys（鍵名對照＋依序送鍵佇列）· useChoiceMenu · useDialogFocus · useComposerFocus · useMediaQuery …
  components/ 依畫面分：Sidebar／ChatPanel／ProjectSettingsPanel／BotSettingsPanel／QuotaStrip／UnreadChip／Blocked*／HostShellPanel／MemPopover …
              元件專屬 CSS 放同目錄（*.css），其餘在 styles.css
```

原則：**共用**的型別放 `types.ts`、共用的解碼放 `normalize.ts`——這一組後端改欄位名時只改 `normalize.ts`。
某支 API 自成一組時（`preview.ts`／`supervisor.ts`／`judge.ts`）型別與解碼跟著那個模組走，
store 與元件就直接 import 它（例：`store.ts` 的 `toPreviewEvent`、`fetchSupervisor`），改那幾支的欄位名要改的是那個檔。

## 讀程式看不出來的約定

- **螢幕保持亮著**：Screen Wake Lock 只在安全來源（HTTPS／localhost）存在；手機走 `https://<機器>.<tailnet>.ts.net:8443`（tailscale serve）才有。開關存 `am-keep-awake`，預設關，切回前景要重拿鎖；系統收回的 `release` 事件只清「目前握著的那顆」，舊鎖晚到不蓋掉新鎖（#1819）。key 與「這個瀏覽器／這個網址能不能用」（`wakeSupport()`：`ok`／`insecure`／`unsupported`）在 `lib/wakeLock.ts`，拿鎖與回前景重拿在 `hooks/useWakeLock.ts`，開關 UI 在 `components/KeepAwakeToggle.tsx`。
- **token**：啟動時打一次 `GET /api/session`，只存記憶體；不讀網址上的 `?token=`，`routeSync` 第一次 `replaceState` 時把它從網址拿掉。
  **GET 撞 401 會自己重拿一次 token 再送一次**（single-flight，2026-09-20 使用者：blocked 面板卡在「讀取終端失敗：missing or bad X-AM-Token」，
  只能重整）；重拿後仍 401 就照實丟。寫入請求（POST/PUT/PATCH/DELETE）、上傳與 `postBlob` 同樣只在**重拿到的 token 跟原本不同**時重送一次：token 被換掉時 401 是認證層在進處理函式之前擋下的，重送不會變成做兩次；token 沒變的 401（處理函式自己回的）照實丟，不重送。
  WS 連線前 token 是空的就先補一次再連。
- **燈號前端自己算**（`normalize.lampOf`）：`bot_status` 事件只帶 run 不帶 lamp。與 SPEC §2.2 一處刻意不同——run 起跑 90 秒內
  `agent_status=unknown` 畫成 `starting`（claude 要約 20 秒才回第一個狀態）。
- **送出**：前端產生 `client_request_id` 當冪等鍵；使用者氣泡不做本地暫存，一律等 `message_added`（以 message id 去重）。
  `delivery="failed"` 不塞假 turn，文字留在框裡；`pending/ok/unknown` 才先補一筆 turn 讓輸入框立即鎖住。
  輸入框鎖定原因的順序在 `composerState()`；Enter 送出、Shift+Enter 換行、組字中的 Enter 不送。
- **預覽分頁**（issue #253）：`api/preview.ts` 三個端點與型別、`store.previews`（`preview_changed` 寫入）、`components/PreviewPanel.tsx`；取捨見 UI-DECISIONS〈預覽分頁〉。
- **往前翻頁的游標丟了**（#766）：`loadEarlierMessages`／`loadEarlierGroupMessages` 收到 404 `before_message_gone`／`before_message_not_in_conversation`（最舊那則已被刪、或不是這條時間軸的）時，不跳「載入更早的訊息失敗」，而是重載第一頁（`loadMessages`／`loadGroupMessages`，比最新頁新的訊息照留）再翻一次；**只自救一次**（`store/pageCursor.ts` 每條時間軸一把旗標），重載後游標仍 404 才照舊報錯。mock 的 `before` 同樣回這兩種 404。
- **圖片附件上傳前先縮**（`lib/imageCompress.ts`，2026-09-23 使用者）：JPEG／PNG／WebP 長邊縮到 1568px（Claude 視覺的有效解析度；
  token 按像素算，省 token 的是縮尺寸）。JPEG 出 JPEG q0.85；PNG 維持 PNG 只縮尺寸（多半是截圖，壓成 JPEG 字會糊，透明度也留不住）；
  WebP 不透明出 JPEG、有透明出 PNG。EXIF 方向用 `createImageBitmap(imageOrientation:'from-image')` 烤進像素。壓完沒變小、解不開就傳原檔；
  GIF、SVG、HEIC 與非圖片不動。50 MB 上限對壓完的檔案判。附件卡片的大小是實際上傳的，壓過的附「原 N MB」。
  實測手機照片 4032×3024／2.6 MB → 1568×1176／288 KB（桌機 Chrome 約 0.1 秒）。
- **長對話的渲染成本**（2026-10-02 量測，`components/longConvoPerf.test.tsx`、`store/frameFlood.test.ts`）：一顆 bot 的清單最多 500 則（`MESSAGE_CAP`），
  每次 store 更新（含每一幀 WS）都會通知清單上所有掛著的 selector，所以「每顆泡泡一個 selector」是會乘以則數的成本。守則：
  - **泡泡上的 selector 一律 O(1)**。以前「倒回」的 `after` 計數器每顆使用者泡泡各掃兩遍整段清單，120 則就是 10 次更新 72,000 次陣列讀取（500 則約每次 19 萬次）；
    現在只在確認框打開的當下才數（`RewindControl` 的 `afterOf`），不可倒回的泡泡只掛一個布林 selector。新加的泡泡功能不要在 selector 裡 `find`／`filter` 整段訊息。
  - **點擊才用的東西（`notify` 這類）用 `useStore.getState()`**，不為它掛 selector。
  - **Markdown 解析快取**（`lib/markdownCache.tsx`）：換 bot 再換回來，清單整個重掛，每則 assistant 訊息的 parse＋轉 React 樹約 3–5 ms；
    快取 `react-markdown` 的輸出樹（鍵＝原文＋bot id＋元件／URL transform 身份），上限 300 則／100 萬字，單則超過 5 萬字不快取，LRU；手動展開的超長／太深訊息不快取，渲染失敗的樹會淘汰。`Bubble` 的 `memo` 只擋同一次掛載內的重 render。
  - **`turn_progress`（每個 run 每秒約 4 幀）不為 seq 單獨 `set`**：`lastSeq` 沒有人訂閱，只記在模組變數、併進下一次耐久幀／快照；liveReply 本來就 250 ms 節流。
  - 沒做、已知：清單沒有虛擬化（上限 500 則 DOM）；逛過的 bot 的訊息陣列（各最多 500 則）留在 store 裡，只有 bot 被刪才釋放（`prune.ts`）——
    要釋放就得連未讀計數（`recountBot` 讀 `messages`）一起改，這一輪沒碰。
- **來源標籤**：`hook` 不標；`terminal_fallback` 標「可能不完整」；系統訊息另有來源標。
- **HTTP GET**（#1629）：沒有呼叫端 signal 時有 30 秒期限，期限罩住整段（401 後等 token 更新、重送、讀 body），掛住就丟「逾時」。token 更新（`GET /api/session`）是共享的一趟，也有自己的 30 秒期限，掛住時收掉、之後能重建；呼叫端中止只放掉自己的等待，不殺別人在等的那一趟。POST／PATCH 仍不逾時；401 只在 token 換掉時重送一次（見上）。`blobUrl`（附件、outbox 檔、本機圖的 GET 抓成 blob URL）同樣有 30 秒期限（#1731）。
- **WS**：指數退避重連（250ms 起跳、上限 3 秒 + jitter；`transport.ts`），存活偵測（#760）：daemon 每 20 秒送 `{type:"ping"}`，前景 60 秒沒收到任何幀（或切回前景時靜默 >35 秒）就主動關掉重連（`api/socketLiveness.ts`；不能只看 `readyState`）；重連帶 `?since=<lastDurableSeq>`——**最後一則耐久事件的 seq，不是最高的那個 seq**：store 裡 `lastSeq` 跟著每一幀走，`lastDurableSeq` 只跟著會進 daemon 重播環的幀走（`seqAfterFrame`，即時幀如 `bots_restart_progress` 不推進；送成 `lastSeq` 會指到環裡沒有的號碼，重連落回保守分支多一次 resync）。`refreshState` 的快照只有在 `daemon_seq` 比請求送出時的耐久 seq 還小（daemon 重啟）才降階；快照只是比請求期間已套用的幀舊時不往回掉（#1732）。daemon 那邊 `state::is_ephemeral` 加了新的即時幀，這裡的名單要一起改；`resync` 或 `project_changed`／`bot_changed` → 重新 `GET /api/state`。　**只在這個分頁見過 `ping` 之後才用靜默判半開**（舊 daemon 不送心跳，安靜時整條線沒有幀；不加這個條件的話舊 daemon 搭新前端閒置每分鐘重連、整份重抓 state 與對話）；旗標跨重連保留。
  **重連審查（2026-10-02，`api/wsReconnect.test.ts`、`components/reconnectRefetch.test.tsx`）**：
  ① ws 握手被拒（daemon 換 token）瀏覽器只看得到「沒開成」，所以連續 2 次沒開成就重拿 `/api/session`（至少隔 10 秒、single-flight），不再拿舊 token 重試到天荒地老；
  ② 退避只在連線**活過 10 秒**後才歸零（開成功又馬上被關的連線不再讓退避卡在 250 ms、每次都整份重抓）；
  ③ 延遲改成一半固定一半隨機（equal jitter，封頂仍約 3 秒），一群分頁同時重連不再全落在同一個 150 ms 內；
  ④ 重連與 `resync` 後也重抓 pane 清單（原本只靠 `panes_changed` 與 30 秒輪詢）。
  已確認完整的：重連會重抓 state（bot／run／turn／queued_turn／未讀與已讀標記／主機）、額度、草稿、身份停用、已載入與有開啟回合的對話；daemon 重啟後 seq 變小由 `resync` 與 `refreshState` 的 `lastSeq` 降階處理。
  已知沒做：切回前景／`online` 的立即重連沒有抖動（多分頁同時醒來會同刻打回去）。
- **blocked**：`BlockedModal`（全畫面終端快照；桌機／平板非模態、不擋後面的頁面，手機是模態 sheet；blocked 1 秒後自動彈出，只彈正在看的 bot，關過就不再彈直到下一次 blocked）與
  `BlockedPanel`（對話上方，全畫面開著時暫停輪詢）共用 `useTerminalSnapshot` 與 `usePaneKeys`。
  全畫面的鍵盤直通把 `KeyboardEvent` 翻成 herdr 鍵名（⌘ 系列留給瀏覽器，Home/End/PgUp/PgDn herdr 不收）；直通時 Esc 也送給 agent。
  送鍵走佇列合批（`agent.send_keys` 吃陣列），不然快打會亂序。
  送鍵／送字都帶 `expect_run_id`（bot 重啟過就不要把鍵打進新的 agent）。409 `run mismatch` 分兩類處理：
  - **一般輸入**（自由打字、鍵盤直通、Esc、使用者自己寫的 prompt 與草稿：`usePaneKeys`、`typeAlongside`）不釘 run。快取的 run id 過期時 daemon 回 409
    **並附上現在的 run id**，`store.sendWithFreshRun` 就拿它**自動重試一次**再順手 `refreshState`（2026-09-19 w168:p7J；以前只跳「送出按鍵失敗」要使用者自己再按一次）。
  - **從畫面讀來的作答**（BlockedChoices 的選項、勾選、submit、分頁導覽、自訂文字；BlockedDraft 的草稿與預載；CodexAsyncQuestion；CodexUpdateHint 的 1／2／3；useBlockedPrefetch 的分頁導覽）
    一律釘在畫面快照的 run（面板傳進來的 `snap.run_id`；沒有才用點下去當下讀到的）。`runPin` 讀到的 run 跟釘住的不同、或跟 store 的 run 不同，就不送、呼叫 `refreshState` 把 store 拉回來，並顯示「bot 重啟過了，這個答案沒有送出（之後的步驟也停了）」。`sendKeys`／`sendText` 帶 `pinRunId` 時**不重送**，store 不另外 toast，原樣拋給呼叫端（409 同樣會 `refreshState`）；`pinRunId` 是 `null`（釘住的 run 還沒讀到過）時一顆鍵都不送，拋 `RunNotReadError`；`undefined` 才是一般輸入。
    面板重讀該題（`onAnswered` 刷新；BlockedDraft 重新預載）。多步驟在第一個被拒的鍵就停，後面的步驟都不送；背景預載被拒就靜默停止。
  - 其他 409（框裡有字、回合在飛）兩類都不重試，原樣回報。
- **全域鍵盤**：⌥↑／⌥↓ 換 bot（bot 列內與對話框開著時不接）；**⌥1…9 選主力晶片列的第 n 顆 bot**（2026-12-24 使用者；取代已移除的 Control+1…9 跳專案，Control+數字現在什麼都不做）——「第 n 顆」＝主力晶片（`.unread-chip[data-bot-id]`，桌機在頂列的主力群組、手機在 `.unread-pin-grid`）**畫出來**的第 n 顆，手機收進「+N」的與桌機頂列收合時被裁掉的那幾排不算；效果與點那顆晶片相同（`hooks/usePrimaryJumpKeys.ts`）。認 `event.code` 的 `Digit1…9`，所以 macOS 的 ⌥數字（會打出 ¡™£）與中文輸入法照樣有效，接手時 `preventDefault` 不讓字元進輸入框；帶 Shift／Ctrl／⌘、正在組字、對話框開著、事件已被處理就不接；第 n 顆不存在就什麼都不做。
- **Mock**：`api/mock.ts` 的回應形狀刻意與 daemon 的 API（`godaemon/internal/api`，契約見 `docs/API.md`）一致。訊息含 `blocked`／`rm -rf` → 進 blocked；`tinyask`（或 `__amMock.tinyAsk()`）→ 題目被裁掉的 AskUserQuestion（畫面只剩選項、題目只在 `pending-question`）；`twoask`（或 `__amMock.twoAsk()`）→ 兩題（第二題可複選）、分頁列被裁掉，能一題一題答完送出（`api/mockTwoAsk.ts`，`scripts/verify-blocked-mobile.mjs` 用）；`codexasync`（或 `__amMock.codexAsync()`，要 codex bot）→ codex 非同步提問（畫面只剩 `? 1 question · shift+← to answer`、題目在 `pending-question`，shift+← 展開成編號選單，`api/mockCodexAsync.ts`，issue #1879）；`__amMock.bulletAsk()` → 問句跟選項之間夾著 `·` 條列說明的 claude 提示（2.1.280 fullscreen renderer 邀請）；`fallback` → terminal_fallback 回覆；`authfail` → 回合收在「失敗收尾（帳號或授權）」（對話長出「立即登入」，搭 `__amMock.loggedOut(bot, 'cc1')` 把 bot 綁到沒登入的身份）；
  `slow` → 延遲 8 秒；`outbox` → 回合裡放一個 `download-test-N.txt` 進「bot 給你的檔案」（回合結束就該自己出現）。網址 `?lang=en`（或 `zh`）固定介面語言（只有 mock 認、不寫入儲存，拍英文截圖用；`api/index.ts` 在建立 mock 前套用，示範資料——訊息、回覆、任務、Issue、模型說明——跟著語言出英文或繁中，寫法是 `api/mockText.ts` 的 `L('繁中', 'English')`，新增示範文字照這樣寫；console 的 `__amI18n.missing()` 列出還沒有英文的句子）。console 有 `__amMock.dropSocket() / resync() / block(name) / disconnect() / reconnect()`，另有 `failNext(method, 路徑正規式, status, body)`——下一個符合的請求回那個錯（手動看錯誤路徑、截圖用，用過一次就拿掉）。更新框（`api/mockReleaseTriage.ts`，issue #561）：`__amMock.updateNotice(bot, 通知字)` 給 bot 掛更新通知（沒在跑就先啟動），`__amMock.triageOff('codex')` 清掉那個 kind 的分診帳本（演「尚未分析」）。herdr 一鍵更新（`api/mockHerdrUpdate.ts`）：`__amMock.herdrUpdate()` 推一筆 `kind:"herdr"` 的上游快照（local／mac_builder 都落後）並把本機 bot 開起來，header 出現 herdr 徽章；`{failOne: true}`／`{reason: 'busy_timeout'}`／`{reason: 'restart_failed'}`／`{hold: 'waiting_idle'}` 演沒接回／整次沒做／換回舊版／停在某一步；形狀照 daemon `herdr_upgrade.rs`，分診帳本跟 daemon 一樣對 herdr 回空的 rows。`__amMock.windowsDemo(herdr 版本或 null, 是否連上)` 演 Windows daemon 的首次啟動；`__amMock.windowsFirstOpen()`（或網址 `?mock_windows=first`，從一開始就沒連上）演「claude／codex 已登入、沒裝 herdr 與 grok、沒有 Project」；`__amMock.freshStart()` 演首次啟動（issue #1931）：清掉 Project／Bot 與本機身份狀態、四種 CLI 都沒裝，主畫面出現「環境準備」清單；`POST /hosts/local/tools/install` 不帶 `via_bot_id` 會開 shell 演安裝、幾秒後那個 CLI 變已安裝・未登入，shell 裡打 `<cli> login` 幾秒後變已登入；成功時推 `tool_install_done`（pane 關掉），`__amMock.installFail('claude')` 演沒裝成（pane 留著、推 `installed:false, pane_kept:true`），`installFail('claude', 'timeout')` 演逾時，`installFail('claude', null)` 恢復。`__amMock.remoteDemo()` 加一台遠端主機 `mac_builder`＋專案＋在跑的 bot、五格額度都有（cc0／cc1／cc2／codex／grok），回 bot id——重現遠端標題列最擠的情況（名牌＋遠端記憶體）。`__amMock.patchBot(bot, body)` 直接 PATCH 設定；`__amMock.keepWarmSkip(bot, skip)` 按／取消「不用保溫」（冰凍，晶片與側欄畫雪花；要先啟動 bot）；`__amMock.runtime(bot, {runtime_model, runtime_fast, agent_status})` 改 active run 讀回的值（演 codex 0.157 狀態列的顯示名 `GPT-6-Luna`、TUI 裡手切的 fast、在忙；#712）。
  被 trace 的 pane（§6.5e）跟 daemon 一樣分兩份白名單：看過畫面不會變成「自己開的 shell」，有 port 的每次打字都 403；第一個專案底下有 dev server（唯讀）、跑 vim 的 shell（沒 port，打得進去）、手開的 shell，另有對不到專案的 scratch 與「多出來的」各一顆。
- 深淺色：側欄左上角一顆主題鈕三段輪流切換（跟隨系統 → 淺 → 深，存這台瀏覽器；`components/ThemeToggle.tsx`、`lib/theme.ts`）；`prefers-reduced-motion` 關掉所有動畫。

## 環境準備清單（issue #1931）
`lib/onboarding.ts`（純函式：`onboardingModel` 算每個 kind 的狀態與「該做哪一步」）、`lib/useOnboarding.ts`（讀本機 tools／身份／herdr／Project 數）、`lib/onboardingActions.ts`（`installKindOnHost`：claude／codex／grok 打不帶 `via_bot_id` 的 `tools/install` 並切到回的 shell pane，agy 走 `installAgy`；`loginKindOnHost`：命名身份走 `loginIdentity`，預設帳號開新 shell 打登入指令；`recheckEnvironment`：「重新檢查」，依序重新偵測工具與重讀狀態）。`components/HerdrSetup.tsx` 是 herdr 那一步的做法。`components/OnboardingChecklist.tsx` 有兩個出口：`OnboardingBanner`（App 的 `main`，`needed` 才畫；沒選 Bot／shell 時取代主畫面）與環境設定「環境準備」分頁用的 `OnboardingChecklist`。`QuickAddBots` 與新增 Bot 表單的未登入提示也用 `loginKindOnHost`。決定見 UI-DECISIONS「首次啟動的環境準備清單」。

## 多語系（issue #1932）
介面有繁中（原文）與英文兩種，預設跟隨瀏覽器（`navigator.language` 以 zh 開頭→繁中，其餘→英文），環境設定→顯示可切「跟隨瀏覽器／繁體中文／English」，存 localStorage `am-lang`，`<html lang>` 跟著換。自寫、不加依賴：`lib/i18n/`（核心）＋ `i18n/en/<區塊>.ts`（英文字典）。英文字典不在首屏：`lib/i18n/enDict.ts` 用 dynamic import 在第一次要英文時才載（只載一次，失敗可重試），字典到齊前生效語言維持繁中（`lang.ts` 的 `effective()`），pref 立即變；`main.tsx` 開機英文時先 `await prepareLang()` 再 render，`boot.ts` 的 `startAppServices()` 跟在後面。載入失敗維持繁中並 toast；同一頁不能重抓失敗的 chunk（瀏覽器會快取失敗的 module），所以失敗後再按「English」會重新整理頁面（有未送出的草稿就不重整、改提示）。分享頁（`shareI18n.ts`）不經過字典閘門，用自己的 `SHARE_EN`。測試環境在 `test/i18n-setup.ts` 先把字典灌進 holder（`seedEnDict`），既有斷言英文字串的測試不用改；載入行為見 `lib/i18n/langLoad.test.ts`。

### 怎麼寫
**繁中原句就是 key**，英文放字典，缺了退回繁中（畫面不會空白）。

```tsx
import { useT } from '../lib/i18n'
const t = useT()                                   // 元件裡一律用 hook：切語言會重繪
<button title={t('重新問本機的 CLI 現在裝了什麼')}>{t('重新偵測')}</button>
t('（{done}/4 CLI 就緒）', { done })               // 插值：{名稱}，值給字串或數字
t('{n} 可更新', { n })                             // 複數：用 {n}，字典給 { one, other }
t.x('或改用 {cmd} 開發', { cmd: <code>VITE_MOCK=1</code> })   // 句子裡要塞元件
```
- **非元件**（`lib/`、store 的 `notify` 文字）：`import { t } from '../lib/i18n'` 直接呼叫，用呼叫當下的語言。**不要在模組載入時呼叫 `t()` 把結果存進常數**（切語言不會更新）。吃這種文字的元件自己要有 `useT()`（或 `useLang()`）才會重繪。
- **標籤表／依狀態挑文字**：常數裡寫 `msg('未安裝')`（原樣回傳，只讓掃描抓得到 key），顯示處 `t.tr(LABEL[state])`。`t()` 的 key 只收字面字串（型別就擋），動態 key 只走 `tr`。例：`lib/onboarding.ts` 的 `KIND_STATE_LABEL`、`lib/envTabs.ts`、`ThemeToggle`。
- 數字／日期：`fmtNumber(n)`、`fmtDate(ms)`（`lib/i18n`，跟語言的 locale）。「N 分鐘前」這類：整句一個 key＋複數（`'{n} 分鐘前'`: `{ one: '{n} minute ago', other: '{n} minutes ago' }`）。
- 範本（照著寫）：`components/LanguageToggle.tsx`（含 `msg`）、`OnboardingChecklist.tsx`（元件、插值、屬性）、`EnvShell.tsx`（複數、標籤表）、`KeepAwakeToggle.tsx` ＋ `lib/wakeLock.ts`（lib 函式回傳文字）；字典範本 `i18n/en/updates.ts`；測試範本 `components/languageToggle.test.tsx`、`onboardingChecklist.test.tsx` 最後一條。`EnvSubTabs` 本身沒有字串（label 由呼叫端傳），呼叫端各自抽。

### key 規則
1. key 必須是**字面字串**（單引號或沒有 `${}` 的反引號），原句照抄，**不要為了好看改字**——改了原句字典也要同步改。
2. **整句一個 key**，不要拼接（`t('已') + t('連線')`、`` `${n} 個` `` 都不行）：英文語序不同。有變動的部分用 `{name}`（名稱 `[A-Za-z_]\w*`）；元件夾在句中用 `t.x`。
3. 全形標點跟著原句留在 key 裡，英文字典改成半形＋空格（`'（{account}）'` → `' ({account})'`）。程式裡自己組字串的分隔符（`join('、')`、`` `${a}：${b}` ``）不要寫死全形：用 `t('、')`／`t('：')`／`t('；')`，字典已有半形對應；`i18nDict.test.ts` 會擋英文字典裡的全形標點。
4. 同一句出現在多處、或不同區塊重複：**英文相同就沒事**，各寫一份不必協調；英文不同會被測試擋下（兩處語境不同就把 key 寫得不一樣）。
5. 字典檔 `i18n/en/<區塊>.ts`：`export default { '原句': 'English', '{n} 個': { one: '{n} item', other: '{n} items' } } satisfies Dict`。key 一律加單引號、依出現順序，同一元件的放一起（註解標檔名）。需要拆小時在自己的區塊檔裡 import 子檔；**不要改 `i18n/en/index.ts`**。
6. 不確定是否該翻、或刻意不翻的寫死中文：**不寫在程式裡，登記在 `web/src/i18n/ignore.json`**（`{"entries": [{"file": "src/…", "text": "…"}]}`）。`file` 是 `web/` 底下的路徑，`text` 是掃描報告那一欄顯示的文字（去頭尾空白、截 60 字）。不用行號，改行數不會失效；文字改了、檔案刪了，條目就**過期**，`i18nIgnore.test.ts` 會紅，`bun scripts/i18n-report.ts` 也會列出來，照列出的刪掉或改成新文字。同一檔裡同一段文字會一起被排除。

### 哪些不翻
- **daemon 回傳的錯誤與系統訊息**、`ApiError.message`、daemon 事件裡的文字、bot 的對話內容、轉述的使用者內容與檔名——原樣顯示。前端自己產生的（「讀取失敗：」前綴、狀態字、按鈕）才翻；`${前綴}：${daemon 訊息}` 寫成 `t('讀取失敗：{reason}', { reason })`。
- 模型名、指令與旗標（`herdr`、`claude login`、`--no-browser`）、kind 名（claude／codex／grok／agy）、branch／路徑／port／版本號。
- 拿來**跟 daemon 或終端文字比對**的中文字串、regex（`lib/tui*`、`lib/blockedReason` 這類）：不翻，登記在 `src/i18n/ignore.json`。
- 語言自稱（「繁體中文」「English」）。
- `api/mock*.ts`、`share/shareMock.ts`、`testing/`、測試檔：假 daemon 的資料與測試不翻（掃描自動略過）。
- 註解、`console.*`、throw 給開發者看的 Error 訊息不翻；**會顯示給使用者的 Error 訊息要翻**。

### 英文用語表（固定譯名，大小寫照此）
| 繁中 | English | | 繁中 | English |
|---|---|---|---|---|
| Bot | Bot（不譯） | | 額度 | quota |
| Project | Project（不譯） | | 5 小時窗／7 天窗 | 5-hour／7-day window |
| 身份 | Identity／Identities |
| 回合 | turn | | 主機／本機 | Host／This machine（host 名 `local` 不動） |
| 對話／終端 | Chat／Terminal | | 環境設定／環境準備 | Settings／Setup |
| 訊息／草稿／附件 | message／draft／attachment | | 啟動／停止／重啟 | Start／Stop／Restart |
| 倒回 | Rewind | | 保溫／冰凍 | Keep warm／Frozen |
| 子 agent | sub-agent | | 主力（★） | Primary |
| 更新／部署 | update／deploy | | 離線／已連線 | offline／Connected |
| 安裝／登入／未登入 | install／sign in／signed out | | 未讀 | unread |
| 預覽／排程 | Preview／Schedule | | 審查／監督 | Review／Supervisor |
| Jev 建議 | Jev suggestions | |  |  |

不譯：agent、herdr、pane、shell、CLI、token、commit、issue、PR、AGM／AG Man、Jev、MOCK。文字風格：按鈕與標題用 Sentence case（`Add Bot`、`Re-check`）、句子結尾有句號才留；`…` 沿用；欄位分隔 `・` 改 ` · `。

### 並行抽字串的分區
分區表在 `lib/i18n/areas.ts`（檔案歸屬的唯一來源，凍結的快照、沒列到的新檔歸 `core`）；一個人負責一個區塊，**只改自己區塊的檔案與 `i18n/en/<區塊>.ts`**，區塊之間不共用檔案。`bun scripts/i18n-report.ts --area <區塊>` 列剩下的寫死中文（逐檔；`--lines <檔>` 看每一處）；`--missing` 列用到了 `t()` 卻還沒有英文的句子。

| 區塊 | 內容 | 檔數 | 寫死中文處數（起始） |
|---|---|---|---|
| `chat` | 對話與輸入：ChatPanel、Blocked\*、問答卡、附件與 outbox、Markdown、終端分頁、回合錯誤；`lib/` 的 choiceDraft／composer\*／attachment\*／tui\*；store 的 send／draft／unread 小檔 | 67 | 880 |
| `bots` | 側欄與 Bot／Project：Sidebar\*、BotSettingsPanel、Bot\* 選單與分享、預覽、模型選擇、記憶體徽章、KindTag、晶片 | 43 | 891 |
| `hosts` | 額度／身份／主機／登入：Quota\*、IdentitiesPanel、HostsPanel、HostShell、登入相關元件、JudgePanel／SupervisorPanel／ClaudeApiPanel | 40 | 882 |
| `updates` | 更新／安裝／部署：\*UpdateChip、Update\*、Deploy\*、\*InstallChip、環境準備、EnvShell、`store/*Update*` | 48 | 851（已含範本，實際更少） |
| `core` | `store/store.ts`（notify 文字）、`api/*`、`schedules/*`、`share/*`（公開分享頁，自己的入口）、`App.tsx`、任務／issue／git 列、Modal／ConfirmDialog、其餘小檔 | 38 | 680 |

每個區塊做完的驗收：`bun scripts/i18n-report.ts --area <區塊>` 剩 0（或只剩 `src/i18n/ignore.json` 登記的）；`bun test src/lib/i18n`（字典與原始碼對帳）；`bun run typecheck`；`bunx oxlint src`；`CHECK_MAX_LOAD=40 scripts/check.sh changed`；英文畫面用 `VITE_MOCK=1 bunx vite --port <自己的>` 開 `/?lang=en` 以 agent-browser 走過自己的畫面，`__amI18n.missing()` 應為空。

## 靜態資產傳輸：壓縮、快取、拆包

- **壓縮**：`godaemon/internal/webui/respond.go` 的 `Files.Serve` 對文字類（`text/*`、json、svg，且 ≥512 B）在 `Accept-Encoding` 接受 gzip 時回 gzip，帶 `Vary: Accept-Encoding`；不出 br。壓縮結果第一次用到時壓一次，跟著該嵌入檔留在記憶體。圖與字型不壓。
- **快取**：`ETag` 是嵌入檔 sha256 的前 16 bytes（gzip 版另加 `-gzip` 後綴）。`/assets/*`（hash 檔名）`Cache-Control: public, max-age=31536000, immutable`；`index.html`、`sw.js`、SPA fallback、分享頁（`share.html`、分享頁的 `assets/*` 同一套函式）一律 `no-cache`，`If-None-Match` 相符回 304。
- **拆包**：`HostShellXterm`（含 xterm）、排程編輯器、專案設定面板，以及開啟時才需要的面板與對話框改 `lazy()`：BotSettingsPanel（bot 設定）、HostShellPanel（主機 shell）、ApiBotCostOverview（API 費用）、DirPicker（目錄選擇）、ImageViewer（圖片檢視）、NewExpertBotForm（專家 bot 表單）、EnvShell（環境設定頁，HostsPanel／IdentitiesPanel／UpdateCheck 等都只由它進來）、CopyLocalIdentitiesDialog（複製身份）、MessageTranslateRecordSheet（翻譯複盤）。這些入口統一經 `components/deferred.tsx` 的 `*Deferred` 包裝（ChunkBoundary + Suspense）。常駐也要用的小元件單獨成檔：`HostBadge.tsx`、`IdentityBadge.tsx`（badge CSS 在 `identityBadge.css`），不能再從面板檔 import，否則會把整個面板拉進首屏。仍同步：ChatPanel、側欄、輸入框、BlockedPanel／BlockedModal、banner、ConfirmDialog、ErrorBoundary；bot 設定與側欄共用的 persona／identity 元件在 `PersonaParts.tsx`。`api/mock` 只在 `VITE_MOCK` 建置時 import（`main.tsx` 先 `installMockTransport` 再 render，不用頂層 await），正式版不含 mock。面板 CSS 例外：懶載入面板的 CSS 仍由 `main.tsx` 同步匯入（排在 `styles.css` 之前），與拆包前同一層疊順序；若讓它跟著 chunk 延後載入，`.field`、`.hint` 等共用 class 的覆寫會改變（實測 `.rt-override` 間距、`.hint` 字級都會變）。CSS 總量與拆包前相當（約 318 KB 原始）。未拆：PreviewPanel、QuotaStrip、AddIdentityDialog（常駐或每次開著）、ModelPicker（側欄與 ChatPanel 靜態使用）、UnreadChip／BlockedChoices（常駐）。
- **新增 `lazy()` 入口**：外面一定包 `ChunkBoundary`（`lib/ChunkBoundary.tsx`），主站 fallback 用 `ChunkLoadNotice`；換版後舊 chunk 會 404，規則見 UI-DECISIONS〈換版後舊分頁載不到元件〉。
- **首頁傳輸**：`index.html` 啟動 JS（type=module 與 modulepreload 合計，原始／gzip／br）：main 1,840,506／623,718／498,352 → 升級後 1,868,060／631,861／505,121 → 拆包後 1,616,679／563,672／456,205（相對升級後 −13.5%／−10.8%／−9.7%）。`share.html`：242,304／80,022／69,424 → 271,466／88,713／76,776 → 271,759／88,937／77,010；升級後增加的約 29 KB 是 react-dom 19.3 本身（`react-dom-client.production.js` 536 KB → 625 KB 原始），拆包不影響分享頁。英文字典（`en-*` chunk，約 351 KB 原始／127 KB gzip）已改成用到才載（見〈多語系〉），不在首屏、也不 modulepreload：main 1,586,628／553,924／447,897 → 本次中文首屏 1,238,291／428,073／350,655（−22.0%／−22.7%／−21.7%）；英文開機＝首屏＋英文字典 1,589,525／555,376／449,217。量法：依 `index.html` 的 script 與 modulepreload 清單，gzip -9、brotli q11。最大的首屏 chunk 仍是 `initial-ui`。
- **驗證**：`godaemon/internal/webui/respond_test.go`（gzip 協商與拒絕、ETag 與 304、圖與小檔不壓、只服務嵌入樹內的檔）。實機量測用 `curl -sI -H 'Accept-Encoding: gzip'` 看 `Content-Encoding`、`Cache-Control`、`ETag`。
