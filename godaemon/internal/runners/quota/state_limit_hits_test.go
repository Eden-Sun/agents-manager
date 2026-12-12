package quota

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lowpriority"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

type stateQueryCounter struct {
	db.CoreConn
	queries int
	failAt  int
}

func (q *stateQueryCounter) Read(fn func(db.CoreConn) error) error { return fn(q) }

func (q *stateQueryCounter) QueryContext(ctx context.Context, statement string, args ...any) (*sql.Rows, error) {
	q.queries++
	if q.queries == q.failAt {
		return nil, errors.New("fixture query failure")
	}
	return q.CoreConn.QueryContext(ctx, statement, args...)
}

type stateQuotaReadings map[string]qm.Quota

func (r stateQuotaReadings) Get(key string) (qm.Quota, bool)    { v, ok := r[key]; return v, ok }
func (stateQuotaReadings) IgnoresHit(string, *qm.LimitHit) bool { return false }

type stateNoOwed struct{}

func (stateNoOwed) OwedLimitHit(context.Context, db.Bot, *string) *qm.LimitHit          { return nil }
func (stateNoOwed) OwedLimitHitThrottled(context.Context, db.Bot, *string) *qm.LimitHit { return nil }

func TestStateLimitHitBatchUsesTwoQueriesAndKeepsBotOrder(t *testing.T) {
	_, conn := testdb.Fresh(t, limitsSeed+`
INSERT INTO bots (id, project_id, name, kind, model, hook_token, created_at)
VALUES ('opus', 'p1', 'opus', 'claude', 'opus', 'fixture-2', 't'),
('hit', 'p1', 'hit', 'grok', NULL, 'fixture-3', 't'),
('none', 'p1', 'none', 'agy', NULL, 'fixture-4', 't');
INSERT INTO runs (id, bot_id, state, started_at, runtime_model) VALUES ('active-opus', 'opus', 'running', 't', 'opus');`)
	counter := &stateQueryCounter{CoreConn: conn}
	now := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	future, expired := "9999-01-01T00:00:00.000Z", "2026-12-11T23:59:59.000Z"
	five, fable := "five_hour", "fable"
	hit := &qm.LimitHit{Message: "weekly fixture", Until: &future, Bucket: &five}
	d := HoldDeps{
		DB:         counter,
		Owed:       stateNoOwed{},
		Now:        func() time.Time { return now },
		Identities: func(context.Context, string) []qm.IdentityCfg { return nil },
		Quotas: stateQuotaReadings{
			"grok":           {LimitHit: hit},
			"remote1/grok":   {LimitHit: hit},
			"remote1/codex":  {LimitHit: &qm.LimitHit{Message: "expired fixture", Until: &expired}},
			"remote1/claude": {LimitHit: &qm.LimitHit{Message: "Fable fixture", Until: &future, Bucket: &fable}},
		},
	}
	lowpriority.MarkStarted("hit", &future, now)
	t.Cleanup(func() { lowpriority.MarkStopped("hit") })
	if !lowpriority.LetsThrough("hit", &five, "2026-12-12T00:00:00.000Z") {
		t.Fatal("fixture is not in the low-priority window")
	}
	bots := []db.Bot{{ID: "none", Kind: "agy"}, {ID: "hit", Kind: "grok"}, {ID: "opus", Kind: "claude", Model: &fable}, {ID: "b1", Kind: "codex"}}
	for _, tc := range []struct {
		name string
		bots []db.Bot
		want []*qm.LimitHit
	}{
		{"one", bots[1:2], []*qm.LimitHit{hit}},
		{"many", bots, []*qm.LimitHit{nil, hit, nil, nil}},
		{"reordered", []db.Bot{bots[3], bots[2], bots[1], bots[0]}, []*qm.LimitHit{nil, nil, hit, nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			counter.queries = 0
			got := LimitHitsForBots(t.Context(), d, tc.bots)
			if counter.queries != 2 || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("batch queries = %d, hits = %+v, want two queries and %+v", counter.queries, got, tc.want)
			}
		})
	}
	for _, failure := range []int{1, 2} {
		counter.queries, counter.failAt = 0, failure
		got := LimitHitsForBots(t.Context(), d, bots)
		if counter.queries != failure || !reflect.DeepEqual(got, make([]*qm.LimitHit, len(bots))) {
			t.Fatalf("query %d failure returned %+v after %d queries", failure, got, counter.queries)
		}
	}
}
