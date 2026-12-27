package remoterollout

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (e *env) readOK() (*ports.RemoteRollout, bool) {
	e.t.Helper()
	got, ok, err := e.r.Read(context.Background(), "r", "b", "abc", nil, 1024)
	if err != nil {
		e.t.Fatalf("Read never errors: %v", err)
	}
	if ok != (got != nil) {
		e.t.Fatalf("ok=%v but got=%+v", ok, got)
	}
	return got, ok
}

func (e *env) sqlNow(stmt string) func(context.Context) {
	return func(context.Context) {
		if err := e.store.Write(context.Background(), func(q db.CoreConn) error {
			_, err := q.ExecContext(context.Background(), stmt)
			return err
		}); err != nil {
			e.t.Fatal(err)
		}
	}
}

func TestANonZeroExitOrATruncatedOutputIsNoneNotAPartialRead(t *testing.T) {
	e := setup(t)
	if _, ok := e.readOK(); !ok {
		t.Fatal("control read")
	}
	for name, res := range map[string]ports.ExecResult{
		"exit 1":           {ExitCode: 1},
		"killed":           {ExitCode: 137},
		"stdout truncated": {StdoutTruncated: true},
	} {
		e.exec.res = res
		if got, ok := e.readOK(); ok {
			t.Errorf("%s: got %+v", name, got)
		}
	}
}

func TestTheExecOutputLimitHoldsTheWholeTailPlusItsHeader(t *testing.T) {
	e := setup(t)
	var limit int64
	e.exec.hook = func(ctx context.Context) { limit, _ = ports.ExecOutputLimit(ctx) }
	if _, ok := e.readOK(); !ok {
		t.Fatal("control read")
	}
	header := int64(len("AM_ROLLOUT 18446744073709551615\n"))
	if limit < int64(TailBytes)+header || limit > int64(TailBytes)+1024 {
		t.Fatalf("output limit %d", limit)
	}
}

func TestTheDeltaScriptRunsUnderTheHostsRemotePath(t *testing.T) {
	e := setup(t)
	e.hosts.remotePath = "~/bin:/opt/homebrew/bin"
	if _, ok := e.readOK(); !ok {
		t.Fatal("control read")
	}
	want := hosts.RemotePathPrefix("~/bin:/opt/homebrew/bin") + DeltaScript("$HOME/.codex-remote", "abc", 0, 1024)
	if !strings.HasPrefix(want, "export PATH=") || e.exec.cmds[0] != want {
		t.Fatalf("cmd = %q", e.exec.cmds[0])
	}
}

func TestTheWholeReadSharesOneFiveSecondDeadline(t *testing.T) {
	e := setup(t)
	var left time.Duration
	var has bool
	e.exec.hook = func(ctx context.Context) {
		var d time.Time
		d, has = ctx.Deadline()
		left = time.Until(d)
	}
	if _, ok := e.readOK(); !ok {
		t.Fatal("control read")
	}
	if ContextReadTimeout != 5*time.Second || !has || left <= 0 || left > ContextReadTimeout {
		t.Fatalf("deadline %v left %v", has, left)
	}
}

func TestAReadWhoseContextEndedDuringTheExecIsNone(t *testing.T) {
	e := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.exec.hook = func(context.Context) { cancel() }
	if got, ok, err := e.r.Read(ctx, "r", "b", "abc", nil, 1024); err != nil || ok || got != nil {
		t.Fatalf("got %+v %v %v", got, ok, err)
	}
	if e.hosts.isCurrentCalls != 0 {
		t.Fatalf("an ended read went on to check the host %d times", e.hosts.isCurrentCalls)
	}
}

