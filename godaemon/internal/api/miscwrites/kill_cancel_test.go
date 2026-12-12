package miscwrites

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/memproc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type cancelingExec struct {
	*portstest.FakeHostExecPort
	cancel context.CancelFunc
	stdout string
}

func (e *cancelingExec) Exec(context.Context, ports.HostFence, string, []byte) (ports.ExecResult, error) {
	e.cancel()
	return ports.ExecResult{Stdout: e.stdout}, nil
}

type honoringProbe struct{ *portstest.FakePaneProbe }

func (p honoringProbe) Dump(ctx context.Context, host ports.HostID) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return p.FakePaneProbe.Dump(ctx, host)
}

type oneLocalHost struct{}

func (oneLocalHost) Hosts(context.Context) []memproc.HostEntry {
	return []memproc.HostEntry{{Name: localHost, Connected: true}}
}

type noBots struct{}

func (noBots) BotRef(context.Context, string) (memproc.BotRef, bool, error) {
	return memproc.BotRef{}, false, nil
}

func TestKillSampleAfterTheSignalFinishesEvenWhenTheClientHasGone(t *testing.T) {
	log := portstest.NewCallLog()
	runtime := portstest.NewFakeHostRuntime(log)
	runtime.SetFence(localHost, ports.HostFence{HostID: localHost, Generation: 1})
	probe := portstest.NewFakePaneProbe()
	probe.SetDump(localHost, killDump)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	exec := &cancelingExec{FakeHostExecPort: portstest.NewFakeHostExecPort(log), cancel: cancel, stdout: "AM_KILLED 404\n"}
	var emitted []memproc.MemSnapshot
	svc := &memproc.Service{
		Hosts: oneLocalHost{}, Bots: noBots{}, Runtime: runtime, Exec: exec, Probe: honoringProbe{probe},
		Emit: func(_ context.Context, s memproc.MemSnapshot) { emitted = append(emitted, s) },
	}
	rt := &Runtime{Mem: &Mem{Service: svc, Known: func(context.Context, string) bool { return true }}}
	req := httptest.NewRequest(http.MethodPost, "/api/mem/processes/kill", strings.NewReader(`{"host":"local","pid":404}`)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	out, err := killProcess(rt, req)
	if err != nil {
		t.Fatalf("the signal was sent, so the kill must succeed: %v", err)
	}
	if out.status != http.StatusOK {
		t.Fatalf("status %d", out.status)
	}
	if len(emitted) != 1 {
		t.Fatalf("mem_updated must be broadcast once, got %d", len(emitted))
	}
	for _, h := range emitted[0].Hosts {
		if h.Error != nil {
			t.Fatalf("the broadcast marks %s unreadable because the request context ended: %s", h.Host, *h.Error)
		}
	}
	if len(emitted[0].Hosts) != 1 {
		t.Fatalf("the sample must cover the connected host, got %+v", emitted[0].Hosts)
	}
}
