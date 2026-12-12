package clihooks

import (
	"context"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexhook"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type truncatedExec struct {
	*portstest.FakeHostExecPort
	calls []string
}

func (e *truncatedExec) Exec(_ context.Context, _ ports.HostFence, script string, _ []byte) (ports.ExecResult, error) {
	e.calls = append(e.calls, script)
	return ports.ExecResult{Stdout: "AM_SUM=123 999\nprivate-partial-content", StdoutTruncated: true}, nil
}

func TestRemoteUpdateFileRejectsTruncatedReadWithoutMergingOrWriting(t *testing.T) {
	exec := &truncatedExec{FakeHostExecPort: portstest.NewFakeHostExecPort(nil)}
	r := Remote{Exec: exec}
	merged := false
	changed, err := r.UpdateFile(context.Background(), "/config.toml", func(string) (string, bool, error) { merged = true; return "replacement", true, nil })
	if changed || err == nil || !strings.Contains(err.Error(), "/config.toml") || !strings.Contains(err.Error(), "truncated") || strings.Contains(err.Error(), "private-partial-content") {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	if merged || len(exec.calls) != 1 || !strings.Contains(exec.calls[0], "AM_SUM=") || strings.Contains(exec.calls[0], "AM_UPDATE_OK") {
		t.Fatalf("merged=%v calls=%v", merged, exec.calls)
	}
}

func TestRemoteReadTextRejectsTruncatedReadWithoutReturningContents(t *testing.T) {
	exec := &truncatedExec{FakeHostExecPort: portstest.NewFakeHostExecPort(nil)}
	text, err := (Remote{Exec: exec}).ReadText(context.Background(), "/hooks.json")
	if text != "" || err == nil || !strings.Contains(err.Error(), "/hooks.json") || !strings.Contains(err.Error(), "truncated") || strings.Contains(err.Error(), "private-partial-content") {
		t.Fatalf("text=%q err=%v", text, err)
	}
	if len(exec.calls) != 1 {
		t.Fatalf("calls=%v", exec.calls)
	}
}

type agyTruncatedExec struct {
	*portstest.FakeHostExecPort
	calls []string
}

func (e *agyTruncatedExec) Exec(_ context.Context, _ ports.HostFence, script string, _ []byte) (ports.ExecResult, error) {
	e.calls = append(e.calls, script)
	switch {
	case strings.Contains(script, "/config/hooks.json"):
		return ports.ExecResult{Stdout: "AM_SUM=missing\n"}, nil
	case strings.Contains(script, "/antigravity-cli/settings.json"):
		return ports.ExecResult{Stdout: "AM_SUM=123 20\npartial", StdoutTruncated: true}, nil
	default:
		return ports.ExecResult{Stdout: "AM_AGY_DISPATCH_OK\nAM_UPDATE_OK\n"}, nil
	}
}
func TestRemoteAgyReadsBothFilesBeforeAnyWrites(t *testing.T) {
	exec := &agyTruncatedExec{FakeHostExecPort: portstest.NewFakeHostExecPort(nil)}
	a := RemoteAgy{Remote: Remote{Exec: exec, Home: func(context.Context) (string, error) { return "/fake", nil }}}
	changed, err := a.Install(context.Background(), nil)
	if changed || err == nil || len(exec.calls) != 2 || !strings.Contains(exec.calls[0], "/config/hooks.json") || !strings.Contains(exec.calls[1], "/antigravity-cli/settings.json") {
		t.Fatalf("changed=%v err=%v calls=%d", changed, err, len(exec.calls))
	}
}

type codexNearLimitExec struct {
	*portstest.FakeHostExecPort
	calls  []string
	config string
}

func (e *codexNearLimitExec) Exec(_ context.Context, _ ports.HostFence, script string, _ []byte) (ports.ExecResult, error) {
	e.calls = append(e.calls, script)
	if strings.Contains(script, "AM_SUM=") {
		if strings.Contains(script, "/config.toml") {
			return ports.ExecResult{Stdout: "AM_SUM=123 1\n" + e.config}, nil
		}
		return ports.ExecResult{Stdout: "AM_SUM=123 1\n{}"}, nil
	}
	return ports.ExecResult{Stdout: "AM_CODEX_DISPATCH_OK\nAM_UPDATE_OK\n"}, nil
}
func TestRemoteCodexTrustRejectsOversizeMergeBeforeAnyWrite(t *testing.T) {
	config := "#" + strings.Repeat("x", remoteReadLimit-64) + "\n"
	exec := &codexNearLimitExec{FakeHostExecPort: portstest.NewFakeHostExecPort(nil), config: config}
	c := RemoteCodex{Remote: Remote{Exec: exec, Home: func(context.Context) (string, error) { return "/fake", nil }}}
	err := c.InstallAndTrust(context.Background(), "/fake/codex", ".config/agent", codexhook.PolicyNone)
	if err == nil || !strings.Contains(err.Error(), "read limit") {
		t.Fatalf("err=%v", err)
	}
	if len(exec.calls) != 2 {
		t.Fatalf("expected only the two reads, calls=%d", len(exec.calls))
	}
	for _, script := range exec.calls {
		if !strings.Contains(script, "AM_SUM=") || strings.Contains(script, "AM_UPDATE_OK") {
			t.Fatal("unexpected write")
		}
	}
}
