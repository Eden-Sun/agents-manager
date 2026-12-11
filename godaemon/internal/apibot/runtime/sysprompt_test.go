package runtime

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func promptBot(persona *string) db.Bot {
	return db.Bot{ID: "bot-id", ProjectID: "proj-id", Name: "claude-api-opus", Kind: "claude-api", Persona: persona}
}

func ptr[T any](v T) *T { return &v }

func mustContain(t *testing.T, prompt string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
}

func mustOmit(t *testing.T, prompt string, gone ...string) {
	t.Helper()
	for _, g := range gone {
		if strings.Contains(prompt, g) {
			t.Errorf("prompt must not mention %q", g)
		}
	}
}

func TestAPIBotPromptContainsSandboxAndOmitsCLIRules(t *testing.T) {
	t.Parallel()
	prompt := ComposeSystemPrompt(promptBot(ptr("你是一位專業的程式碼審查專家。")), "claude-api-opus", "/home/u/proj/", nil, ptr("# 專案說明\n這是測試專案。"))
	mustContain(t, prompt, "str_replace_based_edit_tool", "每次呼叫", "可以連網", "`/etc` 只唯讀掛入", "自動 compact", "/workspace", "HOME=/tmp",
		"不能開子 agent", "沒有 herdr", "沒有 agent-browser", "沒有 outbox", "fork/resume", "名稱是 `claude-api-opus`", "以本段為準",
		"`/workspace` 就是主機上的 `/home/u/proj`", "你是一位專業的程式碼審查專家。", "# 專案說明\n這是測試專案。")
	mustOmit(t, prompt, "$AM_AGENT_NAME", "herdr agent start", "herdr pane split", "CLAUDE_CONFIG_DIR", "身分看 `$AM_IDENTITIES`")
}

func TestAPIBotPromptWithoutOptionalFields(t *testing.T) {
	t.Parallel()
	prompt := ComposeSystemPrompt(promptBot(nil), "api-worker", "/srv/p", nil, nil)
	mustContain(t, prompt, "名稱是 `api-worker`", "/workspace", "str_replace_based_edit_tool", "可以連網", "`/etc` 只唯讀掛入", "自動 compact")
	blank := ComposeSystemPrompt(promptBot(ptr("  ")), "api-worker", "/srv/p", nil, ptr("\n"))
	if blank != prompt {
		t.Fatal("blank persona and instructions must be skipped")
	}
}

func TestRemotePromptDescribesAnUnsandboxedSSHAccountAndDropsBwrapFacts(t *testing.T) {
	t.Parallel()
	bot := promptBot(ptr("你是遠端助手。"))
	prompt := ComposeSystemPrompt(bot, "api-remote", "/Users/u/proj/", ptr("mac_builder"), ptr("# 專案說明"))
	mustContain(t, prompt, "主機 `mac_builder`", "沒有沙箱", "cwd 是專案目錄 `/Users/u/proj`", "`/workspace` 也代表它", "每次呼叫獨立", "`&&` 串接", "可以連網",
		"`HOME` 是該帳號的家目錄", "不能開子 agent", "沒有 herdr", "真實機器", "先向使用者說明再做", "# 專案說明", "你是遠端助手。", "名稱是 `api-remote`")
	mustOmit(t, prompt, "bwrap", "bubblewrap", "HOME=/tmp", "tmpfs", "唯讀", "路徑對應")
	local := ComposeSystemPrompt(bot, "api-remote", "/home/u/proj", nil, nil)
	mustContain(t, local, "bubblewrap", "路徑對應")
	mustOmit(t, local, "沒有沙箱")
}
