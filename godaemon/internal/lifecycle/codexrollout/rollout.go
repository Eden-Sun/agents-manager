package codexrollout

import (
	"slices"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const DeliverySlackSecs int64 = 5

func CodexUserText(line string) (string, bool) {
	if !strings.Contains(line, "response_item") {
		return "", false
	}
	v, ok := decodeJSON(line)
	if !ok {
		return "", false
	}
	if typ, ok := jsonString(v, "type"); !ok || typ != "response_item" {
		return "", false
	}
	payload, ok := jsonAt(v, "payload")
	if !ok {
		return "", false
	}
	if pt, ok := jsonString(payload, "type"); !ok || pt != "message" {
		return "", false
	}
	if role, ok := jsonString(payload, "role"); !ok || role != "user" {
		return "", false
	}
	parts, ok := jsonArray(payload, "content")
	if !ok || len(parts) == 0 {
		return "", false
	}
	texts := make([]string, 0, len(parts))
	for _, part := range parts {
		pt, ok := jsonString(part, "type")
		if !ok || pt != "input_text" {
			return "", false
		}
		if text, ok := jsonString(part, "text"); ok {
			texts = append(texts, text)
		}
	}
	return strings.Join(texts, "\n"), true
}

func IsTurnPromptCandidate(line string, sent []string, since rstime.Time) bool {
	text, ok := CodexUserText(line)
	if !ok || !slices.Contains(sent, text) {
		return false
	}
	v, ok := decodeJSON(line)
	if !ok {
		return false
	}
	at, ok := jsonTimestamp(v)
	return ok && at.Compare(since) >= 0
}

func IsTaskCompleteCandidate(line string, since rstime.Time) bool {
	v, ok := decodeJSON(line)
	if !ok {
		return false
	}
	ev, evOK := turnEventKind(v)
	if !evOK || ev != "task_complete" {
		return false
	}
	if at, ok := jsonTimestamp(v); ok {
		return at.Compare(since) > 0
	}
	if completedAt, ok := jsonInt64(v, "payload", "completed_at"); ok {
		sinceSec, _ := since.Split()
		return completedAt > sinceSec
	}
	return false
}

func CodexReplyForTurn(log string, sent []string, sinceISO string) (string, bool) {
	out, ok := CodexOutcomeForTurn(log, sent, sinceISO)
	if !ok {
		return "", false
	}
	switch out.Kind {
	case NativeOutcomeReply:
		return out.Reply, true
	case NativeOutcomeError:
		if out.HasReply {
			return out.Reply, true
		}
		return "", false
	case NativeOutcomeEmpty:
		return "", false
	default:
		return "", false
	}
}

func CodexOutcomeForTurn(log string, sent []string, sinceISO string) (NativeOutcome, bool) {
	since, ok := rstime.ParseRFC3339(sinceISO)
	if !ok {
		return NativeOutcome{}, false
	}
	lines := splitLines(log)
	start := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if IsTurnPromptCandidate(lines[i], sent, since) {
			start = i
			break
		}
	}
	if start < 0 {
		return NativeOutcome{}, false
	}
	proof := ForPrompt(lines, start, sent, since)
	if proof.Kind == ProofNative {
		if proof.Outcome == nil {
			return NativeOutcome{}, false
		}
		return *proof.Outcome, true
	}

	var reply string
	var hasReply bool
	tcOffset := -1
	sinceSec, _ := since.Split()
	for idx, line := range lines[start+1:] {
		if _, ok := CodexUserText(line); ok {
			return NativeOutcome{}, false
		}
		v, ok := decodeJSON(line)
		if !ok {
			continue
		}
		ev, evOK := turnEventKind(v)
		if !evOK || ev != "task_complete" {
			continue
		}
		if at, ok := jsonTimestamp(v); ok && at.Compare(since) < 0 {
			return NativeOutcome{}, false
		}
		if completedAt, ok := jsonInt64(v, "payload", "completed_at"); ok && completedAt < sinceSec {
			return NativeOutcome{}, false
		}
		reply, hasReply = nonBlankString(v, "payload", "last_agent_message")
		tcOffset = idx
		break
	}
	if tcOffset < 0 {
		return NativeOutcome{}, false
	}
	for _, line := range lines[start+1+tcOffset+1:] {
		if _, ok := CodexUserText(line); ok {
			return NativeOutcome{}, false
		}
	}
	if hasReply {
		return NativeOutcome{Kind: NativeOutcomeReply, Reply: reply, HasReply: true}, true
	}
	return NativeOutcome{Kind: NativeOutcomeEmpty}, true
}

func TurnSince(createdAt string, deliveredAt *string) string {
	if deliveredAt == nil {
		return createdAt
	}
	created, ok1 := rstime.ParseRFC3339(createdAt)
	delivered, ok2 := rstime.ParseRFC3339(*deliveredAt)
	if !ok1 || !ok2 {
		return createdAt
	}
	shifted := delivered.Add(-time.Duration(DeliverySlackSecs) * time.Second)
	if created.Compare(shifted) >= 0 {
		return created.ISOMillis()
	}
	return shifted.ISOMillis()
}

func CodexLatestReplySince(log string, sinceISO string) (string, bool) {
	since, ok := rstime.ParseRFC3339(sinceISO)
	if !ok {
		return "", false
	}
	lines := splitLines(log)
	pos := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if IsTaskCompleteCandidate(lines[i], since) {
			pos = i
			break
		}
	}
	if pos < 0 {
		return "", false
	}
	proof := ForLatest(lines, pos, since)
	if proof.Kind == ProofNative {
		if proof.Outcome == nil {
			return "", false
		}
		switch proof.Outcome.Kind {
		case NativeOutcomeReply:
			return proof.Outcome.Reply, true
		case NativeOutcomeError:
			if proof.Outcome.HasReply {
				return proof.Outcome.Reply, true
			}
			return "", false
		case NativeOutcomeEmpty:
			return "", false
		default:
			return "", false
		}
	}
	for _, line := range lines[pos+1:] {
		if _, ok := CodexUserText(line); ok {
			return "", false
		}
	}
	v, ok := decodeJSON(lines[pos])
	if !ok {
		return "", false
	}
	return nonBlankString(v, "payload", "last_agent_message")
}
