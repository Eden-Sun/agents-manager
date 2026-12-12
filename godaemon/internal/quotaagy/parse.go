package quotaagy

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type Row struct {
	Key   string
	Quota quota.Quota
}

func rustParseF64(s string) (float64, bool) {
	if s == "" || strings.ContainsAny(s, "xX_") {
		return 0, false
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		if ne, ok := err.(*strconv.NumError); !ok || ne.Err != strconv.ErrRange {
			return 0, false
		}
	}
	return v, true
}

func parseRemaining(field string) (float64, bool) {
	t, ok := strings.CutSuffix(strings.TrimSpace(field), "%")
	if !ok {
		return 0, false
	}
	v, ok := rustParseF64(strings.TrimSpace(t))
	if !ok || math.IsInf(v, 0) || math.IsNaN(v) {
		return 0, false
	}
	return v, true
}

func parseReset(text string) *string {
	t := strings.TrimSpace(text)
	var at rstime.Time
	if parsed, ok := rstime.ParseRFC3339(t); ok {
		at = parsed
	} else {
		found := false
		for _, layout := range []string{"2006-01-02 15:04 UTC", "2006-01-02 15:04:05 UTC"} {
			if n, err := time.Parse(layout, t); err == nil {
				at, found = rstime.Time{Instant: n.UTC()}, true
				break
			}
		}
		if !found {
			return nil
		}
	}
	sec, _ := at.Split()
	if sec <= 0 {
		return nil
	}
	s := at.ISOMillis()
	return &s
}

func resetTime(v any) *string {
	s, ok := v.(string)
	if !ok {
		return nil
	}
	return parseReset(s)
}

func QuotaRow(key, now string) Row {
	return Row{Key: key, Quota: quota.Quota{UpdatedAt: now, Source: "agy-usage", Host: "local"}}
}

func textField(v any, fields ...string) string {
	m, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	for _, f := range fields {
		if s, ok := m[f].(string); ok {
			return s
		}
	}
	return ""
}

type usageWindow int

const (
	windowNone usageWindow = iota
	windowFiveHour
	windowSevenDay
)

func windowOfText(description string) usageWindow {
	d := asciiLower(description)
	switch {
	case strings.Contains(d, "weekly") || strings.Contains(d, "week"):
		return windowSevenDay
	case strings.Contains(d, "five_hour") || strings.Contains(d, "five-hour") || strings.Contains(d, "five hour") || strings.Contains(d, "5h"):
		return windowFiveHour
	}
	return windowNone
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

func bucketWindow(bucket any) usageWindow {
	window := asciiLower(textField(bucket, "window", "type"))
	id := asciiLower(textField(bucket, "id", "name", "label", "title"))
	return windowOfText(window + " " + id)
}

func isArgon(group, bucket string) bool {
	return strings.Contains(asciiLower(group), "argon") || strings.Contains(asciiLower(bucket), "argon")
}

func isClaudeGPT(group, bucket string) bool {
	hit := func(s string) bool {
		l := asciiLower(s)
		return strings.Contains(l, "claude") || strings.Contains(l, "gpt")
	}
	return hit(group) || hit(bucket)
}

func get(v any, key string) any {
	m, _ := v.(map[string]any)
	return m[key]
}

func parseGroupUsage(v any, now string) []Row {
	groups, ok := get(get(get(v, "command"), "data"), "groups").([]any)
	if !ok {
		return nil
	}
	var out []Row
	for _, group := range groups {
		groupName := textField(group, "name", "label", "title", "id", "model")
		buckets, ok := get(group, "buckets").([]any)
		if !ok {
			continue
		}
		for _, bucket := range buckets {
			bucketName := textField(bucket, "id", "name", "label", "title", "model")
			argon := isArgon(groupName, bucketName)
			claudeGPT := !argon && isClaudeGPT(groupName, bucketName)
			var slot string
			switch lower := asciiLower(bucketName); {
			case argon:
				if bucketWindow(bucket) == windowSevenDay {
					slot = "argon"
				}
			case claudeGPT:
				slot = "claude_gpt"
			case lower == "gemini-weekly" || lower == "gemini-5h":
				slot = "gemini"
			}
			if slot == "" {
				continue
			}
			window := bucketWindow(bucket)
			if window == windowNone {
				continue
			}
			raw := get(bucket, "remaining_fraction")
			left, ok := asF64(raw)
			if raw != nil && (!ok || math.IsInf(left, 0) || math.IsNaN(left) || left < 0 || left > 1) {
				continue
			}
			if len(out) == 0 {
				out = []Row{QuotaRow("agy", now)}
			}
			if raw == nil {
				continue
			}
			w := &quota.Window{UsedPct: clamp((1-left)*100, 0, 100), ResetsAt: resetTime(get(bucket, "reset_time"))}
			q := &out[0].Quota
			switch {
			case slot == "argon":
				q.ArgonWeekly = w
			case slot == "claude_gpt" && window == windowFiveHour:
				q.ClaudeGPTFiveHour = w
			case slot == "claude_gpt" && window == windowSevenDay:
				q.ClaudeGPTWeekly = w
			case slot == "gemini" && window == windowFiveHour:
				q.FiveHour = w
			case slot == "gemini" && window == windowSevenDay:
				q.SevenDay = w
			}
		}
	}
	return out
}

func asF64(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case json.Number:
		f, err := strconv.ParseFloat(string(n), 64)
		if err != nil {
			if ne, ok := err.(*strconv.NumError); !ok || ne.Err != strconv.ErrRange {
				return 0, false
			}
		}
		return f, true
	}
	return 0, false
}

