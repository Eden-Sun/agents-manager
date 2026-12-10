package quota

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const (
	AgyPoll        = 60 * time.Second
	agyUsageSource = "agy-usage"
)

func AgyQuotaRow(now string) Quota {
	return Quota{UpdatedAt: now, Source: agyUsageSource, Host: LocalHost}
}

func parseRemaining(field string) (float64, bool) {
	t, ok := strings.CutSuffix(strings.TrimSpace(field), "%")
	if !ok {
		return 0, false
	}
	t = strings.TrimSpace(t)
	if strings.ContainsAny(t, "xX_pP") {
		return 0, false
	}
	v, err := strconv.ParseFloat(t, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}

func parseAgyReset(text string) *string {
	t := strings.TrimSpace(text)
	var at time.Time
	if r, ok := rstime.ParseRFC3339(t); ok {
		at = r.Instant.UTC()
	} else {
		found := false
		for _, layout := range []string{"2006-01-02 15:04 UTC", "2006-01-02 15:04:05 UTC"} {
			if v, err := time.Parse(layout, t); err == nil {
				at, found = v.UTC(), true
				break
			}
		}
		if !found {
			return nil
		}
	}
	if at.Unix() <= 0 {
		return nil
	}
	s := FormatTime(at)
	return &s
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
	windowFive
	windowWeek
)

func windowOfText(description string) usageWindow {
	d := asciiLowerStr(description)
	switch {
	case strings.Contains(d, "weekly") || strings.Contains(d, "week"):
		return windowWeek
	case strings.Contains(d, "five_hour") || strings.Contains(d, "five-hour") || strings.Contains(d, "five hour") || strings.Contains(d, "5h"):
		return windowFive
	}
	return windowNone
}

func bucketWindow(bucket any) usageWindow {
	window := asciiLowerStr(textField(bucket, "window", "type"))
	id := asciiLowerStr(textField(bucket, "id", "name", "label", "title"))
	return windowOfText(window + " " + id)
}

func isArgon(group, bucket string) bool {
	return strings.Contains(asciiLowerStr(group), "argon") || strings.Contains(asciiLowerStr(bucket), "argon")
}

func isClaudeGPT(group, bucket string) bool {
	hit := func(s string) bool {
		l := asciiLowerStr(s)
		return strings.Contains(l, "claude") || strings.Contains(l, "gpt")
	}
	return hit(group) || hit(bucket)
}

func parseGroupUsage(v any, now string) (Quota, bool) {
	groups, ok := jsonPath(v, "command", "data", "groups").([]any)
	if !ok {
		return Quota{}, false
	}
	var row *Quota
	for _, group := range groups {
		groupName := textField(group, "name", "label", "title", "id", "model")
		buckets, ok := jsonPath(group, "buckets").([]any)
		if !ok {
			continue
		}
		for _, bucket := range buckets {
			bucketName := textField(bucket, "id", "name", "label", "title", "model")
			argon := isArgon(groupName, bucketName)
			claudeGPT := !argon && isClaudeGPT(groupName, bucketName)
			slot := ""
			switch {
			case argon:
				if bucketWindow(bucket) == windowWeek {
					slot = "argon"
				}
			case claudeGPT:
				slot = "claude_gpt"
			default:
				if n := asciiLowerStr(bucketName); n == "gemini-weekly" || n == "gemini-5h" {
					slot = "gemini"
				}
			}
			if slot == "" {
				continue
			}
			window := bucketWindow(bucket)
			if window == windowNone {
				continue
			}
			left, ok := jsonPath(bucket, "remaining_fraction").(float64)
			if !ok || left < 0 || left > 1 {
				continue
			}
			w := &Window{UsedPct: min(max((1-left)*100, 0), 100)}
			if s, ok := jsonPath(bucket, "reset_time").(string); ok {
				w.ResetsAt = parseAgyReset(s)
			}
			if row == nil {
				r := AgyQuotaRow(now)
				row = &r
			}
			switch {
			case slot == "argon":
				row.ArgonWeekly = w
			case slot == "claude_gpt" && window == windowFive:
				row.ClaudeGPTFiveHour = w
			case slot == "claude_gpt" && window == windowWeek:
				row.ClaudeGPTWeekly = w
			case slot == "gemini" && window == windowFive:
				row.FiveHour = w
			case slot == "gemini" && window == windowWeek:
				row.SevenDay = w
			}
		}
	}
	if row == nil {
		return Quota{}, false
	}
	return *row, true
}

type agyTextRow struct {
	group, label string
	left         float64
	resets       *string
}

func parseAgyTextRow(line string) (agyTextRow, bool) {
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
		return agyTextRow{}, false
	}
	words := strings.Fields(strings.Join(cols[1:], " "))
	at := -1
	for i, w := range words {
		if _, ok := parseRemaining(w); ok {
			at = i
			break
		}
	}
	if at < 0 {
		return agyTextRow{}, false
	}
	left, _ := parseRemaining(words[at])
	var resets *string
	for j := at + 1; j < len(words) && resets == nil; j++ {
		if r := parseAgyReset(words[j]); r != nil {
			resets = r
			break
		}
		resets = parseAgyReset(strings.Join(words[j:min(j+3, len(words))], " "))
	}
	return agyTextRow{group: cols[0], label: strings.Join(words[:at], " "), left: left, resets: resets}, true
}

func parseAgyRows(text, now string) (Quota, bool) {
	row := AgyQuotaRow(now)
	any := false
	for _, line := range screenLines(text) {
		r, ok := parseAgyTextRow(line)
		if !ok {
			continue
		}
		claudeGPT := isClaudeGPT(r.group, "")
		if !claudeGPT && !strings.Contains(asciiLowerStr(r.group), "gemini") {
			continue
		}
		window := windowOfText(r.label)
		if window == windowNone {
			continue
		}
		w := &Window{UsedPct: min(max(100-r.left, 0), 100), ResetsAt: r.resets}
		switch {
		case claudeGPT && window == windowFive && row.ClaudeGPTFiveHour == nil:
			row.ClaudeGPTFiveHour, any = w, true
		case claudeGPT && window == windowWeek && row.ClaudeGPTWeekly == nil:
			row.ClaudeGPTWeekly, any = w, true
		case !claudeGPT && window == windowFive && row.FiveHour == nil:
			row.FiveHour, any = w, true
		case !claudeGPT && window == windowWeek && row.SevenDay == nil:
			row.SevenDay, any = w, true
		}
	}
	return row, any
}

func ParseAgyUsage(stdout string) (Quota, bool) {
	now := NowString()
	var v any
	if json.Unmarshal([]byte(strings.TrimSpace(stdout)), &v) == nil {
		if q, ok := parseGroupUsage(v, now); ok {
			return q, true
		}
		if s, ok := jsonPath(v, "response").(string); ok {
			return parseAgyRows(s, now)
		}
		return Quota{}, false
	}
	return parseAgyRows(stdout, now)
}
