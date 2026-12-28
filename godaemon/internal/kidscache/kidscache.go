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
	StatuslineAt(runID string) *string
	ColdCost(runID string) (float64, string, bool)
	ResumedCall(runID string, native, resume *string) (last *time.Time, current bool)
}

func NewKid(name, kind string, run *RunView, last *cacheclock.LastTurn, statusline *string, now time.Time) Kid {
	if run == nil {
		return Kid{Name: name, Status: "stopped"}
	}
	status := run.AgentStatus
	at := cacheclock.Derive(kind, &status, run.StatusSince, last, statusline, rstime.Time{Instant: now}.ISOMillis())
	var idle *int64
	if at != nil {
		if t, ok := rstime.ParseRFC3339(*at); ok {
			i := max(int64(now.Sub(t.Instant)/time.Second), 0)
			idle = &i
		}
	}
	var warm *int64
	if ttl, ok := cacheclock.TTLSecs(kind); ok && idle != nil {
		w := ttl - *idle
		if cacheclock.CompactedSince(at, last) {
			w = 0
		}
		warm = &w
	}
	return Kid{Name: name, Status: run.AgentStatus, WarmSecs: warm, IdleSecs: idle}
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
		var view *RunView
		var line *string
		var wake *float64
		var wakeWindow string
		var resumed *time.Time
		if r, ok := runs[b.ID]; ok {
			delete(runs, b.ID)
			if r.AgentName != nil {
				name = *r.AgentName
			}
			view = &RunView{ID: r.ID, AgentStatus: r.AgentStatus, StatusSince: r.AgentStatusSince}
			if clock != nil {
				line = clock.StatuslineAt(r.ID)
				if b.Kind == "claude" {
					if pct, window, ok := clock.ColdCost(r.ID); ok {
						wake, wakeWindow = &pct, window
					}
				}
				if b.Kind == "codex" {
					at, current := clock.ResumedCall(r.ID, r.NativeSessionID, r.ResumeSessionID)
					resumed = at
					if pct, window, ok := clock.ColdCost(r.ID); ok && current {
						wake, wakeWindow = &pct, window
					}
				}
			}
		}
		var last *cacheclock.LastTurn
		if lt, ok := lastTurns[b.ID]; ok {
			last = &lt
		}
		if resumed != nil && (last == nil || last.Status != "in_flight") {
			at := rstime.Time{Instant: *resumed}.ISOMillis()
			last, line = nil, &at
		}
		kid := NewKid(name, b.Kind, view, last, line, now)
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
