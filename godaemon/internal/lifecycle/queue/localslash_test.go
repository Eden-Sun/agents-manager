package queue

import (
	"slices"
	"testing"
)

func TestIssue2560QueuedClaudeLocalSlashCommandDoesNotHoldTheQueue(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE turns SET prompt_text='/remote-control' WHERE id='q'")
	e.exec("INSERT INTO turns (id, conversation_id, origin, status, delivery, prompt_text, queue_class, created_at) VALUES ('q2','c','web','queued','pending','next','relay','2026-01-01T00:00:01.000Z')")
	e.f.deliver = func(text string, _ bool) (Delivered, error) {
		if text == "/remote-control" {
			return Delivered{Kind: Unproven, Reason: "not_proven_submitted"}, nil
		}
		return Delivered{Kind: Submitted}, nil
	}
	e.flush()
	eventually(t, "the queue sends the next message by itself", func() bool { return e.state("q2") == "in_flight/ok/r" })
	e.stopTasks()
	e.expect("q", "completed/ok/r")
	if e.scalar("SELECT auto_resend FROM turns WHERE id='q'") != "0" || len(e.f.watched) != 0 || !slices.Equal(e.f.armed, []string{"q2"}) {
		t.Fatal(e.f.watched, e.f.armed)
	}
	if e.scalar("SELECT COUNT(*) FROM messages WHERE turn_id='q' AND role='system' AND content LIKE '%/remote-control%'") != "1" {
		t.Fatal("missing note for the local command")
	}
}

func TestIssue2560QueuedMuseClaudeLocalSlashCommandDoesNotHoldTheQueue(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE bots SET kind='muse-claude' WHERE id='b'")
	e.exec("UPDATE turns SET prompt_text='/remote-control' WHERE id='q'")
	e.f.deliver = func(string, bool) (Delivered, error) {
		return Delivered{Kind: Unproven, Reason: "not_proven_submitted"}, nil
	}
	e.flush()
	e.stopTasks()
	e.expect("q", "completed/ok/r")
	if len(e.f.watched) != 0 || len(e.f.armed) != 0 {
		t.Fatal(e.f.watched, e.f.armed)
	}
}

func TestIssue2560UnconfirmedQueuedLocalSlashCommandIsClosedAsUnknown(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE turns SET prompt_text='/remote-control' WHERE id='q'")
	e.f.deliver = func(string, bool) (Delivered, error) {
		return Delivered{Kind: Unproven, Reason: "still_in_box"}, nil
	}
	e.flush()
	e.stopTasks()
	e.expect("q", "failed/unknown/r")
	if len(e.f.watched) != 0 || len(e.f.armed) != 0 {
		t.Fatal(e.f.watched, e.f.armed)
	}
}
