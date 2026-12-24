package hookrecv

import (
	"fmt"
	"io"
	"log/slog"
	"maps"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/spawnhints"
)

const (
	RelayAnnounceEvent         = "AmRelayAnnounce"
	SpawnClaimEvent            = "AmSpawnClaim"
	ClaimCollisionEvent        = "AmClaimCollisionCheck"
	AgyNotIdleReason           = "agy stop with background work still running"
	maxClaimCollisionTextChars = 500
)

type Type int

const (
	Identity Type = iota + 1
	TurnComplete
	TurnFailed
	UserInterrupt
	StatusLine
	CompactStarting
	CompactEnding
	SubagentEvent
	SpawnHint
	AskAnswered
	RelayAnnounce
	SpawnClaim
	ClaimCollisionCheck
	Ignore
)

var typeNames = map[Type]string{
	Identity: "Identity", TurnComplete: "TurnComplete", TurnFailed: "TurnFailed", UserInterrupt: "UserInterrupt",
	StatusLine: "StatusLine", CompactStarting: "CompactStarting", CompactEnding: "CompactEnding",
	SubagentEvent: "SubagentEvent", SpawnHint: "SpawnHint", AskAnswered: "AskAnswered", RelayAnnounce: "RelayAnnounce",
	SpawnClaim: "SpawnClaim", ClaimCollisionCheck: "ClaimCollisionCheck", Ignore: "Ignore",
}

type HookKind struct {
	Type              Type
	SessionID         *string
	TurnID            *string
	PromptID          *string
	TranscriptPath    *string
	Assistant         *string
	User              *string
	AgentID           *string
	AgentType         *string
	Source            *string
	Model             *string
	ContextWindowSize *int64
	MessagesOmitted   bool

	Reason    FailureReason
	Detail    *string
	QuotaLine *string

	Event   string
	PaneIDs []string
	Ask     *lcaux.AskRecord

	ToBotID     string
	ToRunID     string
	DeliveryID  string
	Text        string
	PaneID      string
	ParentRunID string

	Issue      *uint64
	Title      string
	Child      string
	ChildBotID *string
	ClaimID    *string
	Branch     *string

	Why string
}

func (k HookKind) String() string               { return typeNames[k.Type] }
func (k HookKind) Format(f fmt.State, _ rune)   { _, _ = io.WriteString(f, k.String()) }
func (k HookKind) LogValue() slog.Value         { return slog.StringValue(k.String()) }
func (k HookKind) MarshalJSON() ([]byte, error) { return serdejson.Marshal(k.String()) }
func ignore(why string) HookKind                { return HookKind{Type: Ignore, Why: why} }
func ProviderMatchesKind(provider, kind string) bool {
	return kind == "" || asciiLower(provider) == asciiLower(kinds.Harness(kind))
}

func IsClaimCollision(b HookBody) bool {
	return text(b.Payload, "hook_event_name") == ClaimCollisionEvent
}

func HookSessionID(p any) *string {
	for _, k := range []string{"session_id", "sessionId", "thread-id", "conversationId", "conversation_id"} {
		if s := str(p, k); s != nil {
			return trimmed(s)
		}
	}
	return nil
}

func Classify(provider string, p any) HookKind {
	switch text(p, "hook_event_name") {
	case ClaimCollisionEvent:
		return classifyClaimCollision(p)
	case RelayAnnounceEvent:
		return classifyRelayAnnounce(p)
	case SpawnClaimEvent:
		pane := trimmed(str(p, "pane_id"))
		if pane == nil {
			return ignore("spawn claim without pane_id")
		}
		return HookKind{Type: SpawnClaim, PaneID: *pane, ParentRunID: text(p, "parent_run_id")}
	}
	switch provider {
	case "claude":
		return withModelInfo(classifyClaude(p), p)
	case "codex":
		return classifyCodex(p)
	case "grok":
		return classifyGrok(p)
	case "agy":
		return classifyAgy(p)
	case "muse":
		return classifyMuse(p)
	}
	return ignore("unknown provider " + provider)
}

func classifyClaimCollision(p any) HookKind {
	out := HookKind{Type: ClaimCollisionCheck}
	if v, ok := get(p, "issue"); ok && v != nil {
		n, ok := uintValue(v)
		if !ok {
			return ignore("claim collision without valid issue")
		}
		out.Issue = &n
	}
	title := trimmed(str(p, "title"))
	if title == nil {
		return ignore("claim collision without title")
	}
	child := trimmed(str(p, "child"))
	if child == nil {
		return ignore("claim collision without child")
	}
	out.Title, out.Child = *title, *child
	out.Branch = trimmed(str(p, "branch"))
	out.ChildBotID = trimmed(str(p, "child_bot_id"))
	out.ClaimID = trimmed(str(p, "claim_id"))
	for _, s := range []*string{title, child, out.ChildBotID, out.ClaimID, out.Branch} {
		if s != nil && utf8.RuneCountInString(*s) > maxClaimCollisionTextChars {
			return ignore("claim collision text too long")
		}
	}
	return out
}

