package deploywait

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func TestSaveReloadsNilBlockersAsEmptyJSONArray(t *testing.T) {
	ctx := context.Background()
	s := Service{DataDir: t.TempDir(), FS: localfs.New()}
	w := Wait{
		ID: "wait-1", Owner: "test-owner", ApprovalID: "approval-1", Commit: "abcdef0",
		Since: "2026-01-01T00:00:00Z", LastAttemptAt: "2026-01-01T00:00:00Z",
		Phase: PhaseWaiting, SwapAnnouncedAt: map[string]string{},
	}
	s.save(ctx, &w)
	raw, err := os.ReadFile(s.path())
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	restarted := Service{DataDir: s.DataDir, FS: s.FS}
	if err := restarted.Startup(ctx); err != nil {
		t.Fatal(err)
	}
	if got := string(fields["blockers"]); got != "[]" {
		t.Errorf("persisted blockers = %q, want []", got)
	}
	if got := restarted.cur; got == nil || got.ID != w.ID || got.Blockers == nil || len(got.Blockers) != 0 {
		t.Fatalf("reloaded wait = %#v, want original wait with an empty blocker list", got)
	}
	if _, err := os.Stat(s.path()); err != nil {
		t.Fatal(err)
	}
}

const legacyWaitJSON = `{
	"id":"legacy-wait",
	"owner":"test-owner",
	"approval_id":"approval-1",
	"commit":"abcdef0",
	"since":"2026-01-01T00:00:00Z",
	"last_attempt_at":"2026-01-01T00:01:00Z",
	"blockers":null,
	"escalates_at":null,
	"user_escalated":false,
	"notified_at":"2026-01-01T00:00:30Z",
	"pending_first":{"rev":1,"payload":{"text":"first notice"}},
	"pending_events":[{"key":"legacy-wait:2","payload":{"text":"follow-up notice","blockers":null}}],
	"dismissed":false,
	"phase":"waiting",
	"rev":2,
	"ended_at":null
}`

func TestStartupPreservesLegacyWaitWithNullBlockers(t *testing.T) {
	ctx := context.Background()
	restarted := Service{DataDir: t.TempDir(), FS: localfs.New()}
	if err := os.WriteFile(restarted.path(), []byte(legacyWaitJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := restarted.Startup(ctx); err != nil {
		t.Fatal(err)
	}
	w := restarted.cur
	if w == nil || w.ID != "legacy-wait" || w.ApprovalID != "approval-1" || w.Phase != PhaseWaiting || w.Rev != 2 || w.NotifiedAt == nil {
		t.Errorf("waiting state was not restored: %#v", w)
	} else {
		if w.Blockers == nil || len(w.Blockers) != 0 {
			t.Errorf("blockers = %#v, want an empty list", w.Blockers)
		}
		if p := w.PendingFirst; p == nil || p.Rev != 1 || p.Payload["text"] != "first notice" {
			t.Errorf("first pending notice = %#v", p)
		}
		if len(w.PendingEvents) != 1 || w.PendingEvents[0].Key != "legacy-wait:2" ||
			w.PendingEvents[0].Payload["text"] != "follow-up notice" {
			t.Errorf("pending notices = %#v", w.PendingEvents)
		} else if nested, ok := w.PendingEvents[0].Payload["blockers"]; !ok || nested != nil {
			t.Errorf("nested payload field was changed: %#v", w.PendingEvents[0].Payload)
		}
	}

	raw, err := os.ReadFile(restarted.path())
	if err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(restarted.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].Name() != File {
		t.Fatalf("unexpected deploy wait files: %v", files)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if got := string(fields["blockers"]); got != "[]" {
		t.Fatalf("rewritten blockers = %q, want []", got)
	}
}

func TestStartupRejectsNullInOtherRequiredWaitFields(t *testing.T) {
	s := Service{DataDir: t.TempDir(), FS: localfs.New()}
	raw := strings.Replace(legacyWaitJSON, `"blockers":null,`, `"blockers":[],`, 1)
	raw = strings.Replace(raw, `"owner":"test-owner"`, `"owner":null`, 1)
	if err := os.WriteFile(s.path(), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Startup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s.cur != nil {
		t.Fatalf("invalid waiting state was loaded: %#v", s.cur)
	}
	if _, err := os.Stat(s.path()); !os.IsNotExist(err) {
		t.Fatalf("invalid waiting state was not moved aside: %v", err)
	}
}
