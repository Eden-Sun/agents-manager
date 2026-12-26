package delivery

import (
	"context"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

var agyQuotaMenus = []string{"agy-quota-menu-wait.txt", "agy-quota-menu-notnow.txt"}

func TestAgyQuotaMenuIsClosedByOneEscAndThePromptDeliveredOnce(t *testing.T) {
	for _, name := range agyQuotaMenus {
		r, _ := agyRig(t)
		menu := fixture(t, name)
		eq(t, composer.BoxStateFor("agy", menu) == composer.BoxEmpty, false, name+" hides the composer")
		r.lp.overlay = menu
		r.lp.onKey = closesOn("esc")
		out, err := r.s.DeliverPrompt(context.Background(), r.lp, r.run, r.bot, "hello there", false, false)
		if err != nil || out.Kind == NotAttempted {
			t.Fatal(name, out, err)
		}
		eq(t, slices.Equal(r.lp.keys, []string{"esc", "enter"}), true, name+" keys")
		eq(t, slices.Index(r.lp.calls, "pane.send_text") >= 0 && len(r.lp.composer) == 0, true, name+" submitted once")
	}
}

func TestAgyQuotaMenuThatStaysRefusesAndTypesNothing(t *testing.T) {
	for _, name := range agyQuotaMenus {
		r, _ := agyRig(t)
		r.lp.overlay = fixture(t, name)
		r.lp.onKey = func(*livePane, string) bool { return true }
		out, err := r.s.DeliverPrompt(context.Background(), r.lp, r.run, r.bot, "hello there", false, false)
		if err != nil {
			t.Fatal(err)
		}
		eq(t, out, not("quota_menu_open", true), name)
		eq(t, slices.Equal(r.lp.keys, []string{"esc"}), true, name+" keys")
		eq(t, slices.Contains(r.lp.calls, "pane.send_text"), false, name+" typed")
	}
}

func TestAgyWithoutAMenuInsertingOrAnotherKindGetsNoEsc(t *testing.T) {
	menu := fixture(t, agyQuotaMenus[0])

	r, _ := agyRig(t)
	if _, err := r.s.DeliverPrompt(context.Background(), r.lp, r.run, r.bot, "hello there", false, false); err != nil {
		t.Fatal(err)
	}
	eq(t, slices.Contains(r.lp.keys, "esc"), false, "no menu")

	r, st := agyRig(t)
	st.inserting = true
	r.lp.overlay = menu
	if _, err := r.s.DeliverPrompt(context.Background(), r.lp, r.run, r.bot, "hello there", false, false); err != nil {
		t.Fatal(err)
	}
	eq(t, len(r.lp.keys), 0, "inserting")

	for _, kind := range []string{"claude", "codex"} {
		r = newRig(t, wide(kind))
		r.lp.overlay = menu
		if _, err := r.s.DeliverPrompt(context.Background(), r.lp, r.run, r.bot, "hello there", false, false); err != nil {
			t.Fatal(err)
		}
		eq(t, slices.Contains(r.lp.keys, "esc"), false, kind)
	}
}

func TestAgyUnmarkedPaneWithTheMenuIsNeverHandedToAgentPrompt(t *testing.T) {
	r, _ := agyRig(t)
	r.lp.bound, r.host.typed = true, false
	r.lp.overlay = fixture(t, agyQuotaMenus[0])
	plan, refused := r.s.PlanDelivery(context.Background(), r.lp, r.run, r.bot, "hello there", false, false)
	eq(t, refused != nil && refused.Reason == "quota_menu_open", true, "refused")
	eq(t, plan.Kind == PlanAgentPrompt, false, "not agent.prompt")
}
