package herdrintegration

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

type svcHosts struct {
	names     []string
	connected map[string]bool
}

func (h svcHosts) Names() []string { return h.names }

func (h svcHosts) Connected(host string) bool { return h.connected[host] }

type svcTools map[string]tools.HostTools

func (t svcTools) Snapshot(host string) (tools.HostTools, bool) {
	ht, ok := t[host]
	return ht, ok
}

type svcRig struct {
	svc     *Service
	ops     *fakeOps
	emitted []map[string]any
}

func newSvcRig(hosts svcHosts, snaps svcTools, ops *fakeOps) *svcRig {
	r := &svcRig{ops: ops}
	r.svc = &Service{
		d: Deps{
			Hosts: hosts,
			Tools: snaps,
			Ops:   ops,
			Emit: func(_ context.Context, kind string, payload any) error {
				if kind == EventAutoInstall {
					r.emitted = append(r.emitted, payload.(map[string]any))
				}
				return nil
			},
		},
		watch: NewWatch(),
	}
	return r
}

func svcBool(v bool) *bool { return &v }

func grokSnap(loggedIn *bool) tools.HostTools {
	return tools.HostTools{Tools: map[string]tools.ToolInfo{"grok": {Installed: true, LoggedIn: loggedIn}}}
}

func TestAutoInstallOfAMissingGrokRunsOnlyWhenLoggedInAndEmitsOnce(t *testing.T) {
	cases := []struct {
		name     string
		loggedIn *bool
		install  bool
	}{
		{"login unknown", nil, false},
		{"logged out", svcBool(false), false},
		{"logged in", svcBool(true), true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ops := newFakeOps("local", sampleStatus)
			ops.afterInstall = afterGrok
			rig := newSvcRig(svcHosts{names: []string{"local"}}, svcTools{"local": grokSnap(c.loggedIn)}, ops)
			rig.svc.Tick(context.Background())
			rig.svc.Tick(context.Background())
			if !c.install {
				if len(ops.installs) != 0 || len(rig.emitted) != 0 {
					t.Fatalf("installs = %v, events = %v; want nothing", ops.installs, rig.emitted)
				}
				return
			}
			if len(ops.installs) != 1 || ops.installs[0] != (installCall{"local", "grok"}) {
				t.Fatalf("installs = %v, want one grok install on local", ops.installs)
			}
			if len(rig.emitted) != 1 || rig.emitted[0]["ok"] != true || rig.emitted[0]["name"] != "grok" {
				t.Fatalf("auto-install events = %v, want one ok event", rig.emitted)
			}
		})
	}
}

func TestAutoInstallNeverRunsOnARemoteHostThatIsNotConnected(t *testing.T) {
	ops := newFakeOps("local", sampleStatus)
	ops.status["box"] = sampleStatus
	ops.afterInstall = afterGrok
	hosts := svcHosts{names: []string{"local", "box"}, connected: map[string]bool{"box": false}}
	snaps := svcTools{"local": grokSnap(svcBool(true)), "box": grokSnap(svcBool(true))}
	rig := newSvcRig(hosts, snaps, ops)
	rig.svc.Tick(context.Background())
	if len(ops.installs) != 1 || ops.installs[0] != (installCall{"local", "grok"}) {
		t.Fatalf("installs = %v, want only the local grok install", ops.installs)
	}
	if len(rig.emitted) != 1 || rig.emitted[0]["host"] != "local" {
		t.Fatalf("auto-install events = %v, want exactly one for local", rig.emitted)
	}
}

func TestAnUnknownHostAnswersNotFoundForAManualInstall(t *testing.T) {
	ops := newFakeOps("local", sampleStatus)
	rig := newSvcRig(svcHosts{names: []string{"local"}}, svcTools{}, ops)
	_, err := rig.svc.Install(context.Background(), "nohost", "grok")
	if lc := lcOf(err); lc == nil || lc.Kind != ports.LcNotFound {
		t.Fatalf("install on an unknown host = %v, want not found", err)
	}
	if len(ops.installs) != 0 {
		t.Fatalf("an unknown host ran an install: %v", ops.installs)
	}
}
