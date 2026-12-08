package lineage

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const projectSeed = `
INSERT INTO projects(id,path,label,created_at) VALUES('p1','/test/p1','p1','t');
INSERT INTO projects(id,path,label,created_at) VALUES('p2','/test/p2','p2','t');`

type store struct {
	t  *testing.T
	rw *sql.DB
}

func newStore(t *testing.T) store {
	t.Helper()
	dir, _ := testdb.Fresh(t, projectSeed)
	rw, err := db.OpenRW(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rw.Close() })
	return store{t, rw}
}

func tx[T any](s store, fn func(context.Context, *sql.Tx) (T, error)) (T, error) {
	var out T
	err := db.WithWriteTx(context.Background(), s.rw, func(t *sql.Tx) error {
		var err error
		out, err = fn(context.Background(), t)
		return err
	})
	return out, err
}

func (s store) must(err error) {
	s.t.Helper()
	if err != nil {
		s.t.Fatal(err)
	}
}

func (s store) create(p, line, id string, f Fields) (Session, error) {
	return tx(s, func(c context.Context, t *sql.Tx) (Session, error) { return createInTx(c, t, p, line, id, f) })
}

func (s store) advance(p, line, id string, f Fields) (Advanced, error) {
	return tx(s, func(c context.Context, t *sql.Tx) (Advanced, error) {
		return advanceInTx(c, t, p, line, id, f, db.Now())
	})
}

func (s store) advanceClaim(p, line, claim string, f Fields) (Advanced, error) {
	return tx(s, func(c context.Context, t *sql.Tx) (Advanced, error) {
		return advanceWithClaimInTx(c, t, p, line, claim, nil, f)
	})
}

func (s store) claim(p, line, mode string, holder, backup, work *string) (Claimed, error) {
	return tx(s, func(c context.Context, t *sql.Tx) (Claimed, error) {
		return claimInTx(c, t, p, line, mode, holder, backup, work)
	})
}

func (s store) abandon(p, id string) (Claim, error) {
	return tx(s, func(c context.Context, t *sql.Tx) (Claim, error) { return abandonInTx(c, t, p, id) })
}

func (s store) setWork(p, id, work string) (Claim, error) {
	return tx(s, func(c context.Context, t *sql.Tx) (Claim, error) { return setWorkSessionInTx(c, t, p, id, work) })
}

func (s store) retire(p, id string) (Session, error) {
	return tx(s, func(c context.Context, t *sql.Tx) (Session, error) { return retireInTx(c, t, p, id) })
}

func (s store) record(p, id string, total usage, contextTokens int64) bool {
	ok, err := tx(s, func(c context.Context, t *sql.Tx) (bool, error) {
		return recordRolloutInTx(c, t, p, id, total, contextTokens)
	})
	s.must(err)
	return ok
}

func (s store) session(p, id string) *Session {
	v, err := sessionByID(context.Background(), s.rw, p, id)
	s.must(err)
	return v
}

func (s store) claimRow(p, id string) Claim {
	v, err := claimByID(context.Background(), s.rw, p, id)
	s.must(err)
	return *v
}

func (s store) states(p, line string) []string {
	rows, err := s.rw.Query("SELECT session_id || ':' || state FROM lineage_sessions WHERE project_id = ? AND line = ? ORDER BY session_id", p, line)
	s.must(err)
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var v string
		s.must(rows.Scan(&v))
		out = append(out, v)
	}
	return out
}

func (s store) wantStates(p, line string, want ...string) {
	s.t.Helper()
	if got := s.states(p, line); !reflect.DeepEqual(got, want) {
		s.t.Fatalf("states %s/%s = %v, want %v", p, line, got, want)
	}
}

func (s store) wantSQLError(query, contains string, args ...any) {
	s.t.Helper()
	_, err := s.rw.Exec(query, args...)
	if err == nil || !strings.Contains(err.Error(), contains) {
		s.t.Fatalf("%s: %v, want %s", query, err, contains)
	}
}

func wantReason(t *testing.T, err error, reason string) *apierr.Error {
	t.Helper()
	var e *apierr.Error
	if !errors.As(err, &e) || e.Body["reason"] != reason {
		t.Fatalf("err = %v, want %s", err, reason)
	}
	return e
}

func str(s string) *string { return &s }
func num(n int64) *int64   { return &n }

