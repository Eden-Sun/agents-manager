//go:build unix

package main

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/promote"
)

type pr7PaneProcesses struct {
	ports.HerdrPort
	call func(ports.HostFence, ports.SessionID, string) ([]ports.HerdrProcessInfo, error)
}

func (p pr7PaneProcesses) PaneProcessInfo(_ context.Context, fence ports.HostFence, session ports.SessionID, pane string) ([]ports.HerdrProcessInfo, error) {
	return p.call(fence, session, pane)
}

func TestPR7PromotePaneFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		pane   string
		fenced bool
		rpc    error
		calls  int
		status int
		why    string
	}{
		{"pane_gone", "pane", true, &herdr.HerdrError{Code: "pane_not_found"}, 1, http.StatusConflict, "pane_gone"},
		{"other_rpc_error", "pane", true, &herdr.HerdrError{Code: "internal_error", Message: "pane_not_found"}, 1, http.StatusBadGateway, ""},
		{"no_fence", "pane", false, nil, 0, http.StatusBadGateway, ""},
		{"disconnected", "pane", true, &ports.PortError{Message: "disconnected"}, 1, http.StatusBadGateway, ""},
		{"no_pane", "", true, nil, 0, http.StatusConflict, "no_pane"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := shadowCore(t, nil)
			host := portstest.NewFakeHostRuntime(nil)
			fence := ports.HostFence{HostID: "local", Generation: 4}
			if tc.fenced {
				host.SetFence("local", fence)
			}
			host.SetRunSession("run", "session")
			c.rt.HostRuntime = host
			calls := 0
			c.rt.HerdrPort = pr7PaneProcesses{call: func(got ports.HostFence, session ports.SessionID, pane string) ([]ports.HerdrProcessInfo, error) {
				calls++
				if got != fence || session != "session" || pane != tc.pane {
					t.Fatalf("process_info(%+v, %q, %q)", got, session, pane)
				}
				return nil, tc.rpc
			}}
			d := promoteDeps{promoteOps{c}}
			got, err := d.LocateLive(wireCtx, &promote.ActiveRun{ID: "run", PaneID: tc.pane})
			var lc *ports.LcError
			if !errors.As(err, &lc) || lc.HTTPStatus() != tc.status || got != (promote.Located{}) || calls != tc.calls {
				t.Fatalf("located=%v err=%v calls=%d", got, err, calls)
			}
			if tc.why != "" && (lc.Body["reason"] != "session_not_found" || lc.Body["why"] != tc.why) {
				t.Fatalf("body=%v", lc.Body)
			}
			if tc.name == "other_rpc_error" && !errors.Is(lc, tc.rpc) {
				t.Fatalf("RPC error discarded: %v", lc)
			}
			if (tc.name == "no_fence" || tc.name == "disconnected") && lc.Message != "herdr unavailable" {
				t.Fatalf("message=%q", lc.Message)
			}
		})
	}
}
