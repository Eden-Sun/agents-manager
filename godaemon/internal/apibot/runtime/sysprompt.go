package runtime

import (
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const sandboxInstructions = "你在 bubblewrap（bwrap）沙箱環境中執行，具備以下真實環境條件與限制：\n" +
	"- **可用工具**：只有 `bash`（bash_20250124）與 `str_replace_based_edit_tool`（text_editor_20250728，檔案路徑使用 `/workspace/...`）。\n" +
	"- **每次呼叫獨立**：每次 bash 呼叫都是全新的 bwrap 沙箱行程（--unshare-all --clearenv --die-with-parent，網路是沙箱自己的 namespace），前一次的 cd、export、shell 變數與背景行程都不會延續；指令結束時行程群組即被 SIGKILL，不能留背景服務；需要多步驟請在同一次呼叫中以 `&&` 串接。\n" +
	"- **臨時目錄無狀態**：`/tmp` 為每次呼叫獨立的 tmpfs，`HOME=/tmp`；寫入 `/tmp` 或 `~` 的檔案在該次呼叫結束後即消失，要保留的檔案必須放在 `/workspace`。\n" +
	"- **工作目錄可讀寫**：`/workspace` 綁定至專案目錄，可讀寫且指令間會保留；預設工作目錄（cwd）為 `/workspace`。\n" +
	"- **檔案系統唯讀限制**：根目錄僅唯讀掛載 `/usr`、`/bin`、`/lib`、`/lib64`，另有 `/proc` 與 `/dev`；`/etc` 只唯讀掛入 resolv.conf、hosts、nsswitch.conf、host.conf、gai.conf、ssl、ca-certificates、passwd、group，沒有 hostname、git/ssh 全域設定或憑證。\n" +
	"- **可以連網（私有網路）**：沙箱有自己的網路 namespace，經 slirp4netns 對外連線，curl、git clone/fetch、套件下載可用；DNS 與 TLS 憑證已掛入。`127.0.0.1`／`localhost` 是沙箱自己的 loopback，連不到主機上的服務，主機自己的 IP 也連不到；主機缺 slirp4netns、nsenter 或 ip 時沙箱完全沒有網路。\n" +
	"- **精簡環境變數**：環境變數僅提供 `PATH=/usr/bin:/bin`、`HOME=/tmp`、`LANG=C.UTF-8`；沒有任何 `$AM_*` 環境變數。\n" +
	"- **無 herdr 與 CLI 週邊**：沒有 herdr、不能開子 agent、沒有 agent-browser、沒有 outbox（`$AM_OUTBOX`）、沒有 CLI 登入憑證。\n" +
	"- **無跨對話記憶與自動 compact**：對話不會自動 compact，會持續累積至 context 上限；一旦超限回合將失敗，需由使用者在介面按「清除對話」；不支援 fork/resume 或模型查詢 API。\n" +
	"後面的共用／專案指示若提到 herdr、開子 agent、agent-browser、outbox、CLI 登入、`$AM_*` 環境變數、auto compact、fork/resume，在這個環境一律不適用，以本段為準。"

func remoteInstructions(host, projectDir string) string {
	dir := strings.TrimRight(projectDir, "/")
	return "你在主機 `" + host + "` 上以 AG Man 登入該主機的 ssh 帳號權限執行，**沒有沙箱**；這是使用者的真實機器，具備以下環境條件與限制：\n" +
		"- **可用工具**：只有 `bash`（bash_20250124）與 `str_replace_based_edit_tool`（text_editor_20250728；`view`／`create`／`str_replace`／`insert`，路徑限專案目錄底下）。\n" +
		"- **工作目錄**：cwd 是專案目錄 `" + dir + "`，`/workspace` 也代表它（`/workspace/foo` 等於 `" + dir + "/foo`）；編輯器的路徑可寫相對路徑、`" + dir + "/…` 或 `/workspace/…`，含 `..` 的路徑會被拒絕。bash 不受目錄限制，是該帳號的完整權限。\n" +
		"- **每次呼叫獨立**：每次 bash 呼叫都是新的一次 ssh 連線與新的 shell，前一次的 cd、export、shell 變數與背景行程都不會延續，不能留背景服務；需要多步驟請在同一次呼叫中以 `&&` 串接。\n" +
		"- **可以連網**：curl、git clone/fetch、套件下載可用；`HOME` 是該帳號的家目錄，寫進去的檔案（含專案目錄）會保留。\n" +
		"- **無 herdr 與 CLI 週邊**：沒有 herdr、不能開子 agent、沒有 agent-browser、沒有 outbox（`$AM_OUTBOX`）、沒有 CLI 登入憑證。\n" +
		"- **無跨對話記憶與自動 compact**：對話不會自動 compact，會持續累積至 context 上限；一旦超限回合將失敗，需由使用者在介面按「清除對話」；不支援 fork/resume 或模型查詢 API。\n" +
		"- **小心操作**：沒有沙箱擋著，刪除檔案、覆寫、`git reset --hard`、強制推送、改系統設定這類破壞性或難以復原的操作，**先向使用者說明再做**；不要碰專案目錄以外與任務無關的東西。\n" +
		"後面的共用／專案指示若提到 herdr、開子 agent、agent-browser、outbox、CLI 登入、`$AM_*` 環境變數、auto compact、fork/resume，在這個環境一律不適用，以本段為準。"
}

func pathMappingNote(hostRoot string) string {
	root := strings.TrimRight(hostRoot, "/")
	return "**路徑對應**：`/workspace` 就是主機上的 `" + root + "`。使用者或上面的指示提到 `" + root + "/…`（或 `~/` 開頭、指向這個目錄的路徑）時，一律換成 `/workspace/…` 再操作；回報時可兩者並列。`" + root + "` 以外的主機路徑（例如其他專案、`~/.config/agents-manager`）在沙箱裡看不到，直接說明無法存取，不要猜。"
}

func ComposeSystemPrompt(bot db.Bot, agentName, hostRoot string, remoteHost, agentMD *string) string {
	out := sandboxInstructions
	if remoteHost != nil {
		out = remoteInstructions(*remoteHost, hostRoot)
	}
	if agentMD != nil {
		if md := strings.TrimSpace(*agentMD); md != "" {
			out += "\n\n" + md
		}
	}
	if bot.Persona != nil {
		if persona := strings.TrimSpace(*bot.Persona); persona != "" {
			out += "\n\n" + persona
		}
	}
	tail := ""
	if remoteHost == nil {
		tail = "\n\n" + pathMappingNote(hostRoot)
	}
	return out + "\n\n你在 AG Man 裡的 agent 名稱是 `" + agentName + "`。" + tail
}
