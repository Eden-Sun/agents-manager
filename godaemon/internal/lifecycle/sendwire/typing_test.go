package sendwire

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func TestTheFirstKeyChecksTheWindowAgainOnceTheProtectionLapsed(t *testing.T) {
	e, in := buildEnv(t, "")
	window := &portstest.FakeMaintenancePort{}
	window.SetHeld(&ports.WindowHeld{Resource: "restart", Owner: "ops"})
	in.RT.Maintenance = window
	w, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	e.w = w
	clock := in.RT.Clock.(*portstest.FakeClock)
	starts := func() bool { return w.Delivery.Typing.TypingStarts(testCtx, "b") }

	defer w.Typing.Begin("b", "t")()
	if !starts() {
		t.Fatal("inside the minute the first window check still holds")
	}
	clock.Advance(delivery.MaxTypingBlock)
	if starts() {
		t.Fatal("the window was taken after the protection lapsed: no key may be sent")
	}
	clock.Advance(delivery.MaxTypingBlock)
	window.SetHeld(nil)
	if !starts() {
		t.Fatal("no window: type")
	}
	if _, typing := w.Typing.Active("b"); !typing {
		t.Fatal("the first key starts the minute again")
	}
}
