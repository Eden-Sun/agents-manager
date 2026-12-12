package herdrintegration

import (
	"context"
	"reflect"
	"testing"
)

func TestShutdownDuringOneFamilyDoesNotStartTheNextFamilyOnTheSameHost(t *testing.T) {
	w := NewWatch()
	ops := newFakeOps("local", sampleStatus)
	ops.afterInstall = afterGrok
	w.Sweep(context.Background(), ops, local)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ops.onInstall = func(string, string) { cancel() }

	w.AutoInstall(ctx, ops, local, login(Login{"local", "grok"}, Login{"local", "agy"}))
	if !reflect.DeepEqual(ops.installs, []installCall{{"local", "grok"}}) {
		t.Fatalf("installs after shutdown = %v, want only grok", ops.installs)
	}
}

func TestAfterAShutdownTheNextRoundInstallsTheSkippedFamily(t *testing.T) {
	w := NewWatch()
	ops := newFakeOps("local", sampleStatus)
	ops.afterInstall = afterGrok
	w.Sweep(context.Background(), ops, local)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ops.onInstall = func(string, string) { cancel() }
	logged := login(Login{"local", "grok"}, Login{"local", "agy"})
	w.AutoInstall(ctx, ops, local, logged)

	w.Sweep(context.Background(), ops, local)
	ops.afterInstall = "grok: current (v3) (/home/u/.grok/hooks/herdr-agent-state.sh)\n" +
		"antigravity-cli: current (v3) (/home/u/.gemini/config/hooks/herdr-agent-state.sh)\n"
	out := w.AutoInstall(context.Background(), ops, local, logged)
	if !reflect.DeepEqual(ops.installs, []installCall{{"local", "grok"}, {"local", "antigravity-cli"}}) {
		t.Fatalf("installs = %v, want grok then agy", ops.installs)
	}
	if len(out) != 1 || out[0].Name != "antigravity-cli" || !out[0].OK {
		t.Fatalf("next round outcomes = %+v, want agy only", out)
	}
}
