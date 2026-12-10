package codexasync

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"unicode"
)

const (
	TailBytes   = int64(8 * 1024 * 1024)
	askTool     = "request_user_input_async"
	replyTag    = "<send_user_message_question_reply>"
	replyEnd    = "</send_user_message_question_reply>"
	queueHeader = "Queued follow-up inputs"
	screenScan  = 40
)

type Question struct {
	CallID  string
	Index   int
	Title   string
	Options []string
}

type Screen struct {
	Expanded bool
	Count    int
}

func lines(s string) []string {
	if s == "" {
		return nil
	}
	out := strings.Split(s, "\n")
	if out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	for i, l := range out {
		out[i] = strings.TrimSuffix(l, "\r")
	}
	return out
}

func decode(s string) (any, bool) {
	d := json.NewDecoder(bytes.NewReader([]byte(s)))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, false
	}
	if _, err := d.Token(); err == nil {
		return nil, false
	}
	return v, true
}

func obj(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func str(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

func PendingQuestions(log string) []Question {
	var pending []Question
	for _, line := range lines(log) {
		ask := strings.Contains(line, askTool)
		reply := strings.Contains(line, "send_user_message_question_reply")
		ended := strings.Contains(line, "task_complete") || strings.Contains(line, "turn_aborted")
		if !ask && !reply && !ended {
			continue
		}
		v, ok := decode(line)
		if !ok {
			continue
		}
		entry := obj(v)
		typ, _ := str(entry["type"])
		payload, hasPayload := entry["payload"]
		ptype, _ := str(obj(payload)["type"])
		if typ == "event_msg" && (ptype == "task_complete" || ptype == "turn_aborted") {
			pending = nil
			continue
		}
		if typ != "response_item" || !hasPayload {
			continue
		}
		p := obj(payload)
		switch ptype {
		case "function_call":
			if name, _ := str(p["name"]); name != askTool {
				continue
			}
			callID, _ := str(p["call_id"])
			argText, ok := str(p["arguments"])
			if !ok {
				continue
			}
			args, ok := decode(argText)
			if !ok {
				continue
			}
			questions, ok := obj(args)["questions"].([]any)
			if !ok {
				continue
			}
			for index, q := range questions {
				t, _ := str(obj(q)["title"])
				title := strings.TrimSpace(t)
				if title == "" || callID == "" || has(pending, callID, index) {
					continue
				}
				pending = append(pending, Question{CallID: callID, Index: index, Title: title, Options: optionLabels(obj(q)["options"])})
			}
		case "message":
			if role, _ := str(p["role"]); role != "user" {
				continue
			}
			content, _ := p["content"].([]any)
			for _, c := range content {
				text, ok := str(obj(c)["text"])
				if !ok {
					continue
				}
				for _, a := range answeredItems(text) {
					kept := pending[:0]
					for _, q := range pending {
						if q.CallID != a.CallID || q.Index != a.Index {
							kept = append(kept, q)
						}
					}
					pending = kept
				}
			}
		}
	}
	return pending
}

func has(pending []Question, callID string, index int) bool {
	for _, p := range pending {
		if p.CallID == callID && p.Index == index {
			return true
		}
	}
	return false
}

func optionLabels(v any) []string {
	arr, _ := v.([]any)
	out := []string{}
	for _, o := range arr {
		var s string
		switch t := o.(type) {
		case string:
			s = strings.TrimSpace(t)
		case map[string]any:
			l, ok := str(t["label"])
			if !ok {
				continue
			}
			s = strings.TrimSpace(l)
		default:
			continue
		}
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func parseUsize(s string) (int, bool) {
	s = strings.TrimPrefix(s, "+")
	n, err := strconv.ParseUint(s, 10, 63)
	if err != nil {
		return 0, false
	}
	return int(n), true
}

func numberUsize(v any) (int, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	u, err := strconv.ParseUint(string(n), 10, 63)
	return int(u), err == nil
}

func answeredItems(text string) []Question {
	start := strings.Index(text, replyTag)
	if start < 0 {
		return nil
	}
	body := text[start+len(replyTag):]
	if i := strings.Index(body, replyEnd); i >= 0 {
		body = body[:i]
	}
	v, ok := decode(strings.TrimSpace(body))
	items, isArr := v.([]any)
	if !ok || !isArr {
		return nil
	}
	var out []Question
	for _, item := range items {
		idText, ok := str(obj(item)["questionItemId"])
		if !ok {
			continue
		}
		id, ok := decode(idText)
		parts, isArr := id.([]any)
		if !ok || !isArr || len(parts) < 1 {
			continue
		}
		if tool, _ := str(parts[0]); tool != askTool || len(parts) < 3 {
			continue
		}
		callID, ok := str(parts[1])
		if !ok {
			continue
		}
		index, ok := numberUsize(parts[2])
		if !ok {
			continue
		}
		out = append(out, Question{CallID: callID, Index: index})
	}
	return out
}

func AsyncScreen(text string) (Screen, bool) {
	all := lines(text)
	for i := range all {
		all[i] = strings.TrimSpace(all[i])
	}
	ls := all[max(len(all)-screenScan, 0):]
	for i := len(ls) - 1; i >= 0; i-- {
		line := ls[i]
		if count, ok := collapsedCount(line); ok {
			for _, l := range ls[i+1:] {
				if l == "" {
					continue
				}
				if strings.HasPrefix(l, "shift+← to answer") || strings.HasPrefix(l, "⇧← to answer") {
					return Screen{Count: count}, true
				}
				break
			}
		}
		if strings.HasPrefix(line, "enter submit") && (strings.Contains(line, "^] skip") || strings.Contains(line, "⌃] skip")) {
			count := 1
			for j, taken := i-1, 0; j >= 0 && taken < 8; j, taken = j-1, taken+1 {
				if n, ok := ofTotal(ls[j]); ok {
					count = n
					break
				}
			}
			return Screen{Expanded: true, Count: count}, true
		}
	}
	return Screen{}, false
}

func collapsedCount(line string) (int, bool) {
	rest, ok := strings.CutPrefix(line, "?")
	if !ok {
		return 0, false
	}
	rest = strings.TrimLeftFunc(rest, unicode.IsSpace)
	ns, tail, ok := strings.Cut(rest, " ")
	if !ok {
		return 0, false
	}
	n, ok := parseUsize(ns)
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

func squash(s string) string { return strings.Join(strings.Fields(s), "") }

func splitPanel(text string) (string, string) {
	ls := lines(text)
	head := -1
	for i := len(ls) - 1; i >= 0; i-- {
		if strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(ls[i]), "•")) == queueHeader {
			head = i
			break
		}
	}
	if head < 0 {
		return text, ""
	}
	tail := ls[head+1:]
	end := len(tail)
	for i, l := range tail {
		if strings.HasPrefix(strings.TrimSpace(l), "enter submit") {
			end = i
			break
		}
	}
	return strings.Join(ls[:head], "\n"), strings.Join(tail[:end], "\n")
}

func normLine(l string) string {
	return squash(strings.TrimLeftFunc(l, func(c rune) bool { return c == '•' || c == '·' || c == '-' || unicode.IsSpace(c) }))
}

func TitleIn(title, text string) bool {
	want := squash(title)
	if want == "" {
		return false
	}
	ls := lines(text)
	norm := make([]string, len(ls))
	for i, l := range ls {
		norm[i] = normLine(l)
	}
	for start := range norm {
		acc := ""
		for _, l := range norm[start:] {
			acc += l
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
	var ls []string
	for _, l := range lines(panel) {
		if t := strings.TrimSpace(l); t != "" {
			ls = append(ls, t)
		}
	}
	if len(ls) > 0 {
		if _, ok := ofTotal(ls[0]); ok {
			ls = ls[1:]
		}
	}
	acc := ""
	for _, l := range ls {
		acc += squash(l)
		if acc == want {
			return true
		}
		if !strings.HasPrefix(want, acc) {
			return false
		}
	}
	return false
}

func Resolve(pending []Question, screen Screen, text string) []Question {
	if screen.Expanded {
		_, panel := splitPanel(text)
		var out []Question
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
	return nil
}
