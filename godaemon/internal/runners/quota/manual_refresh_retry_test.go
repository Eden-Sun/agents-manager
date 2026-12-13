package quota

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

func TestManualClaudeRefreshRetriesAHostReconnect(t *testing.T) {
	f := newClaudeFixture(t)
	f.h.screen = qm.ClaudeAuthBegin + "\n{\"loggedIn\":true}\n" + qm.ClaudeAuthEnd + "\n" + remoteUsage + "\n" + qm.ClaudeUsageDone + "0\n"
	store := qm.NewStore(t.TempDir(), nil, &restartHosts{stale: 1}, restartCache{}, nil)
	sleep := &restartSleep{}
	f.d.Store = store
	f.d.Rules = restartRules{}
	f.d.QuotaCfg = func(context.Context) config.QuotaCfg { return config.QuotaCfg{} }
	ok, err := RetrySuperseded(sleep.sleep, f.d.RefreshClaude)(context.Background(), "m4p")
	if !ok || err != nil {
		t.Fatalf("ok=%v err=%v, want the retry after a host reconnect to succeed", ok, err)
	}
	if _, ok := store.Get("m4p/claude:cc1"); !ok {
		t.Fatal("the retried manual refresh should publish the reading")
	}
	if sleep.retries() != 1 || f.d.State.CoolingDown("m4p/claude:cc1", false, false) {
		t.Fatal("a reconnect must not park the account", sleep.calls)
	}
}