func val(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func TestAResumeClaimLeftOnAMovedCheckpointDoesNotBlockTheLine(t *testing.T) {
	s := newStore(t)
	_, err := s.advance("p1", "web", "s1", Fields{})
	s.must(err)
	stale, err := s.claim("p1", "web", "resume", nil, str("bak"), nil)
	s.must(err)
	fork, err := s.claim("p1", "web", "fork", nil, nil, str("w1"))
	s.must(err)
	_, err = s.claim("p1", "web", "resume", nil, nil, nil)
	wantReason(t, err, "lineage_line_busy")
	_, err = s.advanceClaim("p1", "web", fork.Claim.ID, Fields{})
	s.must(err)
	fresh, err := s.claim("p1", "web", "resume", nil, nil, nil)
	s.must(err)
	if fresh.Checkpoint.SessionID != "w1" || s.claimRow("p1", stale.Claim.ID).State != "abandoned" {
		t.Fatalf("fresh = %+v", fresh)
	}
}

func TestAResumeClaimOnAStaleBaseIsReplaced(t *testing.T) {
	s := newStore(t)
	_, err := s.advance("p1", "web", "s1", Fields{})
	s.must(err)
	old, err := s.claim("p1", "web", "resume", nil, nil, nil)
	s.must(err)
	_, err = s.rw.Exec("UPDATE lineage_claims SET base_session_id = 'gone' WHERE id = ?", old.Claim.ID)
	s.must(err)
	_, err = s.claim("p1", "web", "resume", nil, nil, nil)
	s.must(err)
	if s.claimRow("p1", old.Claim.ID).State != "abandoned" {
		t.Fatal("stale resume claim still open")
	}
}

func TestALineHoldsAtMostOneCheckpoint(t *testing.T) {
	s := newStore(t)
	_, err := s.advance("p1", "web", "s1", Fields{})
	s.must(err)
	_, err = s.create("p1", "web", "s2", Fields{})
	s.must(err)
	s.wantSQLError("UPDATE lineage_sessions SET state='checkpoint' WHERE session_id='s2'", "UNIQUE")
	s.wantSQLError("INSERT INTO lineage_sessions(id,project_id,line,session_id,state,created_at,updated_at)VALUES('x','p1','web','s3','checkpoint','t','t')", "UNIQUE")
	_, err = s.advance("p1", "quota", "s4", Fields{})
	s.must(err)
	_, err = s.advance("p2", "web", "s1", Fields{})
	s.must(err)
	_, err = s.create("p1", "web", "s5", Fields{})
	s.must(err)
	_, err = s.retire("p1", "s5")
	s.must(err)
	_, err = s.retire("p1", "s2")
	s.must(err)
	s.wantStates("p1", "web", "s1:checkpoint", "s2:retired", "s5:retired")
}

func TestSchemaRejectsUnknownRoleStateAndDuplicateSession(t *testing.T) {
	s := newStore(t)
	for _, c := range [][2]string{{"boss", "active"}, {"worker", "paused"}} {
		s.wantSQLError("INSERT INTO lineage_sessions(id,project_id,line,role,session_id,state,created_at,updated_at)VALUES(?,'p1','web',?,'s',?,'t','t')", "CHECK", db.NewULID(), c[0], c[1])
	}
	for _, kind := range []string{"claude", "grok", "agy", "claude-api", ""} {
		s.wantSQLError("INSERT INTO lineage_sessions(id,project_id,line,kind,session_id,created_at,updated_at)VALUES(?,'p1','web',?,'k','t','t')", "CHECK", db.NewULID(), kind)
	}
	bad := Fields{Kind: str("claude")}
	for _, err := range []error{second(s.create("p1", "web", "k", bad)), second(s.advance("p1", "web", "k", bad))} {
		if db.SQLiteCode(err) != db.SQLiteConstraint || apierr.FromWrite(err).Status != 502 {
			t.Fatalf("err = %v", err)
		}
	}
	_, err := s.create("p1", "web", "s1", Fields{})
	s.must(err)
	s.wantSQLError("UPDATE lineage_sessions SET kind='claude' WHERE session_id='s1'", "CHECK")
	if _, err := s.advance("p1", "web", "s1", bad); err == nil {
		t.Fatal("advance with a bad kind passed")
	}
	s.wantStates("p1", "web", "s1:active")
	s.wantSQLError("INSERT INTO lineage_sessions(id,project_id,line,session_id,created_at,updated_at)VALUES('y','p1','quota','s1','t','t')", "UNIQUE")
	s.wantSQLError("INSERT INTO lineage_sessions(id,project_id,line,session_id,created_at,updated_at)VALUES('z','nope','web','s9','t','t')", "FOREIGN KEY")
}

func second[T any](_ T, err error) error { return err }

func TestAdvanceMovesTheCheckpointAndRetiresTheOldOne(t *testing.T) {
	s := newStore(t)
	first, err := s.advance("p1", "web", "s1", Fields{HeadSHA: str("aaaaaaa"), Summary: str("seed")})
	s.must(err)
	if first.Session.State != "checkpoint" || first.Session.Role != "worker" || first.Session.Kind != "codex" || first.Retired != nil || first.Session.ParentSessionID != nil {
		t.Fatalf("first = %+v", first)
	}
	_, err = s.create("p1", "web", "s2", Fields{ParentSessionID: str("s1"), Summary: str("wip")})
	s.must(err)
	next, err := s.advance("p1", "web", "s2", Fields{HeadSHA: str("bbbbbbb")})
	s.must(err)
	got := []string{next.Retired.SessionID, next.Retired.State, next.Session.State, val(next.Session.HeadSHA), val(next.Session.Summary), val(next.Session.ParentSessionID)}
	if !reflect.DeepEqual(got, []string{"s1", "retired", "checkpoint", "bbbbbbb", "wip", "s1"}) {
		t.Fatalf("next = %v", got)
	}
	third, err := s.advance("p1", "web", "s3", Fields{})
	s.must(err)
	fourth, err := s.advance("p1", "web", "s4", Fields{ParentSessionID: str("s1")})
	s.must(err)
	again, err := s.advance("p1", "web", "s4", Fields{})
	s.must(err)
	back, err := s.advance("p1", "web", "s2", Fields{})
	s.must(err)
	if val(third.Session.ParentSessionID) != "s2" || val(fourth.Session.ParentSessionID) != "s1" || again.Retired != nil || back.Retired.SessionID != "s4" {
		t.Fatalf("chain: %+v %+v %+v %+v", third, fourth, again, back)
	}
	s.wantStates("p1", "web", "s1:retired", "s2:checkpoint", "s3:retired", "s4:retired")
}

func TestAdvanceRefusesASessionOfAnotherLineAndChangesNothing(t *testing.T) {
	s := newStore(t)
	_, err := s.advance("p1", "web", "s1", Fields{})
	s.must(err)
	_, err = s.advance("p1", "quota", "q1", Fields{})
	s.must(err)
	_, err = s.advance("p1", "web", "q1", Fields{})
	if wantReason(t, err, "lineage_line_mismatch").Body["session_line"] != "quota" {
		t.Fatal(err)
	}
	s.wantStates("p1", "web", "s1:checkpoint")
	s.wantStates("p1", "quota", "q1:checkpoint")
}

func TestCreateAndRetireStayInsideTheProject(t *testing.T) {
	s := newStore(t)
	made, err := s.create("p1", "web", "s1", Fields{Role: str("thinker"), ContextTokens: num(1200)})
	s.must(err)
	_, err = s.create("p1", "quota", "s1", Fields{})
	wantReason(t, err, "lineage_session_exists")
	_, err = s.create("p2", "web", "s1", Fields{})
	s.must(err)
	_, err = s.retire("p2", "nope")
	wantReason(t, err, "lineage_session_not_found")
	r, err := s.retire("p2", "s1")
	s.must(err)
	again, err := s.retire("p2", "s1")
	s.must(err)
	if r.State != "retired" || !reflect.DeepEqual(r, again) || made.State != "active" || made.Role != "thinker" || *made.ContextTokens != 1200 {
		t.Fatalf("%+v %+v %+v", made, r, again)
	}
	s.wantStates("p1", "web", "s1:active")
}

func TestClaimResumeIsExclusivePerLineAndForkClaimsCoexist(t *testing.T) {
	s := newStore(t)
	_, err := s.claim("p1", "web", "resume", str("bot-1"), str("b1"), nil)
	wantReason(t, err, "lineage_checkpoint_not_found")
	_, err = s.advance("p1", "web", "s1", Fields{HeadSHA: str("aaaaaaa")})
	s.must(err)
	c1, err := s.claim("p1", "web", "resume", str("bot-1"), str("b1"), nil)
	s.must(err)
	got := []string{c1.Claim.Mode, c1.Claim.State, c1.Claim.BaseSessionID, val(c1.Claim.HolderBotID), val(c1.Claim.BackupSessionID), val(c1.Claim.BaseHeadSHA), c1.Checkpoint.SessionID}
	if !reflect.DeepEqual(got, []string{"resume", "open", "s1", "bot-1", "b1", "aaaaaaa", "s1"}) {
		t.Fatalf("c1 = %v", got)
	}
	_, err = s.claim("p1", "web", "resume", str("bot-2"), str("b2"), nil)
	if wantReason(t, err, "lineage_line_busy").Body["claim"].(Claim).ID != c1.Claim.ID {
		t.Fatal(err)
	}
	s.wantSQLError("INSERT INTO lineage_claims (id, project_id, line, mode, base_session_id, state, created_at, updated_at) VALUES ('x', 'p1', 'web', 'resume', 's1', 'open', 't', 't')", "UNIQUE")
	f1, err := s.claim("p1", "web", "fork", nil, nil, str("w1"))
	s.must(err)
	f2, err := s.claim("p1", "web", "fork", str("bot-2"), nil, str("w2"))
	s.must(err)
	for _, p := range [][2]string{{"p1", "quota"}, {"p2", "web"}} {
		_, err = s.advance(p[0], p[1], "q-"+p[0], Fields{})
		s.must(err)
		_, err = s.claim(p[0], p[1], "resume", nil, nil, nil)
		s.must(err)
	}
	ab, err := s.abandon("p1", c1.Claim.ID)
	s.must(err)
	c2, err := s.claim("p1", "web", "resume", nil, str("b3"), nil)
	s.must(err)
	if ab.State != "abandoned" || f1.Claim.ID == f2.Claim.ID || c2.Claim.ID == c1.Claim.ID || c2.Checkpoint.SessionID != "s1" {
		t.Fatalf("%+v %+v", ab, c2)
	}
}

func TestAdvanceWithClaimChecksStateLineAndCheckpointVersion(t *testing.T) {
	s := newStore(t)
	_, err := s.advance("p1", "web", "s1", Fields{HeadSHA: str("aaaaaaa")})
	s.must(err)
	res, err := s.claim("p1", "web", "resume", str("bot-1"), str("b1"), nil)
	s.must(err)
	f1, err := s.claim("p1", "web", "fork", nil, nil, str("w1"))
	s.must(err)
	f2, err := s.claim("p1", "web", "fork", nil, nil, str("w2"))
	s.must(err)
	_, err = s.advanceClaim("p1", "quota", res.Claim.ID, Fields{})
	wantReason(t, err, "lineage_line_mismatch")
	_, err = s.advanceClaim("p2", "web", res.Claim.ID, Fields{})
	wantReason(t, err, "lineage_claim_not_found")
	_, err = s.abandon("p2", res.Claim.ID)
	wantReason(t, err, "lineage_claim_not_found")
	_, err = tx(s, func(c context.Context, x *sql.Tx) (Advanced, error) {
		return advanceWithClaimInTx(c, x, "p1", "web", f1.Claim.ID, str("other"), Fields{})
	})
	if e := wantReason(t, err, "lineage_claim_session_mismatch"); e.Body["expected_session_id"] != "w1" || e.Body["session_id"] != "other" {
		t.Fatal(e.Body)
	}
	adv, err := s.advanceClaim("p1", "web", res.Claim.ID, Fields{HeadSHA: str("bbbbbbb"), Summary: str("resumed")})
	s.must(err)
	if adv.Session.SessionID != "s1" || val(adv.Session.HeadSHA) != "bbbbbbb" || adv.Retired != nil || adv.Claim.State != "advanced" {
		t.Fatalf("%+v", adv)
	}
	_, err = s.advanceClaim("p1", "web", res.Claim.ID, Fields{})
	wantReason(t, err, "lineage_claim_closed")
	_, err = s.abandon("p1", res.Claim.ID)
	wantReason(t, err, "lineage_claim_closed")
	moved, err := s.advanceClaim("p1", "web", f1.Claim.ID, Fields{HeadSHA: str("ccccccc")})
	s.must(err)
	if moved.Session.SessionID != "w1" || moved.Retired.SessionID != "s1" || moved.Claim.State != "advanced" {
		t.Fatalf("%+v", moved)
	}
	_, err = s.advanceClaim("p1", "web", f2.Claim.ID, Fields{})
	if wantReason(t, err, "lineage_claim_closed").Body["claim"].(Claim).State != "abandoned" || s.session("p1", "w2") != nil {
		t.Fatal(err)
	}
	s.wantStates("p1", "web", "s1:retired", "w1:checkpoint")
	for i := 0; i < 2; i++ {
		ab, err := s.abandon("p1", f2.Claim.ID)
		s.must(err)
		if ab.State != "abandoned" {
			t.Fatalf("%+v", ab)
		}
	}
}

func TestAMovedCheckpointAndAForkWithoutWorkSessionAreRefused(t *testing.T) {
	s := newStore(t)
	_, err := s.advance("p1", "web", "s1", Fields{})
	s.must(err)
	bare, err := s.claim("p1", "web", "fork", nil, nil, nil)
	s.must(err)
	_, err = s.advanceClaim("p1", "web", bare.Claim.ID, Fields{})
	var e *apierr.Error
	if !errors.As(err, &e) || e.Status != 400 || e.Body["field"] != "work_session_id" {
		t.Fatal(err)
	}
	_, err = s.retire("p1", "s1")
	s.must(err)
	_, err = s.advanceClaim("p1", "web", bare.Claim.ID, Fields{})
	if v, _ := wantReason(t, err, "lineage_checkpoint_moved").Body["checkpoint"].(*Session); v != nil {
		t.Fatal(v)
	}
}

func TestSetClaimWorkSessionAndInferredLineAdvance(t *testing.T) {
	s := newStore(t)
	_, err := s.advance("p1", "web", "s1", Fields{})
	s.must(err)
	res, err := s.claim("p1", "web", "resume", nil, str("bak"), nil)
	s.must(err)
	_, err = s.setWork("p1", res.Claim.ID, "w0")
	var e *apierr.Error
	if !errors.As(err, &e) || e.Status != 400 || e.Body["field"] != "mode" {
		t.Fatal(err)
	}
	_, err = s.abandon("p1", res.Claim.ID)
	s.must(err)
	fork, err := s.claim("p1", "web", "fork", nil, nil, nil)
	s.must(err)
	updated, err := s.setWork("p1", fork.Claim.ID, "w-new")
	s.must(err)
	adv, err := s.advanceClaim("p1", "", fork.Claim.ID, Fields{HeadSHA: str("1234567")})
	s.must(err)
	if val(updated.WorkSessionID) != "w-new" || adv.Session.SessionID != "w-new" || adv.Session.Line != "web" {
		t.Fatalf("%+v %+v", updated, adv)
	}
	_, err = s.setWork("p1", fork.Claim.ID, "w-late")
	wantReason(t, err, "lineage_claim_closed")
}

func TestStaleOpenForkClaimsAreAbandonedWhenCheckpointAdvances(t *testing.T) {
	s := newStore(t)
	_, err := s.advance("p1", "web", "s1", Fields{})
	s.must(err)
	f1, err := s.claim("p1", "web", "fork", nil, nil, str("w1"))
	s.must(err)
	f2, err := s.claim("p1", "web", "fork", nil, nil, str("w2"))
	s.must(err)
	_, err = s.advanceClaim("p1", "web", f1.Claim.ID, Fields{})
	s.must(err)
	if s.claimRow("p1", f2.Claim.ID).State != "abandoned" {
		t.Fatal("stale fork claim still open")
	}
	_, err = s.advanceClaim("p1", "web", f2.Claim.ID, Fields{})
	wantReason(t, err, "lineage_claim_closed")
}

func TestRecordRolloutTokensSubtractsAncestorsAndFlagsUnrecordedParent(t *testing.T) {
	s := newStore(t)
	_, err := s.advance("p1", "web", "s0", Fields{})
	s.must(err)
	check := func(id string, in, cached, out int64, parent bool) {
		t.Helper()
		r := s.session("p1", id)
		if r.InputTokens != in || r.CachedInputTokens != cached || r.OutputTokens != out || r.TokensIncludeParent != parent {
			t.Fatalf("%s = %+v", id, r)
		}
	}
	s.record("p1", "s0", usage{100_000, 80_000, 2_000}, 50_000)
	check("s0", 100_000, 80_000, 2_000, false)
	if *s.session("p1", "s0").ContextTokens != 50_000 {
		t.Fatal("context")
	}
	_, err = s.create("p1", "web", "s1", Fields{ParentSessionID: str("s0")})
	s.must(err)
	for i := 0; i < 2; i++ {
		s.record("p1", "s1", usage{120_000, 95_000, 2_500}, 60_000)
		check("s1", 20_000, 15_000, 500, false)
	}
	_, err = s.create("p1", "web", "s2", Fields{ParentSessionID: str("s1")})
	s.must(err)
	s.record("p1", "s2", usage{135_000, 108_000, 2_800}, 65_000)
	check("s2", 15_000, 13_000, 300, false)
	_, err = s.create("p1", "quota", "orphan", Fields{ParentSessionID: str("missing-parent")})
	s.must(err)
	s.record("p1", "orphan", usage{50_000, 40_000, 1_000}, -1)
	check("orphan", 50_000, 40_000, 1_000, true)
	if s.session("p1", "orphan").ContextTokens != nil || s.record("p1", "unregistered", usage{1, 1, 1}, -1) {
		t.Fatal("orphan context or unregistered session")
	}
}
