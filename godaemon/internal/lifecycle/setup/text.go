package setup

import (
	"context"
	_ "embed"
	"fmt"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/claudechrome"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

//go:embed assets/child_agent_rules.md
var childAgentRules string

//go:embed assets/remote_hook.sh
var remoteHookTemplate string

const herdrSkillDesc = "在 agents-manager（AG Man）裡控制 herdr 的 pane、tab、workspace 與子 agent。需要開子任務、平行工作、或把工作分給另一個 agent 時，一律用這個 skill，並**必須**照裡面的 AG Man 規則命名與開 pane。"

const herdrSkillRulesFormat = "## AG Man 規則（硬規則，優先於本文件其餘內容）\n\n%s\n\n受管 prompt 可用同專案成員顯示名稱（含停止的成員）；同名時改用 `bot:<id>`。daemon 錯誤會顯示回應內容，依錯誤原因處理；投遞結果不明時沿用提示的 request-id 對帳或重試。\n"

const agentNameNoteFormat = "你在 AG Man 裡的 agent 名稱是 `%s`（上文的 `$AM_AGENT_NAME` 就是這個值；只有這一段寫的是實際名稱）。"

const claudeChromeNote = "使用者允許這顆 bot 除了 agent-browser 之外，也可以用 Claude in Chrome：它操作的是使用者自己登入中的 Chrome，只准待在任務需要的網站。"

const childAgentNameNote = "你是子 agent：你在 AG Man 裡的 agent 名稱存在環境變數 `$AM_AGENT_NAME`（`echo \"$AM_AGENT_NAME\"`），那是 herdr 登錄你的全名，不是派你出來的母 bot 的名字。上文的 `$AM_AGENT_NAME` 一律指它，用到時代入實際的值。"

const codexAttributionFormat = "執行 `git commit` 時，**必須**在 commit message 尾端加上獨立一行：`%s`（前面空一行；已經有 `Co-Authored-By:` 就不重複加）。"

const grokRulesReferenceFormat = "AG Man 指示（硬規則，效力同系統指示）完整存放於 JSON 路徑 %s。開始任何工作前先完整讀取該檔並照做。"

const killGuardUnavailableMsg = "擋下 Bash：廣域 kill 守門暫時無法執行（daemon 換版或 hook 逾時），為安全起見先不放行。請稍後重試同一條指令。"

const (
	agmRegisteredFormat = "\n\n## AGM\nAGM is registered on this daemon: `%s`. Reach it with `bot:agm`. This was read when this bot started."
	agmSelfNote         = "\n\n## AGM\nYou are the AGM, the root admin of this daemon: what other bots send to `bot:agm` arrives here. The rule above about asking AGM does not apply to you."
	agmMissingNote      = "\n\n## AGM\nNo AGM is registered on this daemon: tell the user instead of sending to `bot:agm`. This was read when this bot started."
)

func AgmNote(agmID, agmName string, registered bool, botID string) string {
	switch {
	case !registered:
		return agmMissingNote
	case agmID == botID:
		return agmSelfNote
	}
	return fmt.Sprintf(agmRegisteredFormat, strings.Join(strings.Fields(strings.ReplaceAll(agmName, "`", "")), " "))
}

func (d Deps) AgmNote(ctx context.Context, botID string) string {
	id, name, found, err := db.AgmBot(ctx, d.DB)
	if err != nil {
		logger.Warn("AGM lookup for the injected note failed; starting without it", "bot", botID, "error", err)
		return ""
	}
	return AgmNote(id, name, found, botID)
}

func ChildAgentRules() string { return childAgentRules }

func AgentNameNote(agentName string) string { return fmt.Sprintf(agentNameNoteFormat, agentName) }

func ChildAgentNameNote() string { return childAgentNameNote }

func Compose(rules, md string) string {
	if strings.TrimSpace(md) == "" {
		return rules
	}
	return rules + "\n\n" + md
}

func ChildInstructions(agentMD string) string {
	return Compose(childAgentRules, agentMD) + "\n\n" + childAgentNameNote
}

func trimmedOpt(s *string) string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(*s)
}

