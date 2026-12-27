package codexreset

import (
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/launchrev"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	Source = "https://codex-reset.com/"

	maxPosts       = 200
	maxIDBytes     = 160
	maxTextRunes   = 280
	maxSeen        = 1000
	futureSkew     = 5 * time.Minute
	freshEarliest  = -300
	freshLatest    = 90 * 60
	resetText      = "Codex 全域重置已確認；個人額度請以 /status 為準"
	upcomingText   = "Codex 有重置預告，尚未確認生效；請查看公告來源"
	resetPrefix    = "reset:"
	upcomingPrefix = "upcoming:"
)

type State struct {
	Initialized bool      `json:"initialized"`
	Seen        []string  `json:"seen"`
	Snapshot    *Snapshot `json:"snapshot"`
}

type Window struct {
	TargetAt string `json:"target_at"`
	Kind     string `json:"kind"`
}

type Snapshot struct {
	UpcomingWindow  *Window `json:"upcoming_window"`
	Source          string  `json:"source"`
	CheckedAt       string  `json:"checked_at"`
	SourceUpdatedAt string  `json:"source_updated_at"`
	LastResetAt     *string `json:"last_reset_at"`
	Upcoming        bool    `json:"upcoming"`
	Latest          *News   `json:"latest"`
	Notice          *News   `json:"notice"`
}

type News struct {
	ID   string `json:"id"`
	At   string `json:"at"`
	Text string `json:"text"`
	URL  string `json:"url"`
}

func (n *News) view() any {
	if n == nil {
		return nil
	}
	return map[string]any{"id": n.ID, "at": n.At, "text": n.Text, "url": n.URL}
}

func (s *Snapshot) view() map[string]any {
	var lastReset, window any
	if w := s.UpcomingWindow; w != nil {
		window = map[string]any{"target_at": w.TargetAt, "kind": w.Kind}
	}
	if s.LastResetAt != nil {
		lastReset = *s.LastResetAt
	}
	return map[string]any{
		"source": s.Source, "checked_at": s.CheckedAt, "source_updated_at": s.SourceUpdatedAt,
		"upcoming_window": window, "last_reset_at": lastReset, "upcoming": s.Upcoming, "latest": s.Latest.view(), "notice": s.Notice.view(),
	}
}

func field(v any, key string) any {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	return m[key]
}

func timestamp(v any) (rstime.Time, bool) {
	s, ok := v.(string)
	if !ok {
		return rstime.Time{}, false
	}
	return rstime.ParseRFC3339(s)
}

func fresh(v any, now rstime.Time) bool {
	at, ok := timestamp(v)
	if !ok {
		return false
	}
	age := now.SecsSince(at)
	return age >= freshEarliest && age <= freshLatest
}

func announced(kind any) bool {
	switch kind {
	case "signal", "reset", "boost", "limits", "credits", "banked", "codex":
		return true
	}
	return false
}

