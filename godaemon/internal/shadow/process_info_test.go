package shadow_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/shadow"
)

func TestReplayDecodesTheRustRecordedProcessInfo(t *testing.T) {
	wrapped := `{"process_info":{"shell_pid":500,"foreground_processes":[{"argv":["codex","--model","sol"],"argv0":"codex","pid":501},{"argv":[],"argv0":"/usr/bin/vim"}]}}`
	reads := []shadow.HerdrRPCEntry{
		{Method: "pane.process_info", OK: true, Result: json.RawMessage(wrapped)},
		{Method: "pane.process_info", OK: true, Result: json.RawMessage(wrapped)},
		{Method: "pane.process_info", OK: true, Result: json.RawMessage(`{"shell_pid":7}`)},
		{Method: "pane.process_info", OK: false, Error: "pane_not_found"},
	}
	h := shadow.NewReplayHerdr(reads, nil)
	ctx := context.Background()
	fence := ports.HostFence{HostID: "local", Generation: 1}

	procs, err := h.PaneProcessInfo(ctx, fence, "s1", "p1")
	if err != nil || len(procs) != 2 {
		t.Fatalf("procs = %+v, %v", procs, err)
	}
	if procs[0].Command() != "codex --model sol" || procs[0].PID == nil || *procs[0].PID != 501 {
		t.Fatalf("argv joins with spaces: %+v", procs[0])
	}
	if procs[1].Command() != "/usr/bin/vim" || procs[1].PID != nil {
		t.Fatalf("an empty argv falls back to argv0: %+v", procs[1])
	}

	shell, err := h.PaneShell(ctx, fence, "s1", "p1")
	if err != nil || shell.ShellPID == nil || *shell.ShellPID != 500 || len(shell.ForegroundProcesses) != 2 {
		t.Fatalf("pane shell reads the same pane.process_info record: %+v, %v", shell, err)
	}

	bare, err := h.PaneProcessInfo(ctx, fence, "s1", "p1")
	if err != nil || bare == nil || len(bare) != 0 {
		t.Fatalf("an unwrapped answer without foreground is an empty list: %+v, %v", bare, err)
	}
	if _, err := h.PaneProcessInfo(ctx, fence, "s1", "p1"); err == nil {
		t.Fatal("a recorded error replays as an error")
	}
}
