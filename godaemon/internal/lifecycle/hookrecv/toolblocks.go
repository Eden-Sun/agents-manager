package hookrecv

import (
	"log/slog"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	policyReason            = "PreToolUse hook failed. This hook is configured to block continuation on failure"
	killGuardUnavailableMsg = "擋下 Bash：廣域 kill 守門暫時無法執行（daemon 換版或 hook 逾時），為安全起見先不放行。請稍後重試同一條指令。"
)

type toolBlock struct {
	tool    string
	callID  string
	failure string
	reason  string
}

func scanToolBlocks(tail, turn string) []toolBlock {
	if !strings.Contains(tail, "blocked by PreToolUse hook:") {
		return nil
	}
	calls := map[string]string{}
	var blocks []toolBlock
	for _, line := range lines(tail) {
		row, err := serdejson.DecodeAny(line)
		if err != nil || text(row, "type") != "response_item" {
			continue
		}
		meta, _ := get(row, "metadata")
		if authored, _ := boolAt(meta, "client_authored"); authored {
			continue
		}
		p, _ := get(row, "payload")
		passthrough, _ := get(p, "internal_chat_message_metadata_passthrough")
		if id := str(passthrough, "turn_id"); id == nil || *id != turn {
			continue
		}
		callID, ok := label(p, "call_id")
		if !ok {
			continue
		}
		switch text(p, "type") {
		case "function_call", "custom_tool_call":
			if tool, ok := label(p, "name"); ok {
				calls[callID] = tool
			}
		case "function_call_output", "custom_tool_call_output":
			tool, called := calls[callID]
			if !called {
				continue
			}
			delete(calls, callID)
			if failure, reason, ok := blockReason(text(p, "output")); ok {
				blocks = append(blocks, toolBlock{tool: tool, callID: callID, failure: failure, reason: reason})
			}
		}
	}
	return blocks
}

func LogToolBlocks(tail, turn string, attrs ...any) {
	for _, b := range scanToolBlocks(tail, turn) {
		slog.Warn("codex PreToolUse hook blocked a tool", append([]any{
			"native_turn", turn, "tool", b.tool, "call_id", b.callID, "failure", b.failure, "reason", b.reason,
		}, attrs...)...)
	}
}

func label(v any, key string) (string, bool) {
	s := str(v, key)
	if s == nil || *s == "" || len(*s) > 256 || strings.IndexFunc(*s, unicode.IsControl) >= 0 {
		return "", false
	}
	return *s, true
}

func blockReason(output string) (failure, reason string, ok bool) {
	rest, ok := strings.CutPrefix(output, "Command blocked by PreToolUse hook: ")
	separator := ". Command: "
	if !ok {
		rest, ok = strings.CutPrefix(output, "Tool call blocked by PreToolUse hook: ")
		separator = ". Tool: "
	}
	if !ok {
		return "", "", false
	}
	said, _, ok := strings.Cut(rest, separator)
	if !ok {
		return "", "", false
	}
	if said == policyReason {
		return "hook_failed", policyReason, true
	}
	if all := lines(said); len(all) > 0 && all[len(all)-1] == killGuardUnavailableMsg {
		return "guard_unavailable", killGuardUnavailableMsg, true
	}
	return "", "", false
}