func classifyRelayAnnounce(p any) HookKind {
	var fields [4]string
	for i, k := range []string{"to_bot_id", "to_run_id", "delivery_id", "text"} {
		fields[i] = text(p, k)
		if strings.TrimSpace(fields[i]) == "" {
			return ignore("relay announce without stable recipient/delivery ids")
		}
	}
	return HookKind{Type: RelayAnnounce, ToBotID: fields[0], ToRunID: fields[1], DeliveryID: fields[2], Text: fields[3]}
}

func agentFields(t Type, p any) HookKind {
	return HookKind{Type: t, AgentID: str(p, "agent_id"), AgentType: str(p, "agent_type")}
}

func classifyMuse(p any) HookKind {
	if payload, ok := p.(map[string]any); ok {
		payload = maps.Clone(payload)
		muse.Normalize(payload)
		p = payload
	}
	switch event := text(p, "hook_event_name"); event {
	case "SessionStart", "Stop", "StopFailure", "Interrupt":
		return classifyClaude(p)
	default:
		return ignore(event)
	}
}

func classifyClaude(p any) HookKind {
	_, hasEvent := get(p, "hook_event_name")
	_, hasPrompt := get(p, "prompt_id")
	_, hasRaw := get(p, "raw")
	if !hasEvent && !hasPrompt && hasRaw {
		return ignore("unparseable payload (raw)")
	}
	event := str(p, "hook_event_name")
	if event == nil {
		guess := "SessionStart"
		if hasPrompt {
			guess = "Stop"
		}
		event = &guess
	}
	switch *event {
	case "StatusLine":
		return HookKind{Type: StatusLine}
	case "PreCompact":
		return agentFields(CompactStarting, p)
	case "PostCompact":
		return agentFields(CompactEnding, p)
	case "SessionStart":
		k := agentFields(Identity, p)
		k.SessionID, k.TranscriptPath = str(p, "session_id"), str(p, "transcript_path")
		return k
	case "Interrupt":
		if trimmed(str(p, "agent_id")) != nil {
			return ignore("Interrupt from a sub-agent")
		}
		return HookKind{Type: UserInterrupt, SessionID: str(p, "session_id"), PromptID: str(p, "prompt_id"), Source: str(p, "source")}
	case "StopFailure":
		legacy := FailureDetail(p)
		reason, ok := FailureReason(0), false
		if e := trimmed(str(p, "error")); e != nil {
			reason, ok = reasonOfErrorEnum(*e)
		}
		if !ok {
			reason = ClassifyFailure(legacy)
		}
		return HookKind{
			Type: TurnFailed, SessionID: str(p, "session_id"), TurnID: str(p, "prompt_id"),
			TranscriptPath: str(p, "transcript_path"), Reason: reason, Detail: failureText(p, legacy),
			QuotaLine: quotaLineOf(errorSentence(p), trimmed(str(p, "error_details")), legacy),
		}
	case "Stop":
		if active, _ := boolAt(p, "stop_hook_active"); active {
			return ignore("stop_hook_active")
		}
		return HookKind{
			Type: TurnComplete, SessionID: str(p, "session_id"), TurnID: str(p, "prompt_id"),
			TranscriptPath: str(p, "transcript_path"), Assistant: str(p, "last_assistant_message"),
		}
	case "SubagentStart":
		k := agentFields(SubagentEvent, p)
		k.Event = "start"
		return k
	case "SubagentStop":
		k := agentFields(SubagentEvent, p)
		k.Event, k.TranscriptPath = "stop", str(p, "agent_transcript_path")
		return k
	case "PostToolUse":
		if text(p, "tool_name") == "AskUserQuestion" {
			o, _ := p.(map[string]any)
			if rec := lcaux.AskFromPostToolUse(o); rec != nil {
				return HookKind{Type: AskAnswered, Ask: rec}
			}
			return ignore("PostToolUse (AskUserQuestion without a recognisable answer)")
		}
		panes := spawnhints.ExtractPaneIDs(p)
		if len(panes) == 0 {
			return ignore("PostToolUse (not a herdr spawn)")
		}
		return HookKind{Type: SpawnHint, PaneIDs: panes}
	}
	return ignore(*event)
}

