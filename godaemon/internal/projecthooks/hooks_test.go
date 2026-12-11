package projecthooks

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func shadowStore(t *testing.T, seed string) *db.CoreStore {
	t.Helper()
	live, ro := testdb.Fresh(t, seed)
	_ = ro.Close()
	shadowPath := filepath.Join(t.TempDir(), db.FileName)
	src, err := sql.Open("sqlite", "file:"+db.Path(live)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Exec("VACUUM INTO '" + shadowPath + "'"); err != nil {
		t.Fatal(err)
	}
	_ = src.Close()
	rw, err := db.OpenShadowRW(shadowPath, live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rw.Close() })
	s, err := db.NewCoreStore(rw)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

const seed = `
INSERT INTO projects (id,path,label,host,mode,created_at) VALUES ('p','/tmp/p','p','local','expert','t'),('q','/tmp/q','q','local','expert','t');
INSERT INTO bots (id,project_id,name,kind,hook_token,role,created_at) VALUES
 ('mgr','p','mgr','claude','t','manager','t'),('spec','p','spec','claude','t','specialist','t'),('exec','p','exec','claude','t','executor','t'),('exec2','p','exec2','claude','t','executor','t'),('exec3','p','exec3','claude','t','executor','t'),
 ('qspec','q','qspec','claude','t','specialist','t'),('qexec','q','qexec','claude','t','executor','t');
INSERT INTO conversations (id,bot_id,created_at) VALUES ('c-exec','exec','t'),('c-exec2','exec2','t'),('c-exec3','exec3','t'),('c-qexec','qexec','t');
INSERT INTO turns (id,conversation_id,origin,status,delivery,queue_class,created_at) VALUES
 ('t-spec-2','c-exec','web','queued','pending','relay','2026-01-01T00:00:02Z'),
 ('t-spec-1','c-exec2','web','queued','pending','relay','2026-01-01T00:00:01Z'),
 ('t-mgr','c-exec3','web','queued','pending','relay','2026-01-01T00:00:03Z'),
 ('t-started','c-exec','web','in_flight','pending','relay','2026-01-01T00:00:04Z'),
 ('t-daemon','c-exec','web','queued','pending','daemon','2026-01-01T00:00:05Z'),
 ('t-other','c-qexec','web','queued','pending','relay','2026-01-01T00:00:06Z');
INSERT INTO messages (id,conversation_id,turn_id,role,content,source,relay_from,created_at) VALUES
 ('m1','c-exec2','t-spec-1','user','do','web','spec','t'),('m2','c-exec','t-spec-2','user','do','web','spec','t'),
 ('m3','c-exec3','t-mgr','user','do','web','mgr','t'),('m4','c-exec','t-started','user','do','web','spec','t'),
 ('m5','c-exec','t-daemon','user','do','web','spec','t'),('m6','c-qexec','t-other','user','do','web','qspec','t');
`

type fakeRelay struct {
	checked   []string
	withdrawn []string
	deny      map[string]bool
	failOn    string
}

func (f *fakeRelay) Denial(_ context.Context, turn string) (*relay.Denial, error) {
	f.checked = append(f.checked, turn)
	if turn == f.failOn {
		return nil, errors.New("boom")
	}
	if !f.deny[turn] {
		return nil, nil
	}
	return &relay.Denial{}, nil
}

func (f *fakeRelay) WithdrawTurn(_ context.Context, turn string, d *relay.Denial) (bool, error) {
	if d == nil {
		return false, errors.New("nil denial")
	}
	f.withdrawn = append(f.withdrawn, turn)
	return true, nil
}

func TestSwitchingOffRechecksOnlyThisProjectsQueuedSpecialistDispatchesOldestFirst(t *testing.T) {
	s := shadowStore(t, seed)
	f := &fakeRelay{deny: map[string]bool{"t-spec-1": true, "t-spec-2": true}}
	Hooks{Store: s, Relay: f}.WithdrawDisabledSpecialists(context.Background(), "p")
	if got := strings.Join(f.checked, ","); got != "t-spec-1,t-spec-2" {
		t.Fatalf("rechecked = %s (manager dispatches, started turns, daemon notices and other projects are left alone)", got)
	}
	if got := strings.Join(f.withdrawn, ","); got != "t-spec-1,t-spec-2" {
		t.Fatalf("withdrawn = %s", got)
	}
}

func TestADispatchWhoseBasisStillHoldsOrWhoseRecheckFailsIsNotWithdrawn(t *testing.T) {
	s := shadowStore(t, seed)
	f := &fakeRelay{deny: map[string]bool{"t-spec-2": true}, failOn: "t-spec-1"}
	Hooks{Store: s, Relay: f}.WithdrawDisabledSpecialists(context.Background(), "p")
	if got := strings.Join(f.withdrawn, ","); got != "t-spec-2" {
		t.Fatalf("withdrawn = %s", got)
	}
	f = &fakeRelay{}
	Hooks{Store: s, Relay: f}.WithdrawDisabledSpecialists(context.Background(), "p")
	if len(f.withdrawn) != 0 || len(f.checked) != 2 {
		t.Fatalf("basis still holds: checked=%v withdrawn=%v", f.checked, f.withdrawn)
	}
}

type fakeGitHub struct{ got []db.Project }

func (g *fakeGitHub) DetectProject(_ context.Context, p db.Project) { g.got = append(g.got, p) }

func TestDetectGitHubLooksUpTheProjectAndSkipsAMissingOne(t *testing.T) {
	s := shadowStore(t, seed)
	g := &fakeGitHub{}
	h := Hooks{Store: s, GitHub: g}
	h.DetectGitHub(context.Background(), "p")
	h.DetectGitHub(context.Background(), "nope")
	if len(g.got) != 1 || g.got[0].ID != "p" || g.got[0].Path != "/tmp/p" {
		t.Fatalf("detected = %+v", g.got)
	}
}

func TestWithdrawSQLIsRustsVerbatim(t *testing.T) {
	want := "SELECT t.id FROM turns t JOIN conversations c ON c.id=t.conversation_id JOIN bots x ON x.id=c.bot_id\n" +
		"          WHERE x.project_id=? AND t.status='queued' AND t.queue_class='relay'\n" +
		"            AND EXISTS(SELECT 1 FROM messages m JOIN bots s ON s.id=m.relay_from WHERE m.turn_id=t.id AND m.role='user' AND s.role='specialist')\n" +
		"          ORDER BY t.created_at"
	if queuedSpecialistDispatchesSQL != want {
		t.Fatalf("drifted:\n%q", queuedSpecialistDispatchesSQL)
	}
}

func TestUnwiredDependenciesNeverPanic(t *testing.T) {
	s := shadowStore(t, seed)
	h := Hooks{Store: s}
	ctx := context.Background()
	h.DetectGitHub(ctx, "p")
	h.WithdrawDisabledSpecialists(ctx, "p")
	if err := h.ReconcileHost(ctx, "m4p"); !errors.Is(err, ErrReconcileNotWired) {
		t.Fatalf("reconcile_host = %v", err)
	}
	var queued int
	if err := s.Read(func(q db.CoreConn) error {
		r, err := q.QueryContext(ctx, "SELECT COUNT(*) FROM turns WHERE status='queued'")
		if err != nil {
			return err
		}
		defer r.Close()
		r.Next()
		return r.Scan(&queued)
	}); err != nil {
		t.Fatal(err)
	}
	if queued != 5 {
		t.Fatalf("an unwired relay must leave every queued dispatch for delivery-time recheck, queued=%d", queued)
	}
}
