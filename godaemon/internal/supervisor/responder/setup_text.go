package responder

const sharedAgentMD = "# AGM 共用作業規則\n" +
	"\n" +
	"此檔由巡檢與協調者共用，不用來判定你的角色、bot id 或工作目錄。\n" +
	"- 角色由這顆 bot 的 persona 與自己工作目錄的 `runtime.json` 決定；自己的 id 以 `AM_BOT_ID`／`runtime.json` 的 `self_bot_id` 為準。\n" +
	"- 只讀自己工作目錄的 `runtime.json`、`handoff.md`；不要因為這份指示檔位於另一個角色的目錄就切換過去。\n" +
	"- daemon 位址讀自己 `runtime.json` 的 `daemon_url`（loopback URL，含實際 port）；不要沿用另一個角色的位址或自行猜 port。\n" +
	"- 子 agent 不因繼承這份文件取得 AGM 身份或權限，仍只處理 parent 指派的任務。\n" +
	"- 先用自己工作目錄的 `bin/agm --help` 核對可用命令；沒列出的不假設存在，也不自行拼 API 繞過。\n" +
	"- 恢復時先讀自己的 `handoff.md`，再依 `runtime.json` 的 role 查 inbox：patrol 查未結案 assignments；responder 查 `assignments --awaiting-review`，最後對帳即時狀態。\n" +
	"- 舊 pending 不等於尚未送達，重試前先對帳；管理摘要的權威在資料庫，檔案只是可重建副本。\n" +
	"- 模型與強度遵守全域派工政策；角色 bot 自己的固定模型不是 worker 的預設。\n" +
	"- 此目錄不是產品原始碼；不在這裡改專案程式，不把 token、登入秘密或完整環境變數寫進檔案或回覆。\n" +
	"- Remote Control 由各角色的啟動環境建立（巡檢名稱是 `AGM`）；不要自行開關。\n" +
	""
