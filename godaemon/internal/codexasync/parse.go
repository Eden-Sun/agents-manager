package codexasync

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const TailBytes int64 = 8 * 1024 * 1024

const (
	askTool     = "request_user_input_async"
	replyTag    = "<send_user_message_question_reply>"
	replyClose  = "</send_user_message_question_reply>"
	queueHeader = "Queued follow-up inputs"
	scanLines   = 40
)

type AsyncQuestion struct {
	CallID  string
	Index   int
	Title   string
	Options []string
}

type AsyncScreen struct {
	Expanded bool
	Count    int
}

func rustLines(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, "\n")
	if parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	for i, p := range parts {
		parts[i] = strings.TrimSuffix(p, "\r")
	}
	return parts
}

func parseUsize(s string) (int, bool) {
	s = strings.TrimPrefix(s, "+")
	if s == "" {
		return 0, false
	}
	n, err := strconv.ParseUint(s, 10, 63)
	if err != nil {
		return 0, false
	}
	return int(n), true
}

func decode(s string) (any, bool) {
	d := json.NewDecoder(strings.NewReader(s))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, false
	}
	if strings.TrimLeft(s[d.InputOffset():], " \t\r\n") != "" {
		return nil, false
	}
	return v, true
}

func field(v any, key string) any {
	if m, ok := v.(map[string]any); ok {
		return m[key]
	}
	return nil
}

