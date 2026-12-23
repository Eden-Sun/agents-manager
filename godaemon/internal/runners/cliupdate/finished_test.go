package cliupdate

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func TestFinishedFiresWhenAnInstallReachesATerminalState(t *testing.T) {
	e := newCliEnv(t)
	now := db.Now()
	e.exec(t, "INSERT INTO cli_updates (id, host, kind, target_version, status, phase, boot, started_at, updated_at) VALUES ('u1', 'local', 'claude', '1.0.0', 'running', 'installing', 'b', ?, ?)", now, now)
	first, again := e.svc.Finished(), e.svc.Finished()
	if first != again || isClosed(first) {
		t.Fatal("every waiter gets the same open channel until an install finishes")
	}
	if _, state := e.svc.finishRow(context.Background(), "u1", map[string]any{"ok": true}); state != finishCommitted {
		t.Fatalf("finish state = %v", state)
	}
	if !isClosed(first) {
		t.Fatal("a committed result must wake the waiters")
	}
	if next := e.svc.Finished(); isClosed(next) {
		t.Fatal("the next wait starts open")
	}
}
