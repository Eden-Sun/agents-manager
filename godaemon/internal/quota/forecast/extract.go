package forecast

import (
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

const (
	LogicalFiveHour          = "five_hour"
	LogicalSevenDay          = "seven_day"
	LogicalClaudeGPTFiveHour = "claude_gpt_five_hour"
	LogicalClaudeGPTSevenDay = "claude_gpt_seven_day"
	LogicalFable             = "fable"
)

type LogicalStream struct {
	Pool    string
	Class   PoolClass
	Samples []Sample
}

func PoolClassForLogical(pool string) PoolClass {
	switch pool {
	case LogicalFiveHour, LogicalClaudeGPTFiveHour:
		return Pool5h
	default:
		return PoolWeekly
	}
}

func AccountBase(key string) (host, base string) {
	if h, b, ok := strings.Cut(key, "/"); ok && h != "" && b != "" {
		return h, b
	}
	return quota.LocalHost, key
}

func parseResetIfReal(raw string, at time.Time) time.Time {
	t, ok := quota.ParseUTC(raw)
	if !ok || t.Equal(at) {
		return time.Time{}
	}
	return t
}

func ExtractHistorySamples(rows []quota.HistorySample) map[string]*LogicalStream {
	out := map[string]*LogicalStream{}
	push := func(pool string, s Sample) {
		st := out[pool]
		if st == nil {
			st = &LogicalStream{Pool: pool, Class: PoolClassForLogical(pool)}
			out[pool] = st
		}
		st.Samples = append(st.Samples, s)
	}
	for _, r := range rows {
		at, ok := quota.ParseUTC(r.At)
		if !ok {
			continue
		}
		host, _ := AccountBase(r.Key)
		switch r.Pool {
		case "main":
			push(LogicalFiveHour, Sample{
				At:       at,
				Used:     r.FiveUsed,
				ResetsAt: parseResetIfReal(r.FiveResetsAt, at),
				Source:   host,
			})
			push(LogicalSevenDay, Sample{
				At:       at,
				Used:     r.WeekUsed,
				ResetsAt: parseResetIfReal(r.WeekResetsAt, at),
				Source:   host,
			})
		case "five_hour":
			push(LogicalFiveHour, Sample{
				At:       at,
				Used:     r.FiveUsed,
				ResetsAt: parseResetIfReal(r.FiveResetsAt, at),
				Source:   host,
			})
		case "seven_day":
			push(LogicalSevenDay, Sample{
				At:       at,
				Used:     r.WeekUsed,
				ResetsAt: parseResetIfReal(r.WeekResetsAt, at),
				Source:   host,
			})
		case "claude_gpt":
			push(LogicalClaudeGPTFiveHour, Sample{
				At:       at,
				Used:     r.FiveUsed,
				ResetsAt: parseResetIfReal(r.FiveResetsAt, at),
				Source:   host,
			})
			push(LogicalClaudeGPTSevenDay, Sample{
				At:       at,
				Used:     r.WeekUsed,
				ResetsAt: parseResetIfReal(r.WeekResetsAt, at),
				Source:   host,
			})
		case "claude_gpt_five_hour":
			push(LogicalClaudeGPTFiveHour, Sample{
				At:       at,
				Used:     r.FiveUsed,
				ResetsAt: parseResetIfReal(r.FiveResetsAt, at),
				Source:   host,
			})
		case "claude_gpt_seven_day":
			push(LogicalClaudeGPTSevenDay, Sample{
				At:       at,
				Used:     r.WeekUsed,
				ResetsAt: parseResetIfReal(r.WeekResetsAt, at),
				Source:   host,
			})
		case "fable":
			push(LogicalFable, Sample{
				At:       at,
				Used:     r.FiveUsed,
				ResetsAt: parseResetIfReal(r.FiveResetsAt, at),
				Source:   host,
			})
		}
	}
	return out
}

func ActiveQuotaView(kind string, model *string, q *quota.Quota) quota.Quota {
	if q == nil {
		return quota.Quota{}
	}
	return quota.PoolView(kind, model, q)
}
