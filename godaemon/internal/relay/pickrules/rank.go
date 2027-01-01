package pickrules

import (
	"cmp"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

const (
	ClassFirst   = "first"
	ClassNormal  = "normal"
	ClassSparing = "sparing"

	DropNever        = "never"
	DropModelDenied  = "model_denied"
	DropUnderReserve = "under_reserve"
	DropSmallOnly    = "small_tasks_only"
	DropFiveHour     = "five_hour_exhausted"
	DropSevenDay     = "seven_day_exhausted"
	DropLimitHit     = "limit_hit"

	ExcludedDisabled    = "disabled"
	ExcludedQuota       = "quota_blocked"
	ExcludedNotAllowed  = "not_allowed"
	ExcludedNotEligible = "not_eligible"

	SizeHard = "hard"

	minScoreHours = 0.5
)

type Reading struct {
	Known        bool
	LeftPct      float64
	HoursToReset *float64
	Blocked      string
}

type Input struct {
	ID       string
	Name     string
	Key      string
	Pool     string
	Model    string
	State    string
	Tie      int
	Reading  Reading
	Excluded string
	Queue    *int
	ReadAge  *int64
	OnTrack  bool
	OffTier  bool
}

type Eval struct {
	ID        string   `json:"bot_id"`
	Name      string   `json:"name,omitempty"`
	Key       string   `json:"key"`
	Pool      string   `json:"pool"`
	Model     string   `json:"model,omitempty"`
	State     string   `json:"state,omitempty"`
	Class     string   `json:"class,omitempty"`
	LeftPct   *float64 `json:"left_pct,omitempty"`
	Hours     *float64 `json:"hours_to_reset,omitempty"`
	Score     *float64 `json:"score,omitempty"`
	NearReset bool     `json:"near_reset,omitempty"`
	Drop      string   `json:"drop,omitempty"`
	Queue     *int     `json:"queue,omitempty"`
	ReadAge   *int64   `json:"reading_age_secs,omitempty"`

	preferred bool
	firstPool bool
	onTrack   bool
	tie       int
}

func PoolFor(kind, model string) string {
	if kind == "agy" && model != "" && qm.IsClaudeGPTModel(model) {
		return config.PoolClaudeGPT
	}
	return config.PoolMain
}

func weeklyAtZero(w *qm.Window, now time.Time) bool {
	return w != nil && !w.ResetPassed(now) && !math.IsNaN(w.UsedPct) && w.UsedPct >= 100
}

func ReadingFor(kind, model string, q *qm.Quota, stale, noFiveHour bool, now time.Time) Reading {
	if q == nil {
		return Reading{}
	}
	var m *string
	if model != "" {
		m = &model
	}
	view := qm.PoolView(kind, m, q)
	lower := strings.ToLower(model)
	weekly := []*qm.Window{view.SevenDay}
	if kind == "claude" && strings.Contains(lower, "fable") {
		weekly = append(weekly, view.Fable)
	}
	if strings.Contains(lower, "argon") {
		weekly = append(weekly, view.ArgonWeekly)
	}
	for i, w := range weekly {
		weekly[i] = view.UsableWeekly(w, now)
	}
	var blocked string
	switch {
	case q.LimitHit != nil && !qm.LimitHitExpired(q.LimitHit, now) && qm.LimitHitBlocksModel(q.LimitHit, m):
		blocked = DropLimitHit
	case !noFiveHour && view.Exhausted(qm.FiveHour, now):
		blocked = DropFiveHour
	case slices.ContainsFunc(weekly, func(w *qm.Window) bool { return weeklyAtZero(w, now) }):
		blocked = DropSevenDay
	}
	out := Reading{Blocked: blocked}
	if qm.ReadingIsStale(q, stale, now) {
		return out
	}
	windows := slices.Clone(weekly)
	if weekly[0] == nil && !noFiveHour {
		windows = append(windows, view.UsableWindow(qm.FiveHour, now))
	}
	var tight *qm.Window
	for _, w := range windows {
		if w == nil {
			continue
		}
		if w.ResetPassed(now) {
			return out
		}
		if tight == nil || w.UsedPct > tight.UsedPct {
			tight = w
		}
	}
	if tight == nil || math.IsNaN(tight.UsedPct) {
		return out
	}
	out.Known, out.LeftPct = true, min(max(100-tight.UsedPct, 0), 100)
	if tight.ResetsAt != nil {
		if at, ok := qm.ParseUTC(*tight.ResetsAt); ok {
			h := max(at.Sub(now).Hours(), 0)
			out.HoursToReset = &h
		}
	}
	return out
}

func ruleFor(rules []config.ExecutorRuleCfg, key, pool, model string) config.ExecutorRuleFields {
	best, rank := config.ExecutorRuleFields{}, 0
	for _, r := range rules {
		if r.Key != key || r.Validate() != nil {
			continue
		}
		n := 0
		switch {
		case r.Pool == pool && r.Model != "":
			if !sameModel(model, r.Model) {
				continue
			}
			n = 3
		case model != "" && r.Pool == config.PoolColdPre+model:
			n = 2
		case r.Pool == pool:
			n = 1
		}
		if n > rank {
			best, rank = r.Fields, n
		}
	}
	return best
}

func sameModel(model, want string) bool {
	if model == "" || want == "" {
		return false
	}
	if strings.EqualFold(model, want) {
		return true
	}
	if family, ok := qm.ModelFamily(model); ok && strings.EqualFold(family, want) {
		return true
	}
	return slices.Contains(strings.Split(strings.ToLower(model), "-"), strings.ToLower(want))
}

func Rank(inputs []Input, rules []config.ExecutorRuleCfg, size string, saved []string) []Eval {
	order := EffectiveOrder(saved)
	lift := !slices.Contains(order, config.PickRuleNearReset)
	out := make([]Eval, len(inputs))
	fields := make([]config.ExecutorRuleFields, len(inputs))
	for i, in := range inputs {
		f := ruleFor(rules, in.Key, in.Pool, in.Model)
		fields[i] = f
		e := Eval{ID: in.ID, Name: in.Name, Key: in.Key, Pool: in.Pool, Model: in.Model, State: in.State, Drop: in.Excluded, Queue: in.Queue, ReadAge: in.ReadAge, tie: in.Tie, onTrack: in.OnTrack}
		r := in.Reading
		if r.Known {
			left := r.LeftPct
			e.LeftPct = &left
			if r.HoursToReset != nil {
				hours := *r.HoursToReset
				score := left / max(hours, minScoreHours)
				e.Hours, e.Score = &hours, &score
			}
		}
		denied := slices.ContainsFunc(f.DenyModels, func(m string) bool { return sameModel(in.Model, m) })
		switch {
		case r.Blocked != "" && (e.Drop == "" || e.Drop == ExcludedQuota || e.Drop == ExcludedNotEligible):
			e.Drop = r.Blocked
		case e.Drop != "":
		case f.Use == config.RuleUseNever:
			e.Drop = DropNever
		case denied:
			e.Drop = DropModelDenied
		case size == SizeHard && f.SmallTasksOnly:
			e.Drop = DropSmallOnly
		case r.Known && f.ReservePct > 0 && r.LeftPct <= float64(f.ReservePct):
			e.Drop = DropUnderReserve
		}
		e.Class = ClassNormal
		switch {
		case f.Use == config.RuleUseSparing:
			e.Class = ClassSparing
		case f.Use == config.RuleUseFirst && !in.OffTier:
			e.Class, e.firstPool = ClassFirst, true
		}
		e.preferred = sameModel(in.Model, f.PreferModel)
		out[i] = e
	}
	for i := range out {
		n, r := fields[i].NearReset, inputs[i].Reading
		if n == nil || out[i].Drop != "" || !r.Known || r.LeftPct <= 0 || r.HoursToReset == nil ||
			*r.HoursToReset > float64(n.Hours) || r.LeftPct < float64(n.MinLeftPct) {
			continue
		}
		sibling := slices.ContainsFunc(out, func(o Eval) bool {
			return o.Drop == "" && o.Key == out[i].Key && o.Pool == out[i].Pool && sameModel(o.Model, n.Model) &&
				(out[i].State == StateBusy || o.State != StateBusy)
		})
		if !sibling || sameModel(out[i].Model, n.Model) {
			if lift {
				out[i].Class = ClassFirst
			}
			out[i].NearReset = true
		}
	}
	live := slices.ContainsFunc(out, func(e Eval) bool { return e.Drop == "" && (e.firstPool || e.onTrack) })
	slices.SortStableFunc(out, comparator(order, queueKnown(out), live))
	return out
}

func classOrder(c string) int {
	switch c {
	case ClassFirst:
		return 0
	case ClassSparing:
		return 2
	}
	return 1
}

func stateOrder(s string) int {
	switch s {
	case StateStopped:
		return 1
	case StateBusy:
		return 2
	}
	return 0
}

func boolOrder(first bool) int {
	if first {
		return 0
	}
	return 1
}

func deref(f *float64) float64 {
	if f == nil {
		return 0
	}
	return *f
}

var defaultPickOrder = []string{config.PickRuleUse, config.PickRuleState, config.PickRuleQuotaPace, config.PickRulePreferModel}

var badOrderLogged sync.Map

func EffectiveOrder(saved []string) []string {
	order := slices.Clone(saved)
	if err := config.ValidatePickRuleOrder(order); err != nil {
		if _, logged := badOrderLogged.LoadOrStore(err.Error(), true); !logged {
			slog.Warn("executor pick rule order is ignored; the default order is used", "error", err)
		}
		order = nil
	}
	for _, name := range defaultPickOrder {
		if !slices.Contains(order, name) {
			order = append(order, name)
		}
	}
	return order
}

var criteria = map[string]func(a, b Eval) int{
	config.PickRuleUse:   func(a, b Eval) int { return cmp.Compare(classOrder(a.Class), classOrder(b.Class)) },
	config.PickRuleState: func(a, b Eval) int { return cmp.Compare(stateOrder(a.State), stateOrder(b.State)) },
	config.PickRuleQuotaPace: func(a, b Eval) int {
		return cmp.Or(cmp.Compare(boolOrder(a.Score != nil), boolOrder(b.Score != nil)), cmp.Compare(deref(b.Score), deref(a.Score)))
	},
	config.PickRulePreferModel: func(a, b Eval) int { return cmp.Compare(boolOrder(a.preferred), boolOrder(b.preferred)) },
	config.PickRuleNearReset:   func(a, b Eval) int { return cmp.Compare(boolOrder(a.NearReset), boolOrder(b.NearReset)) },
	config.PickRuleQueue:       func(a, b Eval) int { return cmp.Compare(queueOf(a), queueOf(b)) },
}

func queueOf(e Eval) int {
	if e.Queue == nil {
		return 0
	}
	return *e.Queue
}

func queueKnown(out []Eval) bool {
	for _, e := range out {
		if e.Drop == "" && e.Queue == nil {
			return false
		}
	}
	return true
}

func liveIdle(e Eval) bool { return e.State == StateIdle || e.State == "" }

func liveOrder(a, b Eval) int {
	if c := cmp.Compare(boolOrder(liveIdle(a)), boolOrder(liveIdle(b))); c != 0 || !liveIdle(a) {
		return c
	}
	return cmp.Or(cmp.Compare(boolOrder(a.onTrack), boolOrder(b.onTrack)), cmp.Compare(boolOrder(a.firstPool), boolOrder(b.firstPool)))
}

func comparator(order []string, queue, live bool) func(a, b Eval) int {
	steps := []func(a, b Eval) int{
		func(a, b Eval) int { return cmp.Compare(boolOrder(a.Drop == ""), boolOrder(b.Drop == "")) },
	}
	if live {
		steps = append(steps, liveOrder)
	}
	for _, name := range order {
		if name == config.PickRuleQueue && !queue {
			continue
		}
		steps = append(steps, criteria[name])
	}
	steps = append(steps,
		func(a, b Eval) int { return cmp.Compare(a.tie, b.tie) },
		func(a, b Eval) int { return cmp.Compare(a.ID, b.ID) },
	)
	return func(a, b Eval) int {
		for _, step := range steps {
			if c := step(a, b); c != 0 {
				return c
			}
		}
		return 0
	}
}

func IdleAlternative(ranked []Eval) (Eval, bool) {
	best, ok := Choice(ranked)
	if !ok || (best.State != StateBusy && best.State != StateStopped) {
		return Eval{}, false
	}
	i := slices.IndexFunc(ranked, func(e Eval) bool { return e.Drop == "" && e.State == StateIdle })
	if i < 0 {
		return Eval{}, false
	}
	return ranked[i], true
}

func Choice(ranked []Eval) (Eval, bool) {
	if len(ranked) == 0 || ranked[0].Drop != "" {
		return Eval{}, false
	}
	return ranked[0], true
}
