package main

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type liveHTTP struct {
	ports.APIHTTPPort
	mode ports.Mode
}

func (p liveHTTP) PortMode() ports.Mode { return p.mode }

type liveExec struct {
	ports.HostExecPort
	mode ports.Mode
}

func (p liveExec) PortMode() ports.Mode { return p.mode }

func TestAnalysisBelongsToGoOnlyWithLivePorts(t *testing.T) {
	c := shadowCore(t, nil)
	depstest.Live(t, deps.Deps{})
	if c.triage.svc.Model == nil {
		t.Fatal("the triage service has no model")
	}
	http, exec := c.ai.http, c.rt.HostExec
	t.Cleanup(func() { c.ai.http, c.rt.HostExec = http, exec })
	live, replay := ports.ModeLive, ports.ModeReplay
	for name, row := range map[string]struct {
		http, exec ports.Mode
		owns       bool
	}{
		"everything in place":         {live, live, true},
		"HTTP is not live":            {replay, live, false},
		"host exec is not live":       {live, replay, false},
		"the shadow run owns nothing": {replay, replay, false},
	} {
		t.Run(name, func(t *testing.T) {
			c.ai.http, c.rt.HostExec = liveHTTP{http, row.http}, liveExec{exec, row.exec}
			if got := c.triage.svc.AnalysisGap() == ""; got != row.owns {
				t.Fatalf("owns = %v (gap %q), want %v; groups on: %v %v", got, c.triage.svc.AnalysisGap(), row.owns, deps.P2GroupEnabled("ai-api"), deps.P2GroupEnabled("release-triage"))
			}
		})
	}
	c.ai.http = nil
	c.rt.HostExec = liveExec{exec, live}
	if c.triage.svc.AnalysisGap() == "" {
		t.Fatal("a missing HTTP port must not own the analysis")
	}
}
