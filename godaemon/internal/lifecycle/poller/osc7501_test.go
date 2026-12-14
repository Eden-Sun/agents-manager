package poller

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

func TestOSC7501IsPrimaryScreenSignal(t *testing.T) {
	const seq = "\x1b]7501;"
	busyScreen := "✢ Baking… (3m 18s · ↓ 11.0k tokens)\n❯\n"
	idleScreen := "❯\n"
	if !IsScreenBusy(nil, busyScreen) {
		t.Fatal("precondition: spinner screen is busy")
	}
	if IsScreenBusy(nil, seq+"state=done:app=claude-code\a"+busyScreen) {
		t.Error("OSC done must override spinner screen")
	}
	if !IsScreenBusy(nil, seq+"state=working:app=claude-code\a"+idleScreen) {
		t.Error("OSC working must override idle screen")
	}
	if !PaneStillBusy(nil, seq+"state=blocked:app=claude-code:kind=permission\a"+idleScreen) {
		t.Error("OSC blocked counts as still busy")
	}
	screens := Screens{}
	if !screens.AwaitsInput("claude", seq+"state=idle:app=claude-code\a"+busyScreen) {
		t.Error("OSC idle must read as awaiting input")
	}
	if screens.AwaitsInput("claude", seq+"state=working:app=claude-code\a"+idleScreen) {
		t.Error("OSC working must not read as awaiting input")
	}
	if screens.AwaitsInput("codex", seq+"state=idle:app=claude-code\a"+busyScreen) != composer.PaneAwaitsInput("codex", busyScreen) {
		t.Error("OSC must not affect non-claude kinds")
	}
}
