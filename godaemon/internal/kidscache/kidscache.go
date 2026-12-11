package kidscache

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

type Kid struct {
	Name       string
	Status     string
	WarmSecs   *int64
	IdleSecs   *int64
	NeverCools bool
}

func rank(k Kid) (int, int64) {
	switch {
	case k.Status == "idle" && k.NeverCools:
		return 0, math.MinInt64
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

const header = "agents-manager: 你底下的子 agent 的 prompt cache（claude 約 60 分；codex 不會冷）——派工先用 cache 還熱的閒置 child：\n"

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
	case k.NeverCools:
		return "cache 熱（codex 不會冷）"
	case k.WarmSecs != nil && *k.WarmSecs > 0:
		return fmt.Sprintf("cache 熱，還剩約 %d 分", mins(*k.WarmSecs))
	case k.WarmSecs != nil && k.IdleSecs != nil:
		return fmt.Sprintf("cache 已冷（閒置 %d 分）", *k.IdleSecs/60)
	case k.WarmSecs != nil:
		return "cache 已冷"
	}
	return "cache 不明"
}
