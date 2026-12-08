package codexrollout

import (
	"slices"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

type ProofKind string

const (
	ProofLegacy ProofKind = "legacy"
	ProofNative ProofKind = "native"
)

type Proof struct {
	Kind    ProofKind
	Outcome *NativeOutcome
}

type NativeOutcomeKind string

const (
	NativeOutcomeReply NativeOutcomeKind = "reply"
	NativeOutcomeEmpty NativeOutcomeKind = "empty"
	NativeOutcomeError NativeOutcomeKind = "error"
)

type NativeOutcome struct {
	Kind     NativeOutcomeKind
	Reply    string
	HasReply bool
	NativeID string
	Message  string
}

func turnEventKind(v any) (string, bool) {
	typ, ok := jsonString(v, "type")
	if !ok || typ != "event_msg" {
		return "", false
	}
	return jsonString(v, "payload", "type")
}

func turnNativeID(v any) (string, bool) {
	id, ok := jsonString(v, "payload", "turn_id")
	if !ok || strings.TrimSpace(id) == "" {
		return "", false
	}
	return id, true
}

func isAbortEvent(kind string, ok bool) bool {
	if !ok {
		return false
	}
	return kind == "task_aborted" || kind == "turn_aborted" || kind == "turn_cancelled"
}

func isNativeBoundaryValue(v any) bool {
	kind, ok := turnEventKind(v)
	if !ok {
		return false
	}
	if kind == "task_started" || isAbortEvent(kind, true) {
		return true
	}
	if kind == "task_complete" {
		_, hasID := jsonAt(v, "payload", "turn_id")
		return hasID
	}
	return false
}

func orderedAfter(lines []string, completed rstime.Time, nativeID string) bool {
	clock := completed
	for _, line := range lines {
		v, ok := decodeJSON(line)
		if !ok {
			return false
		}
		ev, evOK := turnEventKind(v)
		_, userOK := CodexUserText(line)
		if (evOK && (ev == "task_started" || ev == "task_complete")) || isAbortEvent(ev, evOK) || userOK {
			t, ok := jsonTimestamp(v)
			if !ok {
				return false
			}
			if t.Compare(clock) < 0 {
				return false
			}
			clock = t
			if evOK && ev == "task_started" {
				id, idOK := turnNativeID(v)
				if !idOK || id == nativeID {
					return false
				}
			}
			if isAbortEvent(ev, evOK) {
				if id, idOK := turnNativeID(v); idOK && id == nativeID {
					return false
				}
			}
		}
	}
	return true
}

func ForPrompt(lines []string, prompt int, sent []string, since rstime.Time) Proof {
	begin := -1
	for i := prompt - 1; i >= 0; i-- {
		if v, ok := decodeJSON(lines[i]); ok {
			if ev, evOK := turnEventKind(v); evOK && ev == "task_started" {
				begin = i
				break
			}
		}
	}
	if begin < 0 {
		for _, line := range lines[prompt+1:] {
			if v, ok := decodeJSON(line); ok && isNativeBoundaryValue(v) {
				return Proof{Kind: ProofNative}
			}
		}
		return Proof{Kind: ProofLegacy}
	}
	return Proof{Kind: ProofNative, Outcome: provePrompt(lines, begin, prompt, sent, since)}
}

func provePrompt(lines []string, begin, prompt int, sent []string, since rstime.Time) *NativeOutcome {
	var matchedTexts []string
	for index, line := range lines[:prompt+1] {
		text, ok := CodexUserText(line)
		if !ok {
			continue
		}
		if !slices.Contains(sent, text) {
			continue
		}
		v, ok := decodeJSON(line)
		if !ok {
			continue
		}
		t, ok := jsonTimestamp(v)
		if !ok || t.Compare(since) < 0 {
			continue
		}
		if index < begin || slices.Contains(matchedTexts, text) {
			return nil
		}
		matchedTexts = append(matchedTexts, text)
	}
	if len(matchedTexts) == 0 {
		return nil
	}
	start, ok := decodeJSON(lines[begin])
	if !ok {
		return nil
	}
	nativeID, ok := turnNativeID(start)
	if !ok {
		return nil
	}
	clock, ok := jsonTimestamp(start)
	if !ok {
		return nil
	}
	matched := 0
	for _, line := range lines[begin+1 : prompt+1] {
		v, ok := decodeJSON(line)
		if !ok {
			return nil
		}
		ev, evOK := turnEventKind(v)
		if (evOK && (ev == "task_started" || ev == "task_complete")) || isAbortEvent(ev, evOK) {
			return nil
		}
		if text, ok := CodexUserText(line); ok {
			t, ok := jsonTimestamp(v)
			if !ok || t.Compare(clock) < 0 {
				return nil
			}
			clock = t
			if t.Compare(since) >= 0 && slices.Contains(sent, text) {
				matched++
			}
		}
	}
	if matched == 0 {
		return nil
	}
	for offset, line := range lines[prompt+1:] {
		v, ok := decodeJSON(line)
		if !ok {
			continue
		}
		ev, evOK := turnEventKind(v)
		if (evOK && ev == "task_started") || isAbortEvent(ev, evOK) {
			return nil
		}
		if _, ok := CodexUserText(line); ok {
			t, ok := jsonTimestamp(v)
			if !ok || t.Compare(clock) < 0 {
				return nil
			}
			clock = t
		}
		if evOK && ev == "task_complete" {
			id, idOK := turnNativeID(v)
			if !idOK || id != nativeID {
				return nil
			}
			t, ok := jsonTimestamp(v)
			if !ok || t.Compare(clock) < 0 || t.Compare(since) < 0 {
				return nil
			}
			if doneUnix, ok := jsonInt64(v, "payload", "completed_at"); ok {
				done := rstime.Time{Instant: time.Unix(doneUnix, 0).UTC()}
				if done.Compare(clock) < 0 || done.Compare(since) < 0 {
					return nil
				}
			}
			if !orderedAfter(lines[prompt+1+offset+1:], t, nativeID) {
				return nil
			}
			reply, hasReply := nonBlankString(v, "payload", "last_agent_message")
			errObj, hasErrKey := jsonAt(v, "payload", "error")
			hasErr := hasErrKey && errObj != nil
			if !hasErr {
				if hasReply {
					return &NativeOutcome{Kind: NativeOutcomeReply, Reply: reply, HasReply: true}
				}
				return &NativeOutcome{Kind: NativeOutcomeEmpty, NativeID: nativeID}
			}
			errMsg, ok := nonBlankString(errObj, "message")
			if !ok {
				return nil
			}
			return &NativeOutcome{
				Kind:     NativeOutcomeError,
				NativeID: nativeID,
				Message:  errMsg,
				Reply:    reply,
				HasReply: hasReply,
			}
		}
	}
	return nil
}

func ForLatest(lines []string, complete int, since rstime.Time) Proof {
	begin := -1
	for i := complete - 1; i >= 0; i-- {
		if v, ok := decodeJSON(lines[i]); ok {
			if ev, evOK := turnEventKind(v); evOK && ev == "task_started" {
				begin = i
				break
			}
		}
	}
	if begin < 0 {
		for _, line := range lines[complete:] {
			if v, ok := decodeJSON(line); ok && isNativeBoundaryValue(v) {
				return Proof{Kind: ProofNative}
			}
		}
		return Proof{Kind: ProofLegacy}
	}
	reply, ok := proveLatest(lines, begin, complete, since)
	if !ok {
		return Proof{Kind: ProofNative}
	}
	return Proof{
		Kind:    ProofNative,
		Outcome: &NativeOutcome{Kind: NativeOutcomeReply, Reply: reply, HasReply: true},
	}
}

func proveLatest(lines []string, begin, complete int, since rstime.Time) (string, bool) {
	start, ok := decodeJSON(lines[begin])
	if !ok {
		return "", false
	}
	nativeID, ok := turnNativeID(start)
	if !ok {
		return "", false
	}
	clock, ok := jsonTimestamp(start)
	if !ok {
		return "", false
	}
	for offset, line := range lines[begin+1 : complete+1] {
		v, ok := decodeJSON(line)
		if !ok {
			return "", false
		}
		ev, evOK := turnEventKind(v)
		if (evOK && ev == "task_started") || isAbortEvent(ev, evOK) {
			return "", false
		}
		if _, ok := CodexUserText(line); ok {
			t, ok := jsonTimestamp(v)
			if !ok || t.Compare(clock) < 0 {
				return "", false
			}
			clock = t
		}
		if evOK && ev == "task_complete" {
			if begin+1+offset != complete {
				return "", false
			}
			id, idOK := turnNativeID(v)
			t, tOK := jsonTimestamp(v)
			if !idOK || id != nativeID || !tOK || t.Compare(clock) < 0 || t.Compare(since) <= 0 {
				return "", false
			}
			if doneUnix, ok := jsonInt64(v, "payload", "completed_at"); ok {
				done := rstime.Time{Instant: time.Unix(doneUnix, 0).UTC()}
				if done.Compare(clock) < 0 || done.Compare(since) <= 0 {
					return "", false
				}
			}
		}
	}
	for _, line := range lines[complete+1:] {
		v, ok := decodeJSON(line)
		if !ok {
			continue
		}
		ev, evOK := turnEventKind(v)
		_, userOK := CodexUserText(line)
		if (evOK && ev == "task_started") || isAbortEvent(ev, evOK) || userOK {
			return "", false
		}
	}
	v, ok := decodeJSON(lines[complete])
	if !ok {
		return "", false
	}
	return nonBlankString(v, "payload", "last_agent_message")
}

func nonBlankString(v any, keys ...string) (string, bool) {
	s, ok := jsonString(v, keys...)
	if !ok || strings.TrimSpace(s) == "" {
		return "", false
	}
	return s, true
}