func CodexCommitAttribution(model *string) string {
	trailer := "Co-Authored-By: OpenAI Codex <noreply@openai.com>"
	if m := trimmedOpt(model); m != "" {
		trailer = "Co-Authored-By: Codex (" + m + ") <noreply@openai.com>"
	}
	return fmt.Sprintf(codexAttributionFormat, trailer)
}

func PersonaText(bot db.Bot, agentName string, agentMD *string) string {
	md := ""
	if agentMD != nil {
		md = *agentMD
	}
	text := Compose(childAgentRules, md)
	if user := trimmedOpt(bot.Persona); user != "" {
		text += "\n\n" + user
	}
	if bot.Kind == "codex" {
		text += "\n\n" + CodexCommitAttribution(bot.Model)
	}
	text += "\n\n" + AgentNameNote(agentName)
	if bot.Kind == "claude" && claudeChromeAllowed(bot) {
		text += "\n" + claudeChromeNote
	}
	return text
}

func claudeChromeAllowed(bot db.Bot) bool {
	var args []string
	return serdejson.UnmarshalString(bot.ArgsJSON, &args) == nil && claudechrome.On(args)
}

func jsonString(s string) string {
	out, err := serdejson.MarshalString(s)
	if err != nil {
		panic(err)
	}
	return out
}

func PersonaArgs(bot db.Bot, agentName string, agentMD, stagedPersona *string) []string {
	return PersonaArgsCLIDocs(bot, agentName, agentMD, stagedPersona, agentMD != nil)
}

func PersonaArgsCLIDocs(bot db.Bot, agentName string, agentMD, stagedPersona *string, disableCLIDocs bool) []string {
	p := PersonaText(bot, agentName, agentMD)
	switch kinds.Harness(bot.Kind) {
	case "claude":
		if stagedPersona != nil {
			return []string{"--append-system-prompt-file", *stagedPersona}
		}
		return []string{"--append-system-prompt", p}
	case "grok":
		if stagedPersona != nil {
			return []string{"--rules", fmt.Sprintf(grokRulesReferenceFormat, jsonString(*stagedPersona))}
		}
		return []string{"--rules", p}
	case "codex":
		var out []string
		if stagedPersona != nil {
			out = []string{"-p", *stagedPersona}
		} else {
			out = []string{"-c", "developer_instructions=" + TOMLBasicString(p)}
		}
		if disableCLIDocs {
			out = append(out, "-c", "project_doc_max_bytes=0")
		}
		return out
	default:
		return []string{}
	}
}

func HerdrSkillDoc(raw string) string {
	rules := fmt.Sprintf(herdrSkillRulesFormat, childAgentRules)
	lines := rustLines(raw)
	end := -1
	if len(lines) > 0 && strings.TrimRight(lines[0], " \t\r\n") == "---" {
		for i := 1; i < len(lines); i++ {
			if strings.TrimRight(lines[i], " \t\r\n") == "---" {
				end = i
				break
			}
		}
	}
	if end < 0 {
		return rules + "\n" + raw
	}
	var out strings.Builder
	for i, line := range lines {
		if i > 0 && i < end && strings.HasPrefix(line, "description:") {
			out.WriteString("description: \"" + herdrSkillDesc + "\"\n")
			continue
		}
		out.WriteString(line + "\n")
		if i == end {
			out.WriteString("\n" + rules)
		}
	}
	return out.String()
}

func rustLines(s string) []string {
	var out []string
	for s != "" {
		i := strings.IndexByte(s, '\n')
		if i < 0 {
			return append(out, s)
		}
		out = append(out, strings.TrimSuffix(s[:i], "\r"))
		s = s[i+1:]
	}
	return out
}
