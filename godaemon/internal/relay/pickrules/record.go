package pickrules

import (
	"context"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

const (
	StateIdle    = "idle"
	StateStopped = "stopped"
	StateBusy    = "busy"
)

type Candidate struct {
	ID       string
	Name     string
	Kind     string
	Model    *string
	Key      string
	State    string
	Tie      int
	Excluded string
	Queue    *int
	Judged   bool
	OnTrack  bool
	OffTier  bool
}

type Request struct {
	ProjectID  string
	FromBotID  string
	Target     string
	Actual     string
	Candidates []Candidate
}

type Shadow interface {
	Active(ctx context.Context) bool
	Record(ctx context.Context, req Request)
}

type Quotas interface {
	Get(key string) (qm.Quota, bool)
	IsStale(key string) bool
	NoFiveHour(key string) bool
}

type Recorder struct {
	Rules  func(ctx context.Context) ([]config.ExecutorRuleCfg, error)
	Order  func(ctx context.Context) []string
	Quotas Quotas
	Now    func() time.Time
	Log    *Log
}

var _ Shadow = (*Recorder)(nil)

func (r *Recorder) rules(ctx context.Context) []config.ExecutorRuleCfg {
	rules, err := r.Rules(ctx)
	if err != nil {
		slog.Warn("executor rules are unreadable", "error", err)
		return nil
	}
	return rules
}

func (r *Recorder) Active(ctx context.Context) bool { return len(r.rules(ctx)) > 0 }

func (r *Recorder) savedOrder(ctx context.Context) []string {
	if r.Order == nil {
		return nil
	}
	return r.Order(ctx)
}

func (r *Recorder) Record(ctx context.Context, req Request) {
	defer gosafe.Recover("pickrules.Record")
	rules := r.rules(ctx)
	if len(rules) == 0 || len(req.Candidates) == 0 {
		return
	}
	saved := r.savedOrder(ctx)
	now := r.Now().UTC()
	inputs := make([]Input, len(req.Candidates))
	for i, c := range req.Candidates {
		model := ""
		if c.Model != nil {
			model = *c.Model
		}
		var reading Reading
		var age *int64
		if q, ok := r.Quotas.Get(c.Key); ok {
			reading = ReadingFor(c.Kind, model, &q, r.Quotas.IsStale(c.Key), r.Quotas.NoFiveHour(c.Key), now)
			age = readingAge(q.UpdatedAt, now)
		}
		if c.Judged {
			reading.Blocked = ""
		}
		inputs[i] = Input{ID: c.ID, Name: c.Name, Key: c.Key, Pool: PoolFor(c.Kind, model), Model: model,
			State: c.State, Tie: c.Tie, Reading: reading, Excluded: c.Excluded, Queue: c.Queue, ReadAge: age, OnTrack: c.OnTrack, OffTier: c.OffTier}
	}
	ranked := Rank(inputs, rules, "", saved)
	row := Row{At: now.Format(time.RFC3339), ProjectID: req.ProjectID, FromBot: req.FromBotID, Target: req.Target, Actual: req.Actual, Order: EffectiveOrder(saved), Candidates: ranked}
	if best, ok := Choice(ranked); ok {
		row.Choice = best.ID
	}
	if other, ok := IdleAlternative(ranked); ok {
		row.IdleAlt = other.ID
	}
	if hard, _ := Choice(Rank(inputs, rules, SizeHard, saved)); hard.ID != row.Choice {
		row.HardChoice = &hard.ID
	}
	if err := r.Log.Append(row); err != nil {
		slog.Warn("executor pick shadow row was not stored", "error", err)
	}
}

func readingAge(updated string, now time.Time) *int64 {
	t, ok := qm.ParseUTC(updated)
	if !ok {
		return nil
	}
	secs := max(int64(now.Sub(t)/time.Second), 0)
	return &secs
}
