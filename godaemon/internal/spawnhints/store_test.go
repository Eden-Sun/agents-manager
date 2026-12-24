package spawnhints

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p','/p','p','local','t'),('pr','/pr','pr','remote-host','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('a','p','alfa','claude','h1','t'),('b','p','bravo','claude','h2','t'),('r','pr','remote','claude','h3','t');
INSERT INTO runs (id, bot_id, state, agent_status, herdr_session, started_at) VALUES ('run-a','a','running','idle',NULL,'t'),('run-b','b','running','idle',NULL,'t');
`

type sessions map[ports.HostID]ports.SessionID

func (s sessions) SessionForHost(_ context.Context, h ports.HostID) (ports.SessionID, bool) {
	v, ok := s[h]
	return v, ok
}

var ctx = context.Background()

func setup(t *testing.T) (Store, *sql.DB, *portstest.FakeClock) {
	t.Helper()
	store, path := testdb.ShadowStore(t, seed)
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	clock := portstest.NewFakeClock(1_790_000_000_000)
	return Store{DB: store, Clock: clock, Sessions: sessions{"local": "test", "remote-host": "test"}}, raw, clock
}

func exec(t *testing.T, raw *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := raw.Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func want(t *testing.T, got map[string]string, err error, expected map[string]string) {
	t.Helper()
	must(t, err)
	if !maps.Equal(got, expected) {
		t.Fatalf("got %v, want %v", got, expected)
	}
}

func TestARecordedHintIsVisibleByHostAndDisappearsOnceConsumed(t *testing.T) {
	s, _, _ := setup(t)
	must(t, s.Record(ctx, "a", "w1:p2"))
	got, err := s.ForHost(ctx, "local")
	want(t, got, err, map[string]string{"w1:p2": "a"})
	got, err = s.ForHost(ctx, "some-other-host")
	want(t, got, err, nil)
	s.Consume(ctx, "local", "w1:p2")
	got, err = s.ForHost(ctx, "local")
	want(t, got, err, nil)
}

func TestTheSamePaneIDOnTwoHostsIsIsolatedWhenConsumed(t *testing.T) {
	s, _, _ := setup(t)
	must(t, s.Record(ctx, "a", "w1:p2"))
	must(t, s.Record(ctx, "r", "w1:p2"))
	got, err := s.ForHost(ctx, "local")
	want(t, got, err, map[string]string{"w1:p2": "a"})
	s.Consume(ctx, "local", "w1:p2")
	got, err = s.ForHost(ctx, "local")
	want(t, got, err, nil)
	got, err = s.ForHost(ctx, "remote-host")
	want(t, got, err, map[string]string{"w1:p2": "r"})
}

func TestRecordingTheSamePaneTwiceReplacesRatherThanDuplicates(t *testing.T) {
	s, raw, _ := setup(t)
	must(t, s.Record(ctx, "a", "w1:p2"))
	must(t, s.Record(ctx, "b", "w1:p2"))
	var n int
	must(t, raw.QueryRow("SELECT COUNT(*) FROM spawn_hints WHERE pane_id='w1:p2'").Scan(&n))
	if n != 1 {
		t.Fatal(n)
	}
	got, err := s.ForHost(ctx, "local")
	want(t, got, err, map[string]string{"w1:p2": "b"})
}

func TestAStaleHintIsInvisibleAndGetsPruned(t *testing.T) {
	s, raw, clock := setup(t)
	must(t, s.Record(ctx, "a", "w1:p9"))
	clock.Advance(MaxAge + time.Minute)
	got, err := s.ForHost(ctx, "local")
	want(t, got, err, nil)
	s.PruneStale(ctx)
	var n int
	must(t, raw.QueryRow("SELECT COUNT(*) FROM spawn_hints").Scan(&n))
	if n != 0 {
		t.Fatal(n)
	}
}

func TestAClaimOutlivesTheHintWindowAndAFreshClaimIsRefusedToAnotherLiveBot(t *testing.T) {
	s, raw, clock := setup(t)
	must(t, s.Claim(ctx, "a", "w1:p2"))
	if err := s.Claim(ctx, "b", "w1:p2"); !errors.Is(err, ErrPaneHeld) {
		t.Fatalf("another live bot took a fresh claim: %v", err)
	}
	clock.Advance(MaxAge * 100)
	got, err := s.ClaimsForHost(ctx, "local")
	want(t, got, err, map[string]string{"w1:p2": "a"})
	must(t, s.Claim(ctx, "b", "w1:p2"))
	got, err = s.ClaimsForHost(ctx, "local")
	want(t, got, err, map[string]string{"w1:p2": "b"})
	var n int
	must(t, raw.QueryRow("SELECT COUNT(*) FROM spawn_claims").Scan(&n))
	if n != 1 {
		t.Fatal(n)
	}
	got, err = s.ForHost(ctx, "local")
	want(t, got, err, nil)
}

func TestAClaimAfterAdoptionOfTheClaimantsChildIsNotRefused(t *testing.T) {
	s, raw, _ := setup(t)
	exec(t, raw, "INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, managed_by, parent_bot_id) VALUES ('k','p','kid','claude','h7','t','child','a')")
	exec(t, raw, "INSERT INTO runs (id, bot_id, state, agent_status, pane_id, herdr_session, started_at) VALUES ('run-k','k','running','idle','w1:kid','test','t')")
	must(t, s.Claim(ctx, "a", "w1:kid"))
	got, err := s.ClaimsForHost(ctx, "local")
	want(t, got, err, map[string]string{"w1:kid": "a"})
}

func TestAReusedPaneWithAnAgedClaimAndNoRunIsTakenOver(t *testing.T) {
	s, _, clock := setup(t)
	must(t, s.Claim(ctx, "a", "w1:reuse"))
	clock.Advance(ClaimGrace + time.Minute)
	must(t, s.Claim(ctx, "b", "w1:reuse"))
	got, err := s.ClaimsForHost(ctx, "local")
	want(t, got, err, map[string]string{"w1:reuse": "b"})
}

func TestAnActiveRunOfAnotherLiveBotOwnsThePane(t *testing.T) {
	s, raw, _ := setup(t)
	exec(t, raw, "UPDATE runs SET pane_id='w1:p7', herdr_session='test' WHERE id='run-b'")
	if err := s.Claim(ctx, "a", "w1:p7"); !errors.Is(err, ErrPaneHeld) {
		t.Fatalf("a claim over another live bot's running pane: %v", err)
	}
	var n int
	must(t, raw.QueryRow("SELECT COUNT(*) FROM spawn_claims WHERE pane_id='w1:p7'").Scan(&n))
	if n != 0 {
		t.Fatal(n)
	}
	exec(t, raw, "UPDATE runs SET state='stopped' WHERE id='run-b'")
	must(t, s.Claim(ctx, "a", "w1:p7"))
}

func TestAClaimOfAGoneOwnerIsTakenOver(t *testing.T) {
	s, raw, _ := setup(t)
	must(t, s.Claim(ctx, "b", "w1:gone"))
	exec(t, raw, "UPDATE bots SET deleted_at='t' WHERE id='b'")
	must(t, s.Claim(ctx, "a", "w1:gone"))
	got, err := s.ClaimsForHost(ctx, "local")
	want(t, got, err, map[string]string{"w1:gone": "a"})
}

func TestAPaneReusedByTheClaimingBotIsTakenOver(t *testing.T) {
	s, raw, _ := setup(t)
	must(t, s.Claim(ctx, "a", "w1:reused"))
	exec(t, raw, "UPDATE runs SET pane_id='w1:reused', herdr_session='test' WHERE id='run-b'")
	must(t, s.Claim(ctx, "b", "w1:reused"))
	got, err := s.ClaimsForHost(ctx, "local")
	want(t, got, err, map[string]string{"w1:reused": "b"})
}

func TestDeadClaimsArePrunedButYoungAndLiveOnesStay(t *testing.T) {
	s, _, clock := setup(t)
	must(t, s.Claim(ctx, "a", "w1:live"))
	must(t, s.Claim(ctx, "a", "w1:dead"))
	clock.Advance(ClaimGrace + time.Minute)
	must(t, s.Claim(ctx, "a", "w1:young"))
	s.PruneDeadClaims(ctx, "local", "test", nil)
	got, err := s.ClaimsForHost(ctx, "local")
	want(t, got, err, map[string]string{"w1:live": "a", "w1:dead": "a", "w1:young": "a"})
	s.PruneDeadClaims(ctx, "local", "test", []string{"w1:live", "w1:other"})
	got, err = s.ClaimsForHost(ctx, "local")
	want(t, got, err, map[string]string{"w1:live": "a", "w1:young": "a"})
}

func TestLegacyClaimWithoutSessionIsUnknownButParentRunChangesAreSafe(t *testing.T) {
	s, raw, _ := setup(t)
	exec(t, raw, "INSERT INTO spawn_claims (pane_id,host,bot_id,created_at) VALUES ('legacy','local','a','2000-01-01T00:00:00.000Z')")
	got, err := s.ClaimsForHost(ctx, "local")
	want(t, got, err, nil)
	must(t, s.Claim(ctx, "a", "w1:p2"))
	exec(t, raw, "UPDATE bots SET name='renamed' WHERE id='a'")
	exec(t, raw, "UPDATE runs SET state='stopped' WHERE id='run-a'")
	exec(t, raw, "INSERT INTO runs (id, bot_id, state, agent_status, started_at) VALUES ('next','a','running','idle','t')")
	got, err = s.ClaimsForHost(ctx, "local")
	want(t, got, err, map[string]string{"w1:p2": "a"})
}

func TestClaimSessionsDoNotOverwriteOrPruneEachOther(t *testing.T) {
	s, raw, _ := setup(t)
	for bot, session := range map[string]string{"a": "session-a", "b": "test"} {
		exec(t, raw, "INSERT INTO spawn_claims (pane_id,host,bot_id,created_at,herdr_session) VALUES ('w1:p2','local',?,'2000-01-01T00:00:00.000Z',?)", bot, session)
	}
	got, err := s.ClaimsForHost(ctx, "local")
	want(t, got, err, map[string]string{"w1:p2": "b"})
	got, err = s.ClaimsForSession(ctx, "local", "session-a")
	want(t, got, err, map[string]string{"w1:p2": "a"})
	s.PruneDeadClaimsBefore(ctx, "local", "session-a", []string{"w1:other"}, "2001-01-01T00:00:00.000Z")
	got, err = s.ClaimsForSession(ctx, "local", "session-a")
	want(t, got, err, nil)
	got, err = s.ClaimsForSession(ctx, "local", "test")
	want(t, got, err, map[string]string{"w1:p2": "b"})
}

func TestClaimHostSessionIsRequiredButParentRunIsAuditOnly(t *testing.T) {
	s, raw, _ := setup(t)
	must(t, s.ClaimForRun(ctx, "a", "previous-run", "w1:p2"))
	var run, session string
	must(t, raw.QueryRow("SELECT parent_run_id, herdr_session FROM spawn_claims WHERE pane_id='w1:p2'").Scan(&run, &session))
	if run != "previous-run" || session != "test" {
		t.Fatal(run, session)
	}
	exec(t, raw, "UPDATE runs SET state='stopped' WHERE id='run-a'")
	must(t, s.Claim(ctx, "a", "w1:p3"))
	var parent sql.NullString
	must(t, raw.QueryRow("SELECT parent_run_id FROM spawn_claims WHERE pane_id='w1:p3'").Scan(&parent))
	if parent.Valid {
		t.Fatal(parent.String)
	}
	got, err := s.ClaimsForHost(ctx, "local")
	want(t, got, err, map[string]string{"w1:p2": "a", "w1:p3": "a"})
	exec(t, raw, "UPDATE projects SET host='unconfigured-host' WHERE id='p'")
	if s.Claim(ctx, "a", "w1:p4") == nil {
		t.Fatal("missing host session evidence must be refused")
	}
}
