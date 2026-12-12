package quota

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/shadow"
)

func TestCancellingTheGrokProbeMidWaitStillClosesItsWorkspace(t *testing.T) {
	d, h, store, _ := grokFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.Sleep = func(ctx context.Context, _ time.Duration) error {
		cancel()
		return ctx.Err()
	}
	ok, err := d.RefreshGrok(ctx, "m4p")
	if ok || !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled probe must not report a quota: ok=%v err=%v", ok, err)
	}
	if len(h.creates) != 1 || len(h.closed) != 1 || h.closed[0] != "w1" {
		t.Fatalf("the probe workspace must be closed on cancel: creates=%v closed=%v", h.creates, h.closed)
	}
	if len(h.sent) != 0 || len(store.got) != 0 {
		t.Fatalf("nothing is typed or published after the cancel: sent=%v published=%d", h.sent, len(store.got))
	}
	if len(d.Probes.Leftovers(grokTestSocket)) != 0 {
		t.Fatal("the cancelled probe must not leave a registered workspace behind")
	}
}

func TestAPaneWithoutAnAgentStatusIsNotReadyAndSendsNoUsage(t *testing.T) {
	d, h, store, _ := grokFixture(t)
	grok := "grok"
	h.pane = &herdr.PaneInfo{Agent: &grok}
	ok, err := d.RefreshGrok(context.Background(), "m4p")
	if ok || err == nil || !strings.Contains(err.Error(), "did not come up") {
		t.Fatalf("a pane with no agent_status never comes up: ok=%v err=%v", ok, err)
	}
	if len(h.sent) != 0 || len(store.got) != 0 {
		t.Fatalf("no /usage and no quota while the pane is not ready: sent=%v", h.sent)
	}
	if len(h.closed) != 1 {
		t.Fatalf("the workspace is closed when the probe gives up: closed=%v", h.closed)
	}
}

func TestALoggedOutOrDisabledAccountOpensNoPaneThroughTheDirectRefresh(t *testing.T) {
	ctx := context.Background()

	d, h, _, _ := grokFixture(t)
	loggedOut := false
	d.Tools = grokTools(&loggedOut)
	if ok, err := d.RefreshGrok(ctx, "m4p"); ok || err != nil || len(h.creates) != 0 {
		t.Fatalf("a logged-out grok: ok=%v err=%v creates=%v", ok, err, h.creates)
	}

	d, h, _, _ = grokFixture(t)
	d.Disabled = func(context.Context, string) bool { return true }
	if ok, err := d.RefreshGrok(ctx, "m4p"); ok || err != nil || len(h.creates) != 0 {
		t.Fatalf("a disabled grok account: ok=%v err=%v creates=%v", ok, err, h.creates)
	}
}

func TestUnderShadowTheGrokProbeRecordsIntentsAndPublishesNothing(t *testing.T) {
	d, _, store, _ := grokFixture(t)
	h := shadow.NewReplayHerdr(nil, nil)
	clients := HerdrProbeClients{Herdr: h, Sessions: &remoteSessions{}, Sockets: probeSockets{}}
	d.Client = func(ctx context.Context, fence ports.HostFence) (ProbeClient, error) {
		return clients.GrokClient(ctx, fence)
	}
	ok, err := d.RefreshGrok(context.Background(), "m4p")
	if ok || err == nil {
		t.Fatalf("a shadow probe must not report a quota: ok=%v err=%v", ok, err)
	}
	if len(store.got) != 0 {
		t.Fatalf("shadow published %d quotas", len(store.got))
	}
	got := intentMethods(h)
	if !strings.Contains(got, "workspace.create@") || strings.Contains(got, "pane.send_text") || strings.Contains(got, "pane.send_keys") {
		t.Fatalf("shadow records the workspace intent and never types /usage: %s", got)
	}
}
