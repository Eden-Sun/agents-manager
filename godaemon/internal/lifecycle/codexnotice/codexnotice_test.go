package codexnotice

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b','p','coder','codex','tok','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('c','p','other','codex','tok2','t');
`

type recorder struct {
	mu       sync.Mutex
	inserted []messages.NewMessage
	emitted  []string
	observed []string
}

func newService(t *testing.T) (*Service, *recorder, *db.CoreStore) {
	t.Helper()
	store, _ := testdb.ShadowStore(t, seed)
	rec := &recorder{}
	s, err := New(Deps{
		Store: store,
		Insert: func(_ context.Context, m messages.NewMessage) (db.Message, error) {
			rec.mu.Lock()
			defer rec.mu.Unlock()
			rec.inserted = append(rec.inserted, m)
			return db.Message{}, nil
		},
		Emit: func(_ context.Context, kind string, _ map[string]any) {
			rec.mu.Lock()
			defer rec.mu.Unlock()
			rec.emitted = append(rec.emitted, kind)
		},
		ObserveCodex: func(_ context.Context, run db.Run, screen string) {
			rec.mu.Lock()
			defer rec.mu.Unlock()
			rec.observed = append(rec.observed, run.ID+":"+screen)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return s, rec, store
}

func (r *recorder) counts() (inserted, emitted int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.inserted), len(r.emitted)
}

func opsAlerts(t *testing.T, store *db.CoreStore) []string {
	t.Helper()
	var out []string
	err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT payload_json FROM supervisor_inbox WHERE kind = 'ops_alert' ORDER BY created_at, id")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p string
			if err := rows.Scan(&p); err != nil {
				return err
			}
			out = append(out, p)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestNewRequiresEveryDependency(t *testing.T) {
	if _, err := New(Deps{}); err == nil {
		t.Fatal("empty deps accepted")
	}
}

func TestABannerIsReportedOncePerAppearance(t *testing.T) {
	s, rec, store := newService(t)
	ctx := context.Background()
	run := db.Run{ID: "r1", BotID: "b"}

	s.ObserveBanner(ctx, run, false)
	if n, e := rec.counts(); n != 0 || e != 0 {
		t.Fatalf("a closed banner was reported: inserted=%d emitted=%d", n, e)
	}

	s.ObserveBanner(ctx, run, true)
	s.ObserveBanner(ctx, run, true)
	if n, e := rec.counts(); n != 1 || e != 1 {
		t.Fatalf("one banner: inserted=%d emitted=%d", n, e)
	}
	rec.mu.Lock()
	m := rec.inserted[0]
	rec.mu.Unlock()
	if m.Role != "system" || m.Source != "system" || m.Content != BannerNotice || m.ConversationID == "" {
		t.Fatalf("notice = %+v", m)
	}
	alerts := opsAlerts(t, store)
	if len(alerts) != 1 || !strings.Contains(alerts[0], `"subject":"coder"`) || !strings.Contains(alerts[0], `"run_id":"r1"`) {
		t.Fatalf("ops alerts = %v", alerts)
	}

	s.ObserveBanner(ctx, run, false)
	s.ObserveBanner(ctx, run, true)
	if n, e := rec.counts(); n != 2 || e != 2 {
		t.Fatalf("a banner that reappeared was not reported again: inserted=%d emitted=%d", n, e)
	}
	if got := len(opsAlerts(t, store)); got != 2 {
		t.Fatalf("ops alerts = %d", got)
	}
}

func TestBannersOnDifferentRunsAreTrackedApart(t *testing.T) {
	s, rec, _ := newService(t)
	ctx := context.Background()
	s.ObserveBanner(ctx, db.Run{ID: "r1", BotID: "b"}, true)
	s.ObserveBanner(ctx, db.Run{ID: "r2", BotID: "c"}, true)
	s.ObserveBanner(ctx, db.Run{ID: "r1", BotID: "b"}, true)
	if n, e := rec.counts(); n != 2 || e != 2 {
		t.Fatalf("inserted=%d emitted=%d", n, e)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.inserted[0].ConversationID == rec.inserted[1].ConversationID {
		t.Fatal("two bots got the notice in one conversation")
	}
}

func TestAnUnknownBotIsNamedByItsID(t *testing.T) {
	s, _, store := newService(t)
	s.ObserveBanner(context.Background(), db.Run{ID: "r9", BotID: "ghost"}, true)
	alerts := opsAlerts(t, store)
	if len(alerts) != 1 || !strings.Contains(alerts[0], `"subject":"ghost"`) {
		t.Fatalf("ops alerts = %v", alerts)
	}
}

func TestObserveHookReviewForwardsTheScreen(t *testing.T) {
	s, rec, _ := newService(t)
	s.ObserveHookReview(context.Background(), db.Run{ID: "r1"}, "screen")
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.observed) != 1 || rec.observed[0] != "r1:screen" {
		t.Fatalf("observed = %v", rec.observed)
	}
}
