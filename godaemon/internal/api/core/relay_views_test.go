package core

import (
	"net/http"
	"testing"
)

func relayViewRequests(e *env) []struct {
	name string
	do   func() int
} {
	return []struct {
		name string
		do   func() int
	}{
		{"resolve", func() int { return e.do(http.MethodGet, "/api/relay/resolve?target=bot:plain", "", asPlain).Code }},
		{"relay-requests", func() int { return e.do(http.MethodGet, "/api/relay-requests?from=plain", "", asPlain).Code }},
	}
}

func TestRelayViewsAreUnhandledWhileAnyOfTheirPortsIsMissing(t *testing.T) {
	var typedNil *fakes
	for name, drop := range map[string]func(*Runtime){
		"Policy":            func(rt *Runtime) { rt.Policy = nil },
		"Cluster":           func(rt *Runtime) { rt.Cluster = nil },
		"Sessions":          func(rt *Runtime) { rt.Sessions = nil },
		"Reconcile":         func(rt *Runtime) { rt.Reconcile = nil },
		"Followups":         func(rt *Runtime) { rt.Followups = nil },
		"typed-nil Cluster": func(rt *Runtime) { rt.Cluster = typedNil },
	} {
		e := newEnv(t)
		rt := *runtime.Load()
		drop(&rt)
		if err := Configure(rt); err != nil {
			t.Fatalf("%s: Configure must not require the relay view ports: %v", name, err)
		}
		for _, req := range relayViewRequests(e) {
			before := len(e.up.Seen())
			if code := req.do(); code != http.StatusBadGateway || len(e.up.Seen()) != before+1 {
				t.Errorf("without %s, %s must be left unhandled, got %d %v", name, req.name, code, e.up.Seen()[before:])
			}
		}
		if len(e.f.calls) != 0 {
			t.Errorf("without %s, no port may be called: %v", name, e.f.calls)
		}
	}
}

func TestRelayViewsAreServedByGoOnceEveryPortIsWired(t *testing.T) {
	e := newEnv(t)
	for _, req := range relayViewRequests(e) {
		before := len(e.up.Seen())
		if code := req.do(); code == http.StatusBadGateway || len(e.up.Seen()) != before {
			t.Errorf("%s with every port wired must be answered by Go, got %d %v", req.name, code, e.up.Seen()[before:])
		}
	}
}
