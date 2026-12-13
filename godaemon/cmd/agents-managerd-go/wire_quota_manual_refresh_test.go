package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type flakyRefresh struct {
	superseded int
	err        error
	calls      int
}

func (f *flakyRefresh) run(context.Context, string) (bool, error) {
	f.calls++
	if f.superseded > 0 {
		f.superseded--
		return false, fmt.Errorf("host `local` was reconnected/reconfigured during detection: %w", tools.ErrSuperseded)
	}
	if f.err != nil {
		return false, f.err
	}
	return true, nil
}

func TestManualQuotaRefreshRetriesAHostReconnectButNotARealFailure(t *testing.T) {
	var slept []time.Duration
	sleep := func(_ context.Context, d time.Duration) error {
		slept = append(slept, d)
		return nil
	}
	codex := &flakyRefresh{superseded: 1}
	claude := &flakyRefresh{superseded: 1}
	grok := &flakyRefresh{superseded: 1}
	muse := &flakyRefresh{superseded: 1}
	agy := &flakyRefresh{superseded: 1}
	rs := manualRefresh{sleep: sleep, codex: codex.run, claude: claude.run, grok: grok.run, agy: agy.run, muse: muse.run}.refreshers()
	if len(rs) != len(qm.KINDS) {
		t.Fatalf("refreshers=%d, want one per kind (%d)", len(rs), len(qm.KINDS))
	}
	for _, r := range rs {
		ok, err := r.Run(t.Context(), qm.LocalHost)
		if r.Kind == "agy" {
			if !rq.IsSuperseded(err) || agy.calls != 1 {
				t.Fatalf("agy retries detection itself; the wrapper must not add rounds: calls=%d err=%v", agy.calls, err)
			}
			continue
		}
		if !ok || err != nil {
			t.Fatalf("%s: a reconnect mid-probe must be retried within the same refresh: ok=%v err=%v", r.Kind, ok, err)
		}
	}
	for name, f := range map[string]*flakyRefresh{"codex": codex, "claude": claude, "grok": grok, "muse": muse} {
		if f.calls != 2 {
			t.Fatalf("%s calls=%d, want 2", name, f.calls)
		}
	}
	if len(slept) != 4 || slept[0] != rq.SupersededRetryAfter {
		t.Fatalf("slept=%v, want four waits of %v", slept, rq.SupersededRetryAfter)
	}

	slept = nil
	failing := &flakyRefresh{err: errors.New("rpc failed")}
	rs = manualRefresh{sleep: sleep, codex: failing.run, claude: failing.run, grok: failing.run, agy: failing.run, muse: failing.run}.refreshers()
	for _, r := range rs {
		if _, err := r.Run(t.Context(), qm.LocalHost); err == nil {
			t.Fatalf("%s: a real failure must still be reported", r.Kind)
		}
	}
	if failing.calls != len(rs) || len(slept) != 0 {
		t.Fatalf("a real failure must not be retried: calls=%d slept=%v", failing.calls, slept)
	}

	slept = nil
	stuck := &flakyRefresh{superseded: 100}
	run := manualRefresh{sleep: sleep, codex: stuck.run, claude: stuck.run, grok: stuck.run, agy: stuck.run, muse: stuck.run}.refreshers()[0].Run
	if _, err := run(t.Context(), qm.LocalHost); !rq.IsSuperseded(err) {
		t.Fatalf("err=%v, want the superseded error once the retries run out", err)
	}
	if stuck.calls != rq.SupersededRetryLimit+1 || len(slept) != rq.SupersededRetryLimit {
		t.Fatalf("calls=%d slept=%d, want the retries capped at %d", stuck.calls, len(slept), rq.SupersededRetryLimit)
	}
}
