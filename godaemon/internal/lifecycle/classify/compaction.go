package classify

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

var (
	idleNote    = db.CompactNotePrefixes[0]
	autoNote    = db.CompactNotePrefixes[1]
	manualNote  = db.CompactNotePrefixes[2]
	unknownNote = db.CompactNotePrefixes[3]
)

type CompactInfo struct {
	Trigger    string
	Idle       bool
	PreTokens  *int64
	PostTokens *int64
}

func Carried(payload any) *CompactInfo {
	c, ok := member(payload, "agm_compact").(map[string]any)
	if !ok {
		return nil
	}
	trigger, _ := str(member(c, "trigger"))
	idle, _ := boolean(member(c, "idle"))
	return &CompactInfo{
		Trigger:    trigger,
		Idle:       idle,
		PreTokens:  optI64(member(c, "pre_tokens")),
		PostTokens: optI64(member(c, "post_tokens")),
	}
}

func FromTranscriptTail(text string) *CompactInfo {
	var found *CompactInfo
	for _, line := range lines(text) {
		v, ok := parseValue(line)
		if !ok {
			continue
		}
		if typ, _ := str(member(v, "type")); typ != "system" {
			continue
		}
		if subtype, _ := str(member(v, "subtype")); subtype == "compact_boundary" {
			m := member(v, "compactMetadata")
			trigger, _ := str(member(m, "trigger"))
			found = &CompactInfo{
				Trigger:    trigger,
				PreTokens:  optI64(member(m, "preTokens")),
				PostTokens: optI64(member(m, "postTokens")),
			}
		} else if found != nil {
			if content, _ := str(member(v, "content")); strings.HasPrefix(content, "Compacted while idle") {
				found.Idle = true
			}
		}
	}
	return found
}

func tokens(n int64) string {
	if n >= 1000 {
		return fmt.Sprintf("%dK", (n+500)/1000)
	}
	return strconv.FormatInt(n, 10)
}

func NoteText(info *CompactInfo) string {
	if info == nil {
		return unknownNote + "。"
	}
	head := unknownNote
	switch {
	case info.Idle:
		head = idleNote
	case info.Trigger == "manual":
		head = manualNote
	case info.Trigger == "auto":
		head = autoNote
	}
	switch {
	case info.PreTokens != nil && info.PostTokens != nil:
		return head + "：" + tokens(*info.PreTokens) + " tokens → 摘要 " + tokens(*info.PostTokens) + " tokens"
	case info.PreTokens != nil:
		return head + "：" + tokens(*info.PreTokens) + " tokens → 摘要"
	}
	return head + "。"
}

func IsScreenNotice(text string) bool {
	var ls []string
	for _, l := range lines(text) {
		if t := strings.TrimSpace(l); t != "" {
			ls = append(ls, t)
		}
	}
	restored := func(l string) bool {
		return strings.HasPrefix(l, "Referenced file ") ||
			(strings.HasPrefix(l, "Read ") && strings.HasSuffix(l, " lines)")) ||
			strings.HasPrefix(l, "Loaded ")
	}
	if utf8.RuneCountInString(text) > 2000 {
		return false
	}
	anyCompacted := false
	for _, l := range ls {
		if strings.Contains(strings.ToLower(l), "compacted") {
			anyCompacted = true
		}
	}
	if !anyCompacted {
		return false
	}
	for _, l := range ls {
		if !(strings.Contains(strings.ToLower(l), "compacted") || restored(l)) {
			return false
		}
	}
	return true
}

func CodexWaitingForReply(log, deliveredAt string) bool {
	since, ok := rstime.ParseRFC3339(deliveredAt)
	if !ok {
		return false
	}
	pending := false
	for _, line := range lines(log) {
		v, ok := parseValue(line)
		if !ok {
			continue
		}
		ts, ok := str(member(v, "timestamp"))
		if !ok {
			continue
		}
		at, ok := rstime.ParseRFC3339(ts)
		if !ok || at.Compare(since) < 0 {
			continue
		}
		typ, _ := str(member(v, "type"))
		switch typ {
		case "compacted":
			pending = true
		case "response_item":
			if role, _ := str(pointer(v, "payload", "role")); role == "assistant" {
				pending = false
			}
		case "event_msg":
			if pt, _ := str(pointer(v, "payload", "type")); pt == "agent_message" {
				pending = false
			}
		}
	}
	return pending
}
