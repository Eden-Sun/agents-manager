package miscwrites

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/memproc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

const killDump = `  400     1  48000 /opt/homebrew/bin/herdr --session agents-manager
  401   400  30000 /bin/zsh -l
  402   401 820000 claude --dangerously-skip-permissions
  403   402  40000 node /x/worker.js
  404   400  20000 /bin/zsh -l
  405   404 640000 codex --yolo
---AM-START---
  400 Wed Sep 24 10:00:00 2026
  401 Wed Sep 24 10:00:01 2026
  402 Wed Sep 24 10:00:02 2026
  403 Wed Sep 24 10:00:03 2026
  404 Wed Sep 24 10:00:04 2026
  405 Wed Sep 24 10:00:05 2026
---AM-ENV---
  401 /bin/zsh -l HERDR_PANE_ID=w1:p1 AM_BOT_ID=b1
  402 claude HERDR_PANE_ID=w1:p1 AM_BOT_ID=b1
  403 node HERDR_PANE_ID=w1:p1 AM_BOT_ID=b1
  404 /bin/zsh -l HERDR_PANE_ID=w2:p1
  405 codex HERDR_PANE_ID=w2:p1
`

type execSpy struct {
	*portstest.FakeHostExecPort
	calls  int
	stdout string
}

func (e *execSpy) Exec(context.Context, ports.HostFence, string, []byte) (ports.ExecResult, error) {
	e.calls++
	return ports.ExecResult{Stdout: e.stdout}, nil
}

type killRig struct {
	rt      *Runtime
	exec    *execSpy
	emitted int
}

func newKillRig(t *testing.T, known bool, stdout string) *killRig {
	t.Helper()
	log := portstest.NewCallLog()
	runtime := portstest.NewFakeHostRuntime(log)
	runtime.SetFence(localHost, ports.HostFence{HostID: localHost, Generation: 1})
	probe := portstest.NewFakePaneProbe()
	probe.SetDump(localHost, killDump)
	r := &killRig{exec: &execSpy{FakeHostExecPort: portstest.NewFakeHostExecPort(log), stdout: stdout}}
	svc := &memproc.Service{
		Runtime: runtime, Exec: r.exec, Probe: probe,
		Emit: func(context.Context, memproc.MemSnapshot) { r.emitted++ },
	}
	r.rt = &Runtime{Mem: &Mem{Service: svc, Known: func(context.Context, string) bool { return known }}}
	return r
}

func (r *killRig) kill(t *testing.T, body string) error {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/mem/processes/kill", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	_, err := killProcess(r.rt, req)
	return err
}

func lcErr(t *testing.T, err error) *ports.LcError {
	t.Helper()
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		t.Fatalf("want an LcError, got %v", err)
	}
	return lc
}

func TestKillRefusesPIDsThatWouldWrapOntoAnotherProcess(t *testing.T) {
	r := newKillRig(t, true, "")
	for _, bad := range []string{`{"host":"local","pid":4294967396}`, `{"host":"local","pid":2147483648}`, `{"host":"local","pid":0}`, `{"host":"local","pid":-1}`, `{"host":"local","pid":"12"}`, `{"host":"local","pid":1.5}`, `{"host":"local"}`} {
		lc := lcErr(t, r.kill(t, bad))
		if lc.Kind != ports.LcBad || lc.Message != "pid must be a positive integer" {
			t.Fatalf("%s must be refused as a bad pid, got kind=%s message=%q", bad, lc.Kind, lc.Message)
		}
	}
	if r.exec.calls != 0 || r.emitted != 0 {
		t.Fatalf("a refused pid must not reach the host: exec=%d emitted=%d", r.exec.calls, r.emitted)
	}
}

func TestKillAcceptsTheLargestInt32PIDAndStillScreensIt(t *testing.T) {
	r := newKillRig(t, true, "")
	lc := lcErr(t, r.kill(t, `{"host":"local","pid":2147483647}`))
	if lc.Kind != ports.LcBad || lc.Message == "pid must be a positive integer" {
		t.Fatalf("2147483647 is a valid pid and must pass the pid check, got kind=%s message=%q", lc.Kind, lc.Message)
	}
	if r.exec.calls != 0 {
		t.Fatal("an unknown pid must be refused before any signal")
	}
}

func TestKillOnlyAcceptsTheDocumentedSignalNamesInAnyCaseOrNull(t *testing.T) {
	for _, bad := range []string{`"HUP"`, `"STOP"`, `"SIGTERM"`, `15`, `""`} {
		r := newKillRig(t, false, "")
		lc := lcErr(t, r.kill(t, `{"host":"no-such-host","pid":404,"signal":`+bad+`}`))
		if lc.Kind != ports.LcBadValue || lc.Body["error"] != "bad_signal" {
			t.Fatalf("signal %s must be refused as bad_signal before the host lookup, got kind=%s body=%v", bad, lc.Kind, lc.Body)
		}
	}
	for _, ok := range []string{`"TERM"`, `"term"`, `"KILL"`, `"kill"`, `null`, `"Kill"`} {
		r := newKillRig(t, false, "")
		lc := lcErr(t, r.kill(t, `{"host":"no-such-host","pid":404,"signal":`+ok+`}`))
		if lc.Kind != ports.LcNotFoundValue {
			t.Fatalf("signal %s is documented and must pass validation to reach the host lookup, got kind=%s", ok, lc.Kind)
		}
	}
}

func TestKillRefusesABotProcessAndSendsNothing(t *testing.T) {
	r := newKillRig(t, true, "")
	lc := lcErr(t, r.kill(t, `{"host":"local","pid":402}`))
	if lc.Kind != ports.LcConflict || lc.Body["reason"] != "bot_process" || lc.Body["bot_id"] != "b1" {
		t.Fatalf("a bot process must be refused as bot_process, got kind=%s body=%v", lc.Kind, lc.Body)
	}
	if r.exec.calls != 0 || r.emitted != 0 {
		t.Fatalf("a refused bot must reach no host exec: exec=%d emitted=%d", r.exec.calls, r.emitted)
	}
}

func TestKillRefusesHerdrItselfAndSendsNothing(t *testing.T) {
	r := newKillRig(t, true, "")
	lc := lcErr(t, r.kill(t, `{"host":"local","pid":400}`))
	if lc.Kind != ports.LcBad || lc.Message != "不能砍 herdr 本身" {
		t.Fatalf("herdr must be refused, got kind=%s message=%q", lc.Kind, lc.Message)
	}
	if r.exec.calls != 0 {
		t.Fatal("herdr must never receive a signal")
	}
}

func TestKillReportsAPIDThatChangedAsPIDChangedAndEmitsNothing(t *testing.T) {
	for _, stdout := range []string{"AM_PID_CHANGED\n", "AM_KILLED 405\n", "AM_KILLED\n"} {
		r := newKillRig(t, true, stdout)
		lc := lcErr(t, r.kill(t, `{"host":"local","pid":404}`))
		if lc.Kind != ports.LcConflict || lc.Body["reason"] != "pid_changed" {
			t.Fatalf("script output %q must be refused as pid_changed, got kind=%s body=%v", stdout, lc.Kind, lc.Body)
		}
		if r.emitted != 0 {
			t.Fatalf("script output %q: mem_updated must not be emitted for a refused kill", stdout)
		}
	}
}