func cleanText(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if unicode.IsControl(r) && r != '\n' {
			continue
		}
		if n == maxTextRunes {
			break
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

func newsOf(post any, now rstime.Time) (News, bool) {
	if !announced(field(post, "kind")) {
		return News{}, false
	}
	id, ok := field(post, "id").(string)
	if !ok || id == "" || len(id) > maxIDBytes {
		return News{}, false
	}
	at, ok := timestamp(field(post, "at"))
	if !ok || at.Compare(now.Add(futureSkew)) > 0 {
		return News{}, false
	}
	raw, ok := field(post, "text").(string)
	if !ok {
		return News{}, false
	}
	text := cleanText(raw)
	if strings.TrimSpace(text) == "" {
		return News{}, false
	}
	return News{ID: id, At: at.ISOMillis(), Text: text, URL: sourceURL(field(post, "url"))}, true
}

func upcomingSignal(signal any) bool {
	switch v := signal.(type) {
	case map[string]any:
		return len(v) > 0
	case string:
		return strings.TrimSpace(v) != ""
	}
	return false
}

func windowTime(v any) (rstime.Time, bool) {
	s, ok := v.(string)
	if !ok || len(s) > 64 {
		return rstime.Time{}, false
	}
	return rstime.ParseRFC3339(s)
}

func upcomingWindow(signal, lastReset any, now rstime.Time) *Window {
	announcedAt, ok := windowTime(field(signal, "at"))
	if !ok {
		return nil
	}
	if lastReset != nil {
		reset, ok := windowTime(lastReset)
		if !ok || reset.Compare(announcedAt) > 0 {
			return nil
		}
	}
	window := field(signal, "window")
	raw := field(window, "target_at")
	if raw == nil {
		raw = field(window, "end_at")
	}
	if raw != nil {
		target, ok := windowTime(raw)
		if !ok || target.Compare(announcedAt) <= 0 || target.Compare(now.Add(14*24*time.Hour)) > 0 {
			return nil
		}
		kind := "estimate"
		if field(window, "target_kind") == "deadline" {
			kind = "deadline"
		}
		return &Window{TargetAt: target.ISOMillis(), Kind: kind}
	}
	return derivedWindow(signal, announcedAt, now)
}

var (
	summaryTimePattern = regexp.MustCompile(`(?i)\bby\s+(\d{1,2})(?::(\d{2}))?\s*(am|pm)\s+(pst|pdt|pt)\b`)
	summaryDayPattern  = regexp.MustCompile(`(?i)\b(today|tonight|tomorrow)\b`)
)

func derivedWindow(signal any, announcedAt, now rstime.Time) *Window {
	summary, ok := field(signal, "summary").(string)
	if !ok {
		return nil
	}
	matches := summaryTimePattern.FindAllStringSubmatch(summary, -1)
	if len(matches) != 1 {
		return nil
	}
	hour, err := strconv.Atoi(matches[0][1])
	if err != nil || hour < 1 || hour > 12 {
		return nil
	}
	minute := 0
	if matches[0][2] != "" {
		if minute, err = strconv.Atoi(matches[0][2]); err != nil || minute > 59 {
			return nil
		}
	}
	if strings.EqualFold(matches[0][3], "am") {
		if hour == 12 {
			hour = 0
		}
	} else if hour != 12 {
		hour += 12
	}
	days := map[string]bool{}
	for _, m := range summaryDayPattern.FindAllStringSubmatch(summary, -1) {
		days[strings.ToLower(m[1])] = true
	}
	if len(days) > 1 {
		return nil
	}
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		return nil
	}
	local := announcedAt.Instant.In(loc)
	dayOffset := 0
	if days["tomorrow"] {
		dayOffset = 1
	}
	target := time.Date(local.Year(), local.Month(), local.Day()+dayOffset, hour, minute, 0, 0, loc)
	if len(days) == 0 && !target.After(announcedAt.Instant) {
		target = time.Date(local.Year(), local.Month(), local.Day()+1, hour, minute, 0, 0, loc)
	}
	if !target.After(announcedAt.Instant) || target.After(announcedAt.Instant.Add(48*time.Hour)) {
		return nil
	}
	derived := rstime.Time{Instant: target}
	if derived.Compare(now.Add(14*24*time.Hour)) > 0 {
		return nil
	}
	return &Window{TargetAt: derived.ISOMillis(), Kind: "deadline"}
}

func upcomingID(signal, lastReset any) (string, error) {
	identity := signal
	if v, ok := signal.(map[string]any); ok {
		identity = map[string]any{
			"id": v["id"], "url": v["url"], "at": v["at"],
			"source_at": v["source_at"], "text": v["text"], "summary": v["summary"],
			"reset": lastReset,
		}
	}
	text, err := serdejson.MarshalString(identity)
	if err != nil {
		return "", err
	}
	return upcomingPrefix + strconv.FormatUint(launchrev.FNV1a64(text), 16), nil
}

func update(old State, forecast, feed any, at time.Time) (State, error) {
	now := rstime.Time{Instant: at.UTC()}
	if !fresh(field(forecast, "updated_at"), now) {
		return State{}, errors.New("reset forecast is stale or has no timestamp")
	}
	if field(feed, "stale") != false || !fresh(field(feed, "fetched_at"), now) {
		return State{}, errors.New("reset feed is stale")
	}
	posts, ok := field(feed, "tweets").([]any)
	if !ok {
		return State{}, errors.New("reset feed has no tweets array")
	}
	var news []News
	for _, post := range posts[:min(len(posts), maxPosts)] {
		if n, ok := newsOf(post, now); ok {
			news = append(news, n)
		}
	}
	var lastReset *string
	if t, ok := timestamp(field(forecast, "last_reset_at")); ok && t.Compare(now) <= 0 {
		iso := t.ISOMillis()
		lastReset = &iso
		news = append(news, News{ID: resetPrefix + iso, At: iso, Text: resetText, URL: Source})
	}
	signal := field(forecast, "official_signal")
	upcoming := upcomingSignal(signal)
	if upcoming {
		id, err := upcomingID(signal, field(forecast, "last_reset_at"))
		if err != nil {
			return State{}, err
		}
		news = append(news, News{ID: id, At: now.ISOMillis(), Text: upcomingText, URL: Source})
	}
	slices.SortStableFunc(news, func(a, b News) int { return strings.Compare(b.At, a.At) })

	var latest, notice *News
	if len(news) > 0 {
		first := news[0]
		latest = &first
	}
	if old.Initialized {
		if i := slices.IndexFunc(news, func(n News) bool { return !slices.Contains(old.Seen, n.ID) }); i >= 0 {
			unseen := news[i]
			notice = &unseen
		} else if old.Snapshot != nil {
			notice = old.Snapshot.Notice
		}
	}
	seen := append(make([]string, 0, len(old.Seen)+len(news)), old.Seen...)
	for _, n := range news {
		if !slices.Contains(seen, n.ID) {
			seen = append(seen, n.ID)
		}
	}
	seen = seen[max(0, len(seen)-maxSeen):]
	updatedAt, _ := timestamp(field(forecast, "updated_at"))
	return State{Initialized: true, Seen: seen, Snapshot: &Snapshot{
		Source: Source, CheckedAt: now.ISOMillis(), SourceUpdatedAt: updatedAt.ISOMillis(),
		UpcomingWindow: upcomingWindow(signal, field(forecast, "last_reset_at"), now),
		LastResetAt:    lastReset, Upcoming: upcoming, Latest: latest, Notice: notice,
	}}, nil
}
