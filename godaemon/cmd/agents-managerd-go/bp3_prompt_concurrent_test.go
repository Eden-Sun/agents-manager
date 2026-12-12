package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
)

type bp3Barrier struct {
	mu      sync.Mutex
	left    int
	open    chan struct{}
	release func()
}

func newBP3Barrier(n int, release func()) *bp3Barrier {
	return &bp3Barrier{left: n, open: make(chan struct{}), release: release}
}

func (b *bp3Barrier) wait() {
	b.mu.Lock()
	b.left--
	last := b.left == 0
	b.mu.Unlock()
	if last {
		if b.release != nil {
			b.release()
		}
		close(b.open)
	}
	<-b.open
}

type bp3Policy struct {
	relay.Policy
	checked *bp3Barrier
}

func (p bp3Policy) PromptBasis(ctx context.Context, from, to string, admission relay.Admission) (*string, error) {
	basis, err := p.Policy.PromptBasis(ctx, from, to, admission)
	p.checked.wait()
	return basis, err
}

type bp3CountPrompts struct {
	apicore.Prompter
	calls *atomic.Int64
}

func (p bp3CountPrompts) PromptFromAPIQueueIfBusy(ctx context.Context, bot, text, crid string, attachments []string, src prompt.RelaySrc, sendNow bool, clearDraft *string) (ports.PromptOut, error) {
	p.calls.Add(1)
	return p.Prompter.PromptFromAPIQueueIfBusy(ctx, bot, text, crid, attachments, src, sendNow, clearDraft)
}

func TestSimultaneousSendsOfOneRequestIDQueueItOnceWhileTheSweepRuns(t *testing.T) {
	e := bp1Core(t)
	const senders = 4
	var prompts atomic.Int64
	checked := newBP3Barrier(senders, nil)
	inserted := newBP3Barrier(senders, func() {
		e.c.api.relay.deps.Sweep(context.Background())
		if n := e.count("SELECT COUNT(*) FROM turns"); n != 0 {
			t.Errorf("the sweep sent a request its sender is still sending: %d turns", n)
		}
	})
	e.runtime(func(rt *apicore.Runtime) {
		requests := *rt.Requests
		requests.AfterInsert = func(context.Context, string) { inserted.wait() }
		rt.Requests = &requests
		rt.Policy = bp3Policy{rt.Policy, checked}
		rt.Prompt = bp3CountPrompts{rt.Prompt, &prompts}
	})
	answers := make([]*httptest.ResponseRecorder, senders)
	var wg sync.WaitGroup
	for i := range senders {
		wg.Go(func() {
			answers[i] = e.post(bp2Target, bp2Body("please answer", "bp3-race", ""), bp1AsBot("bp1-a", "bp1-token-a"))
		})
	}
	wg.Wait()
	request, queued := e.json(answers[0])["request_id"], 0
	for i, w := range answers {
		v := e.json(w)
		if w.Code != http.StatusOK || v["request_id"] != request || request == nil {
			t.Fatalf("sender %d: %d %s, another got request %v", i, w.Code, w.Body, request)
		}
		if v["delivery"] == "queued" {
			queued++
		} else if v["state"] != "pending" {
			t.Fatalf("sender %d lost the race and must be told the stored state: %s", i, w.Body)
		}
	}
	if queued != 1 || prompts.Load() != 1 {
		t.Fatalf("%d senders were told it is queued, %d prompts were sent", queued, prompts.Load())
	}
	e.c.api.relay.deps.Sweep(context.Background())
	if n := e.count("SELECT COUNT(*) FROM relay_requests WHERE client_request_id='bp3-race'"); n != 1 {
		t.Fatalf("%d requests for one id", n)
	}
	if turns, linked := e.count("SELECT COUNT(*) FROM turns"), e.count("SELECT COUNT(*) FROM relay_requests r JOIN turns t ON t.id=r.to_turn_id AND t.status='queued' WHERE r.id=? AND r.state='pending'", request); turns != 1 || linked != 1 {
		t.Fatalf("%d turns, %d linked to the request", turns, linked)
	}
	if sent := e.herdrWrites(); len(sent) != 0 {
		t.Fatalf("a busy target is never typed into: %+v", sent)
	}
}

