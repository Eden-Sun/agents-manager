//go:build unix

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLiveStartupReplaysTheLocalHookSpoolBeforeTurnsCanFail(t *testing.T) {
	c, _ := liveL2Core(t, &liveL2Herdr{})
	dir := filepath.Join(c.dataRoot(), "bots", "b1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	spool := filepath.Join(dir, "hook-spool.jsonl")
	line := `{"bot_id":"b1","provider":"claude","payload":{"hook_event_name":"Stop","session_id":"s1","prompt_id":"u1","last_assistant_message":"finished while down"},"received_at":"2026-12-01T00:00:05.000Z"}` + "\n"
	if err := os.WriteFile(spool, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	s := liveL2Step(t, c, localSpoolReplayStep)
	if s.order <= liveL2Step(t, c, "default session sync").order || s.order >= liveL2Step(t, c, "autostart local host").order {
		t.Errorf("replay runs at %d", s.order)
	}
	if err := s.run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := liveL2Count(t, c.conn, "SELECT count(*) FROM hook_events WHERE bot_id='b1'"); n != 1 {
		t.Errorf("%d spooled hooks reached the inbox", n)
	}
	if _, err := os.Stat(spool); !os.IsNotExist(err) {
		t.Errorf("the spool was left behind: %v", err)
	}
	if n := liveL2Count(t, c.conn, "SELECT count(*) FROM turns WHERE id='t1' AND status='in_flight'"); n != 1 {
		t.Error("the turn was closed before its own hook was processed")
	}
}
