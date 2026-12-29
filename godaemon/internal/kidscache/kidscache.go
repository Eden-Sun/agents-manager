package kidscache

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

type Kid struct {
	Name       string
	Status     string
	WarmSecs   *int64
	IdleSecs   *int64
	WakePct    *float64
	WakeWindow string
	WakeFine   bool
}

func rank(k Kid) (int, int64) {
	switch {
	case k.Status == "idle" && k.WarmSecs != nil && *k.WarmSecs > 0:
		return 0, -*k.WarmSecs
	case k.Status == "working" || k.Status == "blocked":
		return 1, 0
	case k.Status == "idle":
		return 2, 0
	}
	return 3, 0
}

func mins(secs int64) int64 { return (secs + 59) / 60 }

const header = "agents-manager: 你底下的子 agent 的 prompt cache（claude、codex 約 60 分）——派工先用 cache 還熱的閒置 child：\n"

func Render(kids []Kid) string {
	if len(kids) == 0 {
		return ""
	}
	kids = append([]Kid(nil), kids...)
	sort.SliceStable(kids, func(i, j int) bool {
		ai, as := rank(kids[i])
		bi, bs := rank(kids[j])
		if ai != bi {
			return ai < bi
		}
		return as < bs
	})
	var b strings.Builder
	b.WriteString(header)
	for _, k := range kids {
		fmt.Fprintf(&b, "  %s  %s  %s\n", k.Name, k.Status, state(k))
	}
	return b.String()
}

func state(k Kid) string {
	switch {
	case k.Status == "working":
		return "跑著（cache 熱）"
	case k.Status == "blocked":
		return "停在提示上"
	case k.Status == "stopped":
		return "沒在跑"
	case k.WarmSecs != nil && *k.WarmSecs > 0:
		return fmt.Sprintf("cache 熱，還剩約 %d 分", mins(*k.WarmSecs))
	case k.WarmSecs != nil && k.WakePct != nil && k.IdleSecs != nil:
		return fmt.Sprintf("cache 冷，叫醒約耗 %s %s（閒置 %d 分）", cmp.Or(k.WakeWindow, "5h"), wakeText(k), *k.IdleSecs/60)
	case k.WarmSecs != nil && k.IdleSecs != nil:
		return fmt.Sprintf("cache 已冷（閒置 %d 分）", *k.IdleSecs/60)
	case k.WarmSecs != nil:
		return "cache 已冷"
	}
	return "cache 不明"
}

func wholePct(pct float64) string {
	if pct < 1 {
		return "<1%"
	}
	return fmt.Sprintf("%d%%", int64(math.Round(pct)))
}

type RunView struct {
	ID          string
	AgentStatus string
	StatusSince *string
}

type StatuslineReader interface {
	Annotate(run map[string]any, kind string, last *cacheclock.LastTurn, now time.Time)
	ColdCost(runID string) (float64, string, bool)
	ResumedCall(runID string, native, resume *string) (last *time.Time, current bool)
}

func NewKid(name string, run *RunView, annotated map[string]any, last *cacheclock.LastTurn, now time.Time) Kid {
	if run == nil {
		return Kid{Name: name, Status: "stopped"}
	}
	warm, idle := warmth(run, annotated, last, now)
	return Kid{Name: name, Status: run.AgentStatus, WarmSecs: warm, IdleSecs: idle}
}

func Warm(clock StatuslineReader, run *db.Run, kind, status string, last *cacheclock.LastTurn, now time.Time) bool {
	if clock == nil || run == nil {
		return false
	}
	if status == "working" {
		return true
	}
	view := &RunView{ID: run.ID, AgentStatus: status, StatusSince: run.AgentStatusSince}
	annotated := runFields(*run)
	annotated["agent_status"] = status
	clock.Annotate(annotated, kind, last, now)
	kid := NewKid("", view, annotated, last, now)
	return kid.WarmSecs != nil && *kid.WarmSecs > 0
}

func warmth(run *RunView, annotated map[string]any, last *cacheclock.LastTurn, now time.Time) (warm, idle *int64) {
	at, ok := rstime.ParseRFC3339(text(annotated["last_api_at"]))
	if act, found := promptCacheActivity(annotated); found && !cacheclock.AutoCompactedWithoutLaterCall(last) {
		at, ok = act, true
	}
	if !ok {
		return nil, nil
	}
	i := elapsed(at.Instant, now)
	idle = &i
	ttl, ok := annotated["cache_ttl_secs"].(int64)
	if !ok {
		return nil, idle
	}
	left, known := promptCacheLeft(annotated, now)
	if !known {
		hot := at
		if kept, ok := rstime.ParseRFC3339(text(annotated["cache_kept_warm_at"])); ok && kept.Compare(at) > 0 {
			hot = kept
		}
		left = max(ttl-elapsed(hot.Instant, now), 0)
	}
	if annotated["cache_compacted"] == true {
		left = 0
	}
	return &left, idle
}

