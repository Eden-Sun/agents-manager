package quota

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

type museProbeClients struct{ pane ProbePane }

func (c museProbeClients) PortMode() ports.Mode { return ports.ModeLive }

func (c museProbeClients) ClientForFence(context.Context, string, ports.HostFence) (ProbePane, error) {
	return c.pane, nil
}

func (c museProbeClients) ProbeTag(context.Context, string) (string, bool) { return "", false }

type museFakeStore struct{}

func (museFakeStore) Get(string) (qm.Quota, bool) { return qm.Quota{}, false }

func (museFakeStore) SetFenced(string, string, qm.Quota, *qm.Fence) error { return nil }

func musePaneDeps(pane *fakeProbePane, marked MarkedPane, cliCalled *bool) MuseDeps {
	return MuseDeps{
		Clients: museProbeClients{pane: pane},
		Marked:  marked,
		Home: func(context.Context, ports.HostFence) (string, error) {
			return "/tmp", nil
		},
		CLI: func(context.Context, string, *string, string) (string, error) {
			*cliCalled = true
			return `{"allowance":null,"reason":"api_key"}`, nil
		},
		Store:   museFakeStore{},
		Backoff: NewBackoff(time.Now),
	}
}

func TestMusePaneProbeServerSentNoUsageCountsAsLoggedIn(t *testing.T) {
	t.Parallel()
	marked, pane := markedEnv()
	pane.screen = "AM_MUSE_BEGIN\n{\"allowance\":null,\"reason\":\"server_sent_no_usage\"}\nAM_MUSE_DONE=0\n"
	called := false
	d := musePaneDeps(pane, marked, &called)
	q, err := d.readUsage(context.Background(), "m4p", ports.HostFence{HostID: "m4p"}, "muse", nil, nil)
	if q != nil || !errors.Is(err, errMuseLoggedInNoUsage) {
		t.Fatalf("pane server_sent_no_usage must count as logged in with no usage data: q=%+v err=%v", q, err)
	}
	if called {
		t.Fatal("pane probe succeeded; the CLI fallback must not run")
	}
}

func TestMusePaneProbeNotLoggedIn(t *testing.T) {
	t.Parallel()
	marked, pane := markedEnv()
	pane.screen = "AM_MUSE_BEGIN\nmuse usage: not logged in: run `muse login` first\nAM_MUSE_DONE=0\n"
	called := false
	d := musePaneDeps(pane, marked, &called)
	q, err := d.readUsage(context.Background(), "m4p", ports.HostFence{HostID: "m4p"}, "muse", nil, nil)
	if q != nil || !errors.Is(err, errMuseNotLoggedIn) {
		t.Fatalf("pane not-logged-in output must report logged out: q=%+v err=%v", q, err)
	}
	if called {
		t.Fatal("pane probe succeeded; the CLI fallback must not run")
	}
}

func TestMusePaneProbeTimeoutFallsBackToCLI(t *testing.T) {
	t.Parallel()
	marked, pane := markedEnv()
	pane.screen = ""
	called := false
	d := musePaneDeps(pane, marked, &called)
	q, err := d.readUsage(context.Background(), "m4p", ports.HostFence{HostID: "m4p"}, "muse", nil, nil)
	if q != nil || !errors.Is(err, errMuseLoggedInNoUsage) {
		t.Fatalf("CLI api_key fallback must count as logged in with no usage data: q=%+v err=%v", q, err)
	}
	if !called {
		t.Fatal("pane probe timed out; the CLI fallback must run")
	}
}
