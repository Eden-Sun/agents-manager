package tools

import "fmt"

func InstallShellCommand(kind string) (string, bool) {
	switch kind {
	case claudeKind:
		return "curl -fsSL https://claude.ai/install.sh | bash", true
	case codexKind:
		return `sh -c 'if command -v npm >/dev/null 2>&1; then npm i -g @openai/codex; elif command -v brew >/dev/null 2>&1; then brew install codex; else echo "codex needs npm or Homebrew: install Node.js (https://nodejs.org) or Homebrew (https://brew.sh) first" >&2; exit 1; fi'`, true
	case grokKind:
		return "curl -fsSL https://x.ai/cli/install.sh | bash", true
	case museKind:
		return "curl -fsSL https://dev.meta.ai/install.sh | bash", true
	}
	return "", false
}

func InstallPrompt(kind string) (string, bool) {
	command, ok := InstallShellCommand(kind)
	if !ok {
		return "", false
	}
	var name, note, login string
	switch kind {
	case claudeKind:
		name = "Claude Code"
		note = "官方安裝腳本；若失敗可改用 npm i -g @anthropic-ai/claude-code"
		login = "claude   （首次啟動會進入登入流程）"
	case codexKind:
		name = "OpenAI Codex CLI"
		note = "有 npm 用 `npm i -g @openai/codex`，否則有 brew 用 `brew install codex`，兩者都沒有就回報需要先安裝 Node.js 或 Homebrew，不要自行改裝別的東西"
		login = "codex login --device-auth"
	case grokKind:
		name = "xAI Grok CLI"
		note = "官方安裝腳本"
		login = "grok login"
	case museKind:
		name = "Meta Muse Code"
		note = "官方安裝腳本"
		login = "muse login"
	}
	return fmt.Sprintf(
		"請在這台機器上安裝並登入 %s，步驟如下，逐步執行並回報每一步的輸出：\n"+
			"1. 安裝：執行 `%s`（%s）。\n"+
			"2. 確認安裝成功：執行 `%s --version` 並印出結果（若找不到指令，檢查安裝腳本輸出的安裝路徑並加入 PATH，例如 ~/.local/bin 或 ~/.%s/bin）。\n"+
			"3. 登入：執行 `%s`。這是互動式流程，會顯示一個登入 URL（或裝置代碼）；請把該 URL 原封不動、完整地印出來給我，然後停在那裡等待我在瀏覽器完成登入，不要自行中斷或略過。\n"+
			"4. 登入完成後再執行一次 `%s --version` 確認，並回報「%s 已安裝並登入」。",
		name, command, note, kind, kind, login, kind, kind,
	), true
}