func TestParseDeltaRefusesTextOverTheTailCap(t *testing.T) {
	at := "AM_ROLLOUT 1\n" + strings.Repeat("x", int(TailBytes))
	if got, ok := ParseDelta(at); !ok || uint64(len(got.Text)) != TailBytes {
		t.Fatal("exactly the cap is accepted")
	}
	if _, ok := ParseDelta(at + "x"); ok {
		t.Fatal("one byte over the cap is none")
	}
	e := setup(t)
	e.exec.out = at + "x"
	if got, ok := e.readOK(); ok {
		t.Fatalf("got %d bytes", len(got.Text))
	}
}

func TestTheRunIsCheckedAgainAfterTheExec(t *testing.T) {
	cases := map[string]string{
		"state":      "UPDATE runs SET state='exited' WHERE id='r'",
		"started_at": "UPDATE runs SET started_at='2026-02-02T00:00:00.000Z' WHERE id='r'",
		"pane":       "UPDATE runs SET pane_id='other-pane' WHERE id='r'",
		"bot":        "UPDATE runs SET bot_id='b2' WHERE id='r'",
		"host":       "UPDATE projects SET host='another-host' WHERE id='p'",
	}
	for name, stmt := range cases {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			e.sqlNow("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b2','p','other','codex','h2','t')")(nil)
			if _, ok := e.readOK(); !ok {
				t.Fatal("control read")
			}
			e.exec.hook = e.sqlNow(stmt)
			if got, ok := e.readOK(); ok {
				t.Fatalf("got %+v", got)
			}
			if len(e.exec.cmds) != 2 {
				t.Fatalf("the change landed before the exec: %d execs", len(e.exec.cmds))
			}
		})
	}
	t.Run("session", func(t *testing.T) {
		e := setup(t)
		e.exec.hook = func(context.Context) { e.live = "zzz" }
		if got, ok := e.readOK(); ok || len(e.exec.cmds) != 1 {
			t.Fatalf("got %+v, %d execs", got, len(e.exec.cmds))
		}
	})
}

func TestAMissingHostFenceReadsNothing(t *testing.T) {
	e := setup(t)
	e.hosts.noFence = true
	if got, ok := e.readOK(); ok || len(e.exec.cmds) != 0 {
		t.Fatalf("got %+v, %d execs", got, len(e.exec.cmds))
	}
}

func TestAMalformedSessionIsRefusedEvenWhenTheRunIsBoundToIt(t *testing.T) {
	for _, s := range []string{"../abc", "a b", "abc;id", "ab_c", "abc\n", ""} {
		e := setup(t)
		e.live = s
		e.sqlNow("UPDATE runs SET native_session_id=NULL WHERE id='r'")(nil)
		got, ok, err := e.r.Read(context.Background(), "r", "b", ports.SessionID(s), nil, 1024)
		if err != nil || ok || got != nil || len(e.exec.cmds) != 0 {
			t.Errorf("%q: got %+v %v %v, %d execs", s, got, ok, err, len(e.exec.cmds))
		}
	}
}

func TestAnUnconfirmedResumeIsReadOnlyWhileNoOtherSessionIsKnown(t *testing.T) {
	const resumed = `UPDATE runs SET native_session_id = NULL, resume_session_id = 'abc', resume_outcome = NULL`
	for _, c := range []struct {
		name, stmt, live string
		reach, want      bool
	}{
		{"resumed", resumed, "", true, true},
		{"another resume", `UPDATE runs SET native_session_id = NULL, resume_session_id = 'other'`, "", true, false},
		{"mismatch", `UPDATE runs SET native_session_id = NULL, resume_session_id = 'abc', resume_outcome = 'mismatch'`, "", true, false},
		{"other native session", `UPDATE runs SET native_session_id = 'new', resume_session_id = 'abc'`, "", true, false},
		{"other live session", resumed, "new", true, false},
		{"herdr unreachable", resumed, "", false, false},
	} {
		e := setup(t)
		e.sqlNow(c.stmt)(t.Context())
		e.live, e.bound, e.reach = c.live, c.live != "", c.reach
		if _, ok := e.readOK(); ok != c.want {
			t.Errorf("%s: read = %v", c.name, ok)
		}
	}
}