func isCodexTitleTurn(user, assistant *string) bool {
	if user != nil {
		return strings.Contains(*user, "single-line task title")
	}
	if assistant == nil {
		return false
	}
	v, err := serdejson.DecodeAny(*assistant)
	if err != nil {
		return false
	}
	o, ok := v.(map[string]any)
	_, titled := o["title"]
	return ok && len(o) == 1 && titled
}

func classifyCodex(p any) HookKind {
	ty := text(p, "type")
	raw, _ := firstOf(p, "hook_event_name", "hookEventName")
	event, _ := raw.(string)
	isStop := asciiLower(event) == "stop"
	isLegacy := ty == "agent-turn-complete"
	if !isStop && !isLegacy {
		if event != "" {
			return ignore(event)
		}
		return ignore(ty)
	}
	if isLegacy {
		var user *string
		if x, _ := get(p, "input-messages"); x != nil {
			if list, ok := x.([]any); ok {
				var parts []string
				for _, item := range list {
					if s, ok := item.(string); ok {
						parts = append(parts, s)
					}
				}
				user = nonEmpty(strings.Join(parts, "\n"))
			}
		}
		assistant := str(p, "last-assistant-message")
		if isCodexTitleTurn(user, assistant) {
			return ignore("codex title-generation turn")
		}
		omitted, _ := boolAt(p, "messages-omitted")
		return HookKind{Type: TurnComplete, SessionID: str(p, "thread-id"), TurnID: str(p, "turn-id"), Assistant: assistant, User: user, MessagesOmitted: omitted}
	}
	if active, _ := boolAt(p, "stop_hook_active", "stopHookActive"); active {
		return ignore("stop_hook_active")
	}
	return HookKind{
		Type:           TurnComplete,
		SessionID:      or(str(p, "session_id"), str(p, "thread-id")),
		TurnID:         or(str(p, "turn_id"), str(p, "turn-id")),
		TranscriptPath: str(p, "transcript_path"),
		Assistant:      or(str(p, "last_assistant_message"), str(p, "last-assistant-message")),
	}
}

func classifyGrok(p any) HookKind {
	either := func(camel, snake string) *string { return or(str(p, camel), str(p, snake)) }
	event := ""
	if e := either("hookEventName", "hook_event_name"); e != nil {
		event = strings.ToLower(*e)
	}
	switch event {
	case "session_start", "sessionstart":
		return HookKind{Type: Identity, SessionID: either("sessionId", "session_id"), TranscriptPath: either("transcriptPath", "transcript_path")}
	case "stop":
		if r := str(p, "reason"); r != nil && *r != "end_turn" {
			return ignore("stop reason " + *r)
		}
		if active, _ := boolAt(p, "stopHookActive", "stop_hook_active"); active {
			return ignore("stop_hook_active")
		}
		return HookKind{
			Type: TurnComplete, SessionID: either("sessionId", "session_id"), TurnID: either("promptId", "prompt_id"),
			TranscriptPath: either("transcriptPath", "transcript_path"), Assistant: either("lastAssistantMessage", "last_assistant_message"),
		}
	}
	return ignore(event)
}

func classifyAgy(p any) HookKind {
	either := func(camel, snake string) *string { return trimmed(or(str(p, camel), str(p, snake))) }
	conv := either("conversationId", "conversation_id")
	path := either("transcriptPath", "transcript_path")
	switch event := asciiLower(text(p, "hookEventName")); event {
	case "sessionstart", "preinvocation":
		return HookKind{Type: Identity, SessionID: conv, TranscriptPath: path}
	case "state":
		return HookKind{Type: StatusLine}
	case "stop":
		reason := text(p, "terminationReason")
		failure := trimmed(str(p, "error"))
		if failure != nil || asciiLower(reason) == "error" {
			detail := or(failure, nonEmpty(reason))
			return HookKind{
				Type: TurnFailed, SessionID: conv, TranscriptPath: path, Reason: ClassifyFailure(detail),
				QuotaLine: quotaLineOf(detail), Detail: detail,
			}
		}
		if idle, ok := boolAt(p, "fullyIdle"); ok && !idle {
			return ignore(AgyNotIdleReason)
		}
		user := or(either("lastUserMessage", "last_user_message"), either("lastUserInput", "last_user_input"))
		return HookKind{Type: TurnComplete, SessionID: conv, TranscriptPath: path, Assistant: str(p, "lastAssistantMessage"), User: user}
	default:
		return ignore("agy event `" + event + "`")
	}
}