func TestTheSweepSkipsARequestStillBeingSentAndItsTerminalStateStands(t *testing.T) {
	for _, terminal := range []string{"failed", "delivered"} {
		t.Run(terminal, func(t *testing.T) {
			e := bp1Core(t)
			e.runtime(func(rt *apicore.Runtime) {
				requests := *rt.Requests
				requests.AfterInsert = func(ctx context.Context, crid string) {
					e.c.api.relay.deps.Sweep(ctx)
					if state := apibotScalar(t, e.c, "SELECT state FROM relay_requests WHERE client_request_id=?", crid); state != "pending" || e.count("SELECT COUNT(*) FROM turns") != 0 {
						t.Errorf("the sweep must skip the locked request, it is %s", state)
					}
					if terminal == "delivered" {
						apibotExec(t, e.c, "INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES('bp3-turn','bp1-conv-b','bp1-run-b','web','in_flight','ok','t')")
						apibotExec(t, e.c, "UPDATE relay_requests SET state='delivered',to_turn_id='bp3-turn' WHERE client_request_id=?", crid)
					} else {
						apibotExec(t, e.c, "UPDATE relay_requests SET state='failed' WHERE client_request_id=?", crid)
					}
				}
				rt.Requests = &requests
			})
			w := e.post(bp2Target, bp2Body("work", "bp3-"+terminal, ""), bp1AsBot("bp1-a", "bp1-token-a"))
			v := e.json(w)
			turns, turn := 0, any(nil)
			if terminal == "delivered" {
				turns, turn = 1, "bp3-turn"
			}
			if w.Code != http.StatusOK || v["state"] != terminal || v["delivery"] != terminal || v["turn_id"] != turn {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			if n := e.count("SELECT COUNT(*) FROM turns"); n != turns {
				t.Fatalf("%d turns, want %d", n, turns)
			}
			if e.count("SELECT COUNT(*) FROM relay_requests WHERE id=? AND state=?", v["request_id"], terminal) != 1 {
				t.Fatal("the terminal state must stand")
			}
		})
	}
}

type bp3EndedMeanwhile struct {
	apicore.Prompter
	ended func(crid string)
}

func (p bp3EndedMeanwhile) PromptFromAPIQueueIfBusy(ctx context.Context, bot, text, crid string, attachments []string, src prompt.RelaySrc, sendNow bool, clearDraft *string) (ports.PromptOut, error) {
	out, err := p.Prompter.PromptFromAPIQueueIfBusy(ctx, bot, text, crid, attachments, src, sendNow, clearDraft)
	p.ended(crid)
	return out, err
}

func TestARequestThatEndsWhileItsPromptIsBeingQueuedIsNotPutBack(t *testing.T) {
	for _, terminal := range []string{"answered", "notified", "failed"} {
		t.Run(terminal, func(t *testing.T) {
			e := bp1Core(t)
			e.runtime(func(rt *apicore.Runtime) {
				rt.Prompt = bp3EndedMeanwhile{rt.Prompt, func(crid string) {
					if _, ok := rt.Requests.Locks.TryLock(crid); ok {
						t.Error("the request stays locked until its turn is attached")
					}
					apibotExec(t, e.c, "UPDATE relay_requests SET state=?,error='ended elsewhere' WHERE 'relay-request:'||id=?", terminal, crid)
				}}
			})
			w := e.post(bp2Target, bp2Body("work", "bp3-"+terminal, ""), bp1AsBot("bp1-a", "bp1-token-a"))
			v := e.json(w)
			if w.Code != http.StatusOK || v["state"] != terminal || v["delivery"] != terminal || v["turn_id"] != nil {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			if e.count("SELECT COUNT(*) FROM relay_requests WHERE id=? AND state=? AND to_turn_id IS NULL AND error='ended elsewhere'", v["request_id"], terminal) != 1 {
				t.Fatal("the terminal state must stand")
			}
		})
	}
}

func TestThePromptRouteAndTheSweepShareOneSetOfRequestLocks(t *testing.T) {
	c := shadowCore(t, nil)
	requests := c.api.runtime.Requests
	if requests.Locks == nil || requests.Locks != c.run.relayLocks || requests.Locks != c.api.relay.deps.Locks {
		t.Fatalf("prompt route %p, sweep %p, core %p", requests.Locks, c.api.relay.deps.Locks, c.run.relayLocks)
	}
}
