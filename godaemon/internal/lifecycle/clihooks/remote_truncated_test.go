package clihooks

import (
	"context"
	"strings"
	"testing"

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