func promptCacheLeft(annotated map[string]any, now time.Time) (int64, bool) {
	pc, ok := annotated["prompt_cache"].(map[string]any)
	if !ok {
		return 0, false
	}
	if warm, ok := pc["warm"].(bool); ok && !warm {
		return 0, true
	}
	exp, ok := expirySecs(pc)
	if !ok {
		return 0, false
	}
	return max(exp-now.Unix(), 0), true
}

func promptCacheActivity(annotated map[string]any) (rstime.Time, bool) {
	pc, ok := annotated["prompt_cache"].(map[string]any)
	if !ok {
		return rstime.Time{}, false
	}
	ttl, ok := pc["ttl_secs"].(int64)
	if !ok || ttl <= 0 {
		return rstime.Time{}, false
	}
	exp, ok := expirySecs(pc)
	if !ok {
		return rstime.Time{}, false
	}
	return rstime.Time{Instant: time.Unix(exp-ttl, 0).UTC()}, true
}

func expirySecs(pc map[string]any) (int64, bool) {
	exp, ok := pc["expires_at"].(int64)
	if !ok {
		return 0, false
	}
	if exp > 1e12 {
		exp /= 1000
	}
	return exp, true
}

func elapsed(from, now time.Time) int64 {
	return max(int64(now.Sub(from)/time.Second), 0)
}

func text(v any) string {
	s, _ := v.(string)
	return s
}

func anyText(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func runFields(r db.Run) map[string]any {
	return map[string]any{
		"id":                 r.ID,
		"agent_status":       r.AgentStatus,
		"agent_status_since": anyText(r.AgentStatusSince),
		"status_json":        anyText(r.StatusJSON),
		"native_session_id":  anyText(r.NativeSessionID),
		"resume_session_id":  anyText(r.ResumeSessionID),
	}
}

func TextFor(ctx context.Context, q db.CoreConn, clock StatuslineReader, botID string, now time.Time) (string, error) {
	bots, err := db.LiveBots(ctx, q)
	if err != nil {
		return "", err
	}
	active, err := db.AllActiveRuns(ctx, q)
	if err != nil {
		return "", err
	}
	runs := make(map[string]db.Run, len(active))
	for _, r := range active {
		if _, ok := runs[r.BotID]; !ok {
			runs[r.BotID] = r
		}
	}
	lastTurns, err := cacheclock.LastTurnsByBot(ctx, q)
	if err != nil {
		return "", err
	}
	var kids []Kid
	for _, b := range bots {
		if b.ParentBotID == nil || *b.ParentBotID != botID {
			continue
		}
		name := b.Name
		var last *cacheclock.LastTurn
		if lt, ok := lastTurns[b.ID]; ok {
			last = &lt
		}
		var view *RunView
		var annotated map[string]any
		var wake *float64
		var wakeWindow string
		if r, ok := runs[b.ID]; ok {
			delete(runs, b.ID)
			if r.AgentName != nil {
				name = *r.AgentName
			}
			view = &RunView{ID: r.ID, AgentStatus: r.AgentStatus, StatusSince: r.AgentStatusSince}
			if clock != nil {
				annotated = runFields(r)
				clock.Annotate(annotated, b.Kind, last, now)
				if b.Kind == "claude" {
					if pct, window, ok := clock.ColdCost(r.ID); ok {
						wake, wakeWindow = &pct, window
					}
				}
				if b.Kind == "codex" {
					if _, current := clock.ResumedCall(r.ID, r.NativeSessionID, r.ResumeSessionID); current {
						if pct, window, ok := clock.ColdCost(r.ID); ok {
							wake, wakeWindow = &pct, window
						}
					}
				}
			}
		}
		kid := NewKid(name, view, annotated, last, now)
		kid.WakePct, kid.WakeWindow, kid.WakeFine = wake, wakeWindow, b.Kind == "claude"
		kids = append(kids, kid)
	}
	return Render(kids), nil
}

func wakeText(k Kid) string {
	switch pct := *k.WakePct; {
	case !k.WakeFine || pct >= 1:
		return wholePct(pct)
	case pct < 0.1:
		return "<0.1%"
	default:
		return fmt.Sprintf("%.1f%%", pct)
	}
}
