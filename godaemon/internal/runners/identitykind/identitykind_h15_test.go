package identitykind

import (
	"context"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type h15Quotas struct {
	readings map[string]quota.Quota
	forgot   []string
}

func (q *h15Quotas) Readings() (map[string]quota.Quota, map[string]bool) {
	return q.readings, map[string]bool{}
}

func (q *h15Quotas) Forget(key string) {
	q.forgot = append(q.forgot, key)
	delete(q.readings, key)
}

type h15Env struct {
	t       *testing.T
	svc     *Service
	quotas  *h15Quotas
	emitted []string
	store   *db.CoreStore
}

func h15Setup(t *testing.T, detected bool, identities []tools.Identity) *h15Env {
	t.Helper()
	store, _ := testdb.ShadowStore(t, `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p1','/p1','p1','local','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, identity, managed_by, created_at) VALUES
 ('b-stale','p1','stale','claude','h1','cc1','child','t'),
 ('b-new','p1','new','codex','h2','cc1','child','t'),
 ('b-other','p1','other','claude','h3','cc0','child','t'),
 ('b-user','p1','usr','claude','h4','cc1','user','t');
`)
	e := &h15Env{t: t, quotas: &h15Quotas{readings: map[string]quota.Quota{
		"claude:cc1": {}, "codex:cc1": {}, "claude:cc0": {}, "codex": {},
	}}, store: store}
	svc, err := New(Deps{
		Store:      store,
		Identities: func(context.Context, string) ([]tools.Identity, bool) { return identities, detected },
		Quotas:     func() Quotas { return e.quotas },
		Emit:       func(_ context.Context, kind string, _ any) { e.emitted = append(e.emitted, kind) },
	})
	if err != nil {
		t.Fatal(err)
	}
	e.svc = svc
	return e
}

func (e *h15Env) identity(bot string) any {
	e.t.Helper()
	var v any
	if err := e.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), "SELECT identity FROM bots WHERE id = ?", bot)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		return rows.Scan(&v)
	}); err != nil {
		e.t.Fatal(err)
	}
	return v
}

func (e *h15Env) keys() []string {
	out := make([]string, 0, len(e.quotas.readings))
	for k := range e.quotas.readings {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func h15Renamed() []tools.Identity {
	return []tools.Identity{{Name: "cc1", Kind: "codex"}, {Name: "cc0", Kind: "claude"}}
}

func TestH15AChangedKindClearsOnlyTheOldKindsBotsAndQuotaKeys(t *testing.T) {
	e := h15Setup(t, true, h15Renamed())
	cleared, removed := e.svc.CleanupHost(context.Background(), tools.LocalHost)
	if cleared != 1 || removed != 1 {
		t.Fatalf("want (1 bot, 1 key), got (%d, %d)", cleared, removed)
	}
	if got := e.identity("b-stale"); got != nil {
		t.Fatalf("the claude bot still carrying cc1 must lose it, got %v", got)
	}
	if got := e.identity("b-new"); got != "cc1" {
		t.Fatalf("the codex bot with the same name must keep cc1, got %v", got)
	}
	if got := e.identity("b-other"); got != "cc0" {
		t.Fatalf("another identity must stay, got %v", got)
	}
	if got := e.identity("b-user"); got != "cc1" {
		t.Fatalf("a user bot is only warned about, got %v", got)
	}
	if want := []string{"claude:cc0", "codex", "codex:cc1"}; !slices.Equal(e.keys(), want) {
		t.Fatalf("quota keys: got %v want %v", e.keys(), want)
	}
	if want := []string{"claude:cc1"}; !slices.Equal(e.quotas.forgot, want) {
		t.Fatalf("forgotten keys: got %v want %v", e.quotas.forgot, want)
	}
}

func TestH15WithoutADetectionNothingIsDeleted(t *testing.T) {
	e := h15Setup(t, false, h15Renamed())
	if cleared, removed := e.svc.CleanupHost(context.Background(), tools.LocalHost); cleared != 0 || removed != 0 {
		t.Fatalf("an undetected host must not change anything, got (%d, %d)", cleared, removed)
	}
	if got := e.identity("b-stale"); got != "cc1" {
		t.Fatalf("the bot must keep cc1, got %v", got)
	}
	if want := []string{"claude:cc0", "claude:cc1", "codex", "codex:cc1"}; !slices.Equal(e.keys(), want) {
		t.Fatalf("quota keys: got %v want %v", e.keys(), want)
	}
	if len(e.quotas.forgot) != 0 || len(e.emitted) != 0 {
		t.Fatalf("nothing forgotten or announced: %v %v", e.quotas.forgot, e.emitted)
	}
}