func str(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

func asU64(v any) (int, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	u, err := strconv.ParseUint(n.String(), 10, 63)
	if err != nil {
		return 0, false
	}
	return int(u), true
}

func PendingAsyncQuestions(log string) []AsyncQuestion {
	var pending []AsyncQuestion
	for _, line := range rustLines(log) {
		ask := strings.Contains(line, askTool)
		reply := strings.Contains(line, "send_user_message_question_reply")
		ended := strings.Contains(line, "task_complete") || strings.Contains(line, "turn_aborted")
		if !ask && !reply && !ended {
			continue
		}
		entry, ok := decode(line)
		if !ok {
			continue
		}
		kind, _ := str(field(entry, "type"))
		if kind == "event_msg" {
			if t, _ := str(field(field(entry, "payload"), "type")); t == "task_complete" || t == "turn_aborted" {
				pending = pending[:0]
				continue
			}
		}
		if kind != "response_item" {
			continue
		}
		payload := field(entry, "payload")
		if payload == nil {
			continue
		}
		switch t, _ := str(field(payload, "type")); t {
		case "function_call":
			if name, _ := str(field(payload, "name")); name != askTool {
				continue
			}
			callID, _ := str(field(payload, "call_id"))
			raw, _ := str(field(payload, "arguments"))
			args, ok := decode(raw)
			if !ok {
				continue
			}
			questions, ok := field(args, "questions").([]any)
			if !ok {
				continue
			}
			for index, q := range questions {
				title, _ := str(field(q, "title"))
				title = strings.TrimFunc(title, unicode.IsSpace)
				if title == "" || callID == "" || slices.ContainsFunc(pending, func(p AsyncQuestion) bool { return p.CallID == callID && p.Index == index }) {
					continue
				}
				pending = append(pending, AsyncQuestion{CallID: callID, Index: index, Title: title, Options: optionLabels(field(q, "options"))})
			}
		case "message":
			if role, _ := str(field(payload, "role")); role != "user" {
				continue
			}
			content, _ := field(payload, "content").([]any)
			for _, c := range content {
				text, ok := str(field(c, "text"))
				if !ok {
					continue
				}
				for _, item := range answeredItems(text) {
					pending = slices.DeleteFunc(pending, func(p AsyncQuestion) bool { return p.CallID == item.CallID && p.Index == item.Index })
				}
			}
		}
	}
	return pending
}

func optionLabels(v any) []string {
	arr, _ := v.([]any)
	out := []string{}
	for _, o := range arr {
		var s string
		switch o := o.(type) {
		case string:
			s = o
		case map[string]any:
			l, ok := o["label"].(string)
			if !ok {
				continue
			}
			s = l
		default:
			continue
		}
		if s = strings.TrimFunc(s, unicode.IsSpace); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func answeredItems(text string) []AsyncQuestion {
	start := strings.Index(text, replyTag)
	if start < 0 {
		return nil
	}
	body := text[start+len(replyTag):]
	if i := strings.Index(body, replyClose); i >= 0 {
		body = body[:i]
	}
	v, ok := decode(strings.TrimFunc(body, unicode.IsSpace))
	items, isArr := v.([]any)
	if !ok || !isArr {
		return nil
	}
	var out []AsyncQuestion
	for _, item := range items {
		raw, ok := str(field(item, "questionItemId"))
		if !ok {
			continue
		}
		id, ok := decode(raw)
		parts, isArr := id.([]any)
		if !ok || !isArr || len(parts) < 3 {
			continue
		}
		if tool, ok := str(parts[0]); !ok || tool != askTool {
			continue
		}
		call, ok := str(parts[1])
		if !ok {
			continue
		}
		index, ok := asU64(parts[2])
		if !ok {
			continue
		}
		out = append(out, AsyncQuestion{CallID: call, Index: index})
	}
	return out
}

func trim(s string) string { return strings.TrimFunc(s, unicode.IsSpace) }

func ScreenOf(text string) (AsyncScreen, bool) {
	all := rustLines(text)
	lines := make([]string, len(all))
	for i, l := range all {
		lines[i] = trim(l)
	}
	lines = lines[max(0, len(lines)-scanLines):]
	for i := len(lines) - 1; i >= 0; i-- {
		line := lines[i]
		if count, ok := collapsedCount(line); ok {
			for _, next := range lines[i+1:] {
				if next == "" {
					continue
				}
				if strings.HasPrefix(next, "shift+← to answer") || strings.HasPrefix(next, "⇧← to answer") {
					return AsyncScreen{Count: count}, true
				}
				break
			}
		}
		if strings.HasPrefix(line, "enter submit") && (strings.Contains(line, "^] skip") || strings.Contains(line, "⌃] skip")) {
			count := 1
			for j, seen := i-1, 0; j >= 0 && seen < 8; j, seen = j-1, seen+1 {
				if n, ok := ofTotal(lines[j]); ok {
					count = n
					break
				}
			}
			return AsyncScreen{Expanded: true, Count: count}, true
		}
	}
	return AsyncScreen{}, false
}

func collapsedCount(line string) (int, bool) {
	rest, ok := strings.CutPrefix(line, "?")
	if !ok {
		return 0, false
	}
	rest = strings.TrimLeftFunc(rest, unicode.IsSpace)
	num, tail, ok := strings.Cut(rest, " ")
	if !ok {
		return 0, false
	}
	n, ok := parseUsize(num)
	if !ok {
		return 0, false
	}
	tail, ok = strings.CutPrefix(tail, "question")
	if !ok {
		return 0, false
	}
	tail = strings.TrimPrefix(tail, "s")
	if (tail == "" || strings.HasPrefix(tail, " ")) && n > 0 {
		return n, true
	}
	return 0, false
}

func ofTotal(line string) (int, bool) {
	k, n, ok := strings.Cut(line, " of ")
	if !ok {
		return 0, false
	}
	if _, ok := parseUsize(k); !ok {
		return 0, false
	}
	total, ok := parseUsize(n)
	return total, ok && total > 0
}

func squash(s string) string {
	return strings.Join(strings.FieldsFunc(s, unicode.IsSpace), "")
}

func splitPanel(text string) (string, string) {
	lines := rustLines(text)
	head := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if trim(strings.TrimLeft(trim(lines[i]), "•")) == queueHeader {
			head = i
			break
		}
	}
	if head < 0 {
		return text, ""
	}
	tail := lines[head+1:]
	end := slices.IndexFunc(tail, func(l string) bool { return strings.HasPrefix(trim(l), "enter submit") })
	if end < 0 {
		end = len(tail)
	}
	return strings.Join(lines[:head], "\n"), strings.Join(tail[:end], "\n")
}

func normLine(l string) string {
	return squash(strings.TrimLeftFunc(l, func(c rune) bool { return c == '•' || c == '·' || c == '-' || unicode.IsSpace(c) }))
}

func TitleIn(title, text string) bool {
	want := squash(title)
	if want == "" {
		return false
	}
	all := rustLines(text)
	lines := make([]string, len(all))
	for i, l := range all {
		lines[i] = normLine(l)
	}
	for start := range lines {
		acc := ""
		for _, line := range lines[start:] {
			acc += line
			if acc == want {
				return true
			}
			if !strings.HasPrefix(want, acc) {
				break
			}
		}
	}
	return false
}

func PanelTitleIs(title, panel string) bool {
	want := squash(title)
	if want == "" {
		return false
	}
	var lines []string
	for _, l := range rustLines(panel) {
		if l = trim(l); l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) > 0 {
		if _, ok := ofTotal(lines[0]); ok {
			lines = lines[1:]
		}
	}
	acc := ""
	for _, line := range lines {
		acc += squash(line)
		if acc == want {
			return true
		}
		if !strings.HasPrefix(want, acc) {
			return false
		}
	}
	return false
}

func Resolve(pending []AsyncQuestion, screen AsyncScreen, text string) []AsyncQuestion {
	if screen.Expanded {
		_, panel := splitPanel(text)
		out := []AsyncQuestion{}
		for _, q := range pending {
			if PanelTitleIs(q.Title, panel) {
				out = append(out, q)
			}
		}
		return out
	}
	if len(pending) == screen.Count {
		return pending
	}
	return []AsyncQuestion{}
}

type Snapshot struct {
	Screen    AsyncScreen
	Questions []AsyncQuestion
}

func ReasonText(snap Snapshot) string {
	if len(snap.Questions) == 0 {
		return fmt.Sprintf("codex 有 %d 題非同步提問等你回答（終端按 shift+← 展開）", snap.Screen.Count)
	}
	title := strings.Join(strings.FieldsFunc(snap.Questions[0].Title, unicode.IsSpace), " ")
	if utf8.RuneCountInString(title) > 80 {
		title = string([]rune(title)[:80]) + "…"
	}
	if n := len(snap.Questions); n != 1 {
		return fmt.Sprintf("codex 提問等你回答（共 %d 題）：%s", n, title)
	}
	return "codex 提問等你回答：" + title
}
