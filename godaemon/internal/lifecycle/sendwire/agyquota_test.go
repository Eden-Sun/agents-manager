package sendwire

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type advancingClock struct{ *portstest.FakeClock }

func (c advancingClock) Sleep(ctx context.Context, d time.Duration) error {
	c.Advance(d)
	return ctx.Err()
}

func TestARelayRefusedByTheAgyQuotaMenuIsRetriedAndTyped(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../delivery/testdata/agy-quota-menu-wait.txt")
	if err != nil {
		t.Fatal(err)
	}
	menu := string(raw)
	rule := strings.Repeat("─", 80)
	idle := "\n" + rule + "\n>\n" + rule + "\n? for shortcuts\n"

	e := newEnv(t, "UPDATE bots SET kind='agy' WHERE id='b'; UPDATE runs SET pane_typed=1 WHERE id='r';")
	e.ext.ResumeGate = func(context.Context, db.Bot, db.Run, string) (string, time.Duration, bool) { return "", 0, false }
	e.ext.AgyDialog = func(string) (string, string, bool) { return "", "", false }
	e.w.Delivery.Clock = advancingClock{portstest.NewFakeClock(1_700_000_000_000)}
	send := func() error {
		_, err := e.w.Orchestrator.PromptFromAPIQueueIfBusy(testCtx, "b", "hello there", "relay:1", nil, prompt.RelaySrc{}, false, nil)
		return err
	}
	calls := func() (escs, texts int) {
		for _, c := range e.herdr.CallsSnapshot() {
			if slices.ContainsFunc(c.Keys, func(k string) bool { return strings.EqualFold(k, "esc") }) {
				escs++
			}
			if c.Method == "pane.send_text" && strings.Contains(c.Text, "hello there") {
				texts++
			}
		}
		return escs, texts
	}

	e.herdr.SetScreen("pane", menu)
	e.herdr.SetANSIScreen("pane", menu)
	err = send()
	if err == nil || !strings.Contains(err.Error(), "quota_menu_open") {
		t.Fatal("want the honest refusal", err)
	}
	if escs, texts := calls(); escs != 1 || texts != 0 {
		t.Fatal(escs, texts, e.herdr.CallsSnapshot())
	}

	e.herdr.SetScreen("pane", idle)
	e.herdr.SetANSIScreen("pane", idle)
	if err := send(); err != nil {
		t.Log(err)
	}
	if _, texts := calls(); texts != 1 {
		t.Fatal(texts, e.herdr.CallsSnapshot())
	}
}
