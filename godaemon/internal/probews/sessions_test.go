package probews

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const rustFile = `[{"socket":"/home/u/.config/herdr/sessions/am-quota/herdr.sock","workspace_id":"w1"}]`

func TestAFileWrittenByTheRustDaemonIsReadBackUnderTheSameSocketKey(t *testing.T) {
	ctx := context.Background()
	r, _, files := newReg()
	files.Mkdir("/data")
	_ = files.WriteFileAtomic(ctx, "/data/"+FileName, []byte(rustFile), 0o600)
	r.Init(ctx, "/data")
	sockets := map[ports.SessionID]string{
		"am-quota": "/home/u/.config/herdr/sessions/am-quota/herdr.sock",
		"main":     "/home/u/.config/herdr/herdr.sock",
	}
	s := Sessions{Registry: r, SocketOf: func(_ context.Context, _ ports.HostID, session ports.SessionID) (string, bool) {
		p, ok := sockets[session]
		return p, ok
	}}
	if !s.IsOursWorkspace(ctx, "local", "am-quota", "w1") {
		t.Fatal("the pane scan leaves out a probe workspace the previous daemon never closed")
	}
	if s.IsProbeWorkspace(ctx, "local", "am-quota", "w1") {
		t.Fatal("a leftover is not a running probe: its agent events still reconcile")
	}
	if s.IsOursWorkspace(ctx, "local", "main", "w1") || s.IsOursWorkspace(ctx, "local", "gone", "w1") {
		t.Fatal("the same workspace id on another socket, or on a session with no socket, is not ours")
	}
	release := r.Register(ctx, sockets["main"], "w7")
	if !s.IsProbeWorkspace(ctx, "local", "main", "w7") || !s.IsOursWorkspace(ctx, "local", "main", "w7") || s.IsProbeWorkspace(ctx, "local", "am-quota", "w7") {
		t.Fatal("a running probe is both, on its own socket only")
	}
	release()
	raw, err := files.ReadFile(ctx, "/data/"+FileName, maxFile)
	want := `[{"socket":"/home/u/.config/herdr/herdr.sock","workspace_id":"w7"},{"socket":"/home/u/.config/herdr/sessions/am-quota/herdr.sock","workspace_id":"w1"}]`
	if err != nil || string(raw) != want {
		t.Fatalf("the file keeps the Rust field names and order: %s %v", raw, err)
	}
}