func clamp(v, lo, hi float64) float64 {
	return math.Min(math.Max(v, lo), hi)
}

type textRowOut struct {
	group, label string
	left         *float64
	resetsAt     *string
}

func unknownRemaining(words []string) (int, int) {
	for i := 0; i+2 < len(words); i++ {
		if strings.EqualFold(words[i], "quota") && strings.EqualFold(words[i+1], "info") && strings.EqualFold(words[i+2], "unavailable") {
			return i, 3
		}
	}
	for i := 0; i+1 < len(words); i++ {
		if strings.EqualFold(words[i+1], "remaining") {
			if _, err := strconv.ParseUint(strings.ReplaceAll(words[i], ",", ""), 10, 64); err == nil {
				return i, 2
			}
		}
	}
	return -1, 0
}

func textRow(line string) (textRowOut, bool) {
	var cols []string
	if strings.Contains(line, "\t") {
		for _, c := range strings.Split(line, "\t") {
			cols = append(cols, strings.TrimSpace(c))
		}
	} else {
		for _, c := range strings.Split(line, "  ") {
			if c = strings.TrimSpace(c); c != "" {
				cols = append(cols, c)
			}
		}
	}
	if len(cols) == 0 {
		return textRowOut{}, false
	}
	words := strings.Fields(strings.Join(cols[1:], " "))
	at, width := -1, 1
	var left *float64
	for i, w := range words {
		if pct, ok := parseRemaining(w); ok {
			at, left = i, &pct
			break
		}
	}
	if at < 0 {
		at, width = unknownRemaining(words)
		if at < 0 {
			return textRowOut{}, false
		}
	}
	var resetsAt *string
	for j := at + width; j < len(words); j++ {
		if r := parseReset(words[j]); r != nil {
			resetsAt = r
			break
		}
		if r := parseReset(strings.Join(words[j:min(j+3, len(words))], " ")); r != nil {
			resetsAt = r
			break
		}
	}
	return textRowOut{group: cols[0], label: strings.Join(words[:at], " "), left: left, resetsAt: resetsAt}, true
}

func rustLines(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, "\n")
	if strings.HasSuffix(s, "\n") {
		parts = parts[:len(parts)-1]
	}
	for i, p := range parts {
		parts[i] = strings.TrimSuffix(p, "\r")
	}
	return parts
}

func parseRows(text, now string) []Row {
	row := QuotaRow("agy", now)
	q := &row.Quota
	any := false
	for _, line := range rustLines(text) {
		r, ok := textRow(line)
		if !ok {
			continue
		}
		claudeGPT := isClaudeGPT(r.group, "")
		if !claudeGPT && !strings.Contains(asciiLower(r.group), "gemini") {
			continue
		}
		window := windowOfText(r.label)
		if window == windowNone {
			continue
		}
		any = true
		if r.left == nil {
			continue
		}
		w := &quota.Window{UsedPct: clamp(100-*r.left, 0, 100), ResetsAt: r.resetsAt}
		switch {
		case claudeGPT && window == windowFiveHour && q.ClaudeGPTFiveHour == nil:
			q.ClaudeGPTFiveHour = w
		case claudeGPT && window == windowSevenDay && q.ClaudeGPTWeekly == nil:
			q.ClaudeGPTWeekly = w
		case !claudeGPT && window == windowFiveHour && q.FiveHour == nil:
			q.FiveHour = w
		case !claudeGPT && window == windowSevenDay && q.SevenDay == nil:
			q.SevenDay = w
		}
	}
	if !any {
		return nil
	}
	return []Row{row}
}

func parseLegacyUsage(v any, now string) []Row {
	resp, ok := get(v, "response").(string)
	if !ok {
		return nil
	}
	return parseRows(resp, now)
}

func ParseUsage(stdout string) []Row {
	now := db.Now()
	v, err := serdejson.DecodeAny(strings.TrimSpace(stdout))
	if err != nil {
		return parseRows(stdout, now)
	}
	if rows := parseGroupUsage(v, now); len(rows) > 0 {
		return rows
	}
	return parseLegacyUsage(v, now)
}
