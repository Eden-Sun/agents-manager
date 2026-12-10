package expectreq

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var bg = context.Background()

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p', '/tmp/p', 'p', 'local', 't');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES
  ('a', 'p', 'a', 'claude', 'ta', 't'), ('b', 'p', 'b', 'claude', 'tb', 't'), ('c', 'p', 'c', 'claude', 'tc', 't');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('cb', 'b', 't'), ('cc', 'c', 't');
`

func newStore(t *testing.T) *Store {
	s, _ := testdb.ShadowStore(t, seed)
	return &Store{DB: s, Locks: relay.NewLocks()}
}

func (s *Store) execT(t *testing.T, stmt string, args ...any) {
	t.Helper()
	if _, err := s.exec(bg, stmt, args...); err != nil {
		t.Fatal(err)
	}
}

func (s *Store) count(t *testing.T, stmt string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := s.DB.Read(func(q db.CoreConn) error {
		_, err := scanOne(bg, q, stmt, args, &n)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func req(text string) Request {
	return Request{Sender: "a", Target: "b", CRID: "stable-key", Text: text}
}

func (s *Store) mk(t *testing.T, r Request) *Created {
	t.Helper()
	c, err := s.Create(bg, r)
	if err != nil {
		t.Fatal(err)
	}
	c.Unlock()
	return c
}

func TestSameAuthenticatedRequestIDCreatesOnlyOnce(t *testing.T) {
	s := newStore(t)
	first := s.mk(t, req("please answer"))
	again := s.mk(t, req("please answer"))
	if !first.Inserted || again.Inserted || first.ID != again.ID || again.State != "pending" || again.Turn != nil {
		t.Fatalf("%+v %+v", first, again)
	}
	if n := s.count(t, "SELECT COUNT(*) FROM relay_requests WHERE from_bot_id='a' AND to_bot_id='b'"); n != 1 {
		t.Fatal(n)
	}
	if e, err := s.Existing(bg, req("x")); err != nil || e == nil || e.ID != first.ID || e.Text != "please answer" || e.Files != "[]" || e.State != "pending" {
		t.Fatalf("%+v %v", e, err)
	}
}

func TestConcurrentCreatesWithTheSameRequestIDMakeOneRow(t *testing.T) {
	s := newStore(t)
	var wg sync.WaitGroup
	out := make([]*Created, 16)
	errs := make([]error, 16)
	for i := range out {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c, err := s.Create(bg, req("same"))
			if err == nil {
				c.Unlock()
			}
			out[i], errs[i] = c, err
		}(i)
	}
	wg.Wait()
	inserted := 0
	for i, c := range out {
		if errs[i] != nil || c.ID != out[0].ID {
			t.Fatalf("%d: %+v %v", i, c, errs[i])
		}
		if c.Inserted {
			inserted++
		}
	}
	if inserted != 1 || s.count(t, "SELECT COUNT(*) FROM relay_requests") != 1 {
		t.Fatal(inserted)
	}
}

func TestAReusedRequestIDWithDifferentContentIsAConflict(t *testing.T) {
	s := newStore(t)
	s.mk(t, req("work"))
	for _, r := range []Request{req("different"), {Sender: "a", Target: "b", CRID: "stable-key", Text: "work", Attachments: []string{"f1"}}} {
		_, err := s.Create(bg, r)
		var lc *ports.LcError
		if !errors.As(err, &lc) || lc.Kind != ports.LcConflict || lc.Body["reason"] != "client_request_id reused with different request" || lc.Body["error"] != "conflict" {
			t.Fatalf("%v", err)
		}
	}
}

func TestRetryingAClusterRequestAfterItMovedReturnsTheOriginal(t *testing.T) {
	s := newStore(t)
	cluster := "haiku"
	r := Request{Sender: "a", Target: "b", CRID: "stable-key", Text: "work", Cluster: &cluster}
	first := s.mk(t, r)
	s.execT(t, "UPDATE relay_requests SET to_bot_id='c', redirected_from=NULL WHERE id=?", first.ID)
	for _, state := range []string{"pending", "delivered", "answered"} {
		s.execT(t, "UPDATE relay_requests SET state=? WHERE id=?", state, first.ID)
		e, err := s.Existing(bg, r)
		if err != nil || e == nil || e.ID != first.ID || e.State != state {
			t.Fatalf("%s: %+v %v", state, e, err)
		}
		again := s.mk(t, r)
		if again.ID != first.ID || again.Inserted || again.State != state {
			t.Fatalf("%s: %+v", state, again)
		}
		if n := s.count(t, "SELECT COUNT(*) FROM relay_requests WHERE from_bot_id='a'"); n != 1 {
			t.Fatalf("%s: %d", state, n)
		}
	}
	r.Text = "different"
	if _, err := s.Create(bg, r); err == nil {
		t.Fatal("same key with different text stays a conflict")
	}
}

func TestARedirectedRequestIsFoundUnderItsOriginalTarget(t *testing.T) {
	s := newStore(t)
	first := s.mk(t, req("x"))
	s.execT(t, "UPDATE relay_requests SET to_bot_id='c', redirected_from='b' WHERE id=?", first.ID)
	if e, _ := s.Existing(bg, req("x")); e == nil || e.ID != first.ID {
		t.Fatalf("%+v", e)
	}
}

func TestTheFirstRequestHoldsItsLockAndSeesATerminalStateSetMeanwhile(t *testing.T) {
	for _, terminal := range []string{"failed", "delivered"} {
		s := newStore(t)
		var seenLocked bool
		s.AfterInsert = func(ctx context.Context, crid string) {
			var id string
			_ = s.DB.Read(func(q db.CoreConn) error {
				_, err := scanOne(ctx, q, "SELECT id FROM relay_requests WHERE client_request_id=?", []any{crid}, &id)
				return err
			})
			if _, ok := s.Locks.TryLock("relay-request:" + id); !ok {
				seenLocked = true
			}
			if terminal == "delivered" {
				s.execT(t, "INSERT INTO turns(id,conversation_id,origin,status,delivery,created_at) VALUES('tt','cb','web','in_flight','ok','t')")
				s.execT(t, "UPDATE relay_requests SET state='delivered',to_turn_id='tt' WHERE client_request_id=?", crid)
			} else {
				s.execT(t, "UPDATE relay_requests SET state='failed' WHERE client_request_id=?", crid)
			}
		}
		c, err := s.Create(bg, req("work"))
		if err != nil {
			t.Fatal(err)
		}
		if !seenLocked || c.State != terminal || (terminal == "delivered") != (c.Turn != nil && *c.Turn == "tt") {
			t.Fatalf("%s: %+v locked=%v", terminal, c, seenLocked)
		}
		if _, ok := s.Locks.TryLock("relay-request:" + c.ID); ok {
			t.Fatal("the lock is held until the caller unlocks")
		}
		c.Unlock()
		if unlock, ok := s.Locks.TryLock("relay-request:" + c.ID); !ok {
			t.Fatal("unlocked")
		} else {
			unlock()
		}
	}
}

func TestARelayMadeDuringARelayedTurnRecordsItsOrigin(t *testing.T) {
	s := newStore(t)
	s.execT(t, "INSERT INTO turns(id,conversation_id,origin,status,delivery,created_at) VALUES('tb','cb','web','in_flight','ok','t')")
	s.execT(t, "INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,to_turn_id,state,created_at) VALUES('first','a','b','o1','x','[]','tb','delivered','t')")
	hop := s.mk(t, Request{Sender: "b", Target: "c", CRID: "hop-c", Text: "轉給 C"})
	var origin *string
	_ = s.DB.Read(func(q db.CoreConn) error {
		_, err := scanOne(bg, q, "SELECT origin_request_id FROM relay_requests WHERE id=?", []any{hop.ID}, &origin)
		return err
	})
	if origin == nil || *origin != "first" {
		t.Fatalf("%v", origin)
	}
	s.execT(t, "UPDATE turns SET status='completed' WHERE id='tb'")
	own := s.mk(t, Request{Sender: "b", Target: "a", CRID: "own-d", Text: "B 自己的事"})
	_ = s.DB.Read(func(q db.CoreConn) error {
		_, err := scanOne(bg, q, "SELECT origin_request_id FROM relay_requests WHERE id=?", []any{own.ID}, &origin)
		return err
	})
	if origin != nil {
		t.Fatal("not relaying: no origin")
	}
}

func TestFailAndAttachOnlyTouchAPendingUndeliveredRequest(t *testing.T) {
	s := newStore(t)
	c := s.mk(t, req("x"))
	s.execT(t, "INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,client_request_id,created_at) VALUES('tq','cb',NULL,'external','queued','pending','relay-request:"+c.ID+"','t')")
	if ok, err := s.FailUndelivered(bg, c.ID, "relay-request:"+c.ID); ok || err != nil {
		t.Fatal("a turn with the delivery key exists: keep it pending")
	}
	if ok, err := s.AttachTurn(bg, c.ID, "tq"); !ok || err != nil {
		t.Fatal(err)
	}
	if st, turn, _ := s.State(bg, c.ID); st != "pending" || turn == nil || *turn != "tq" {
		t.Fatal(st, turn)
	}
	s.execT(t, "INSERT INTO turns(id,conversation_id,origin,status,delivery,delivery_verified,client_request_id,created_at) VALUES('tv','cb','external','in_flight','ok',1,'v','t')")
	if ok, _ := s.AttachTurn(bg, c.ID, "tv"); !ok {
		t.Fatal()
	}
	if st, _, _ := s.State(bg, c.ID); st != "delivered" {
		t.Fatal(st)
	}
	d := s.mk(t, Request{Sender: "a", Target: "c", CRID: "k2", Text: "y"})
	if ok, _ := s.FailUndelivered(bg, d.ID, "relay-request:"+d.ID); !ok {
		t.Fatal("no turn: fail")
	}
	var reason string
	_ = s.DB.Read(func(q db.CoreConn) error {
		_, err := scanOne(bg, q, "SELECT error FROM relay_requests WHERE id=?", []any{d.ID}, &reason)
		return err
	})
	if reason != Undeliverable {
		t.Fatal(reason)
	}
	if ok, _ := s.AttachTurn(bg, d.ID, "tv"); ok {
		t.Fatal("a failed request takes no turn")
	}
	e := s.mk(t, Request{Sender: "b", Target: "c", CRID: "k3", Text: "z"})
	if err := s.Fail(bg, e.ID, "api_total_cap_reached:cap=$1:spent=$2"); err != nil {
		t.Fatal(err)
	}
	if st, _, _ := s.State(bg, e.ID); st != "failed" {
		t.Fatal(st)
	}
	if busy, _ := s.APIInFlight(bg, "b"); !busy {
		t.Fatal("tv is in flight")
	}
	if busy, _ := s.APIInFlight(bg, "c"); busy {
		t.Fatal()
	}
	if f, _ := Files([]string{"<a>&"}); f != `["<a>&"]` {
		t.Fatal(f)
	}
}

func TestExpectResultSQLIsRustsWordForWord(t *testing.T) {
	src, err := os.ReadFile("../../../../daemon/src/api.rs")
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{ExistingSQL, InsertSQL, RereadSQL, StateSQL, FailSQL, FailUndeliveredSQL, AttachTurnSQL, APIInFlightSQL, reusedMessage, Undeliverable} {
		if !strings.Contains(string(src), q) {
			t.Fatalf("api.rs no longer has %q", q)
		}
	}
}
