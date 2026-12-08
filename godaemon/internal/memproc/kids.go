package memproc

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/cacheclock"
)

type Kid struct {
	Name       string
	Status     string
	WarmSecs   *int64
	IdleSecs   *int64
	NeverCools bool
}

type RunView struct {
	ID          string
	AgentStatus string
	StatusSince *string
}

func kidRank(k Kid) (int, int64) {
	warm := int64(0)
	if k.WarmSecs != nil {
		warm = *k.WarmSecs
	}
	switch {
	case k.Status == "idle" && k.NeverCools:
		return 0, math.MinInt64
	case k.Status == "idle" && k.WarmSecs != nil && *k.WarmSecs > 0:
		return 0, -warm
	case k.Status == "working" || k.Status == "blocked":
		return 1, 0
	case k.Status == "idle":
		return 2, 0
	default:
		return 3, 0
	}
}

func mins(secs int64) int64 {
	return (secs + 59) / 60
}

func RenderKids(kids []Kid) string {
	if len(kids) == 0 {
		return ""
	}
	sort.SliceStable(kids, func(i, j int) bool {
		ri, ti := kidRank(kids[i])
		rj, tj := kidRank(kids[j])
		if ri != rj {
			return ri < rj
		}
		return ti < tj
	})
	var b strings.Builder
	b.WriteString("agents-manager: 你底下的子 agent 的 prompt cache（claude 約 60 分；codex 不會冷）——派工先用 cache 還熱的閒置 child：\n")
	for _, k := range kids {
		fmt.Fprintf(&b, "  %s  %s  %s\n", k.Name, k.Status, kidState(k))
	}
	return b.String()
}

func kidState(k Kid) string {
	switch {
	case k.Status == "working":
		return "跑著（cache 熱）"
	case k.Status == "blocked":
		return "停在提示上"
	case k.Status == "stopped":
		return "沒在跑"
	case k.NeverCools:
		return "cache 熱（codex 不會冷）"
	case k.WarmSecs != nil && *k.WarmSecs > 0:
		return fmt.Sprintf("cache 熱，還剩約 %d 分", mins(*k.WarmSecs))
	case k.WarmSecs != nil:
		if k.IdleSecs != nil {
			return fmt.Sprintf("cache 已冷（閒置 %d 分）", *k.IdleSecs/60)
		}
		return "cache 已冷"
	default:
		return "cache 不明"
	}
}

func MakeKid(name, kind string, run *RunView, last *cacheclock.LastTurn, statusline *string, now time.Time) Kid {
	if run == nil {
		return Kid{Name: name, Status: "stopped"}
	}
	status := run.AgentStatus
	at := cacheclock.Derive(kind, &status, run.StatusSince, last, statusline, now.UTC().Format("2006-01-02T15:04:05.000Z"))
	var idle *int64
	if at != nil {
		if t, err := time.Parse(time.RFC3339Nano, *at); err == nil {
			secs := max(int64(now.Sub(t)/time.Second), 0)
			idle = &secs
		}
	}
	var warm *int64
	if ttl, ok := cacheclock.TTLSecs(kind); ok && idle != nil {
		w := ttl - *idle
		warm = &w
	}
	return Kid{Name: name, Status: run.AgentStatus, WarmSecs: warm, IdleSecs: idle, NeverCools: cacheclock.NeverCools(kind)}
}
