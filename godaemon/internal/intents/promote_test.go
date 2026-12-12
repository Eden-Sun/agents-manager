package intents

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func (f *fix) promoteDDL(stmt string) {
	f.t.Helper()
	raw, err := sql.Open("sqlite", "file:"+f.path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		f.t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(stmt); err != nil {
		f.t.Fatal(err)
	}
}

func TestPromoteProtectionTransfersAtomicallyAfterFailureWithoutAnActiveRun(t *testing.T) {
	f := newFix(t)
	begin := func() (string, error) {
		return f.s.BeginPromote(f.ctx, "child", "local", "boot", "", map[string]any{}, 3600)
	}
	old, err := begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := begin(); !errors.Is(err, ErrPromoteInProgress) {
		t.Fatalf("an open attempt was replaced: %v", err)
	}
	if err := f.s.Core.Write(f.ctx, func(q db.CoreConn) error {
		_, err := ProtectPromoteStopOn(f.ctx, q, "child", "source", old)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Abandon(f.ctx, old, "start failed; rolled back"); err != nil {
		t.Fatal(err)
	}
	f.exec("UPDATE intents SET updated_at='2000-01-01T00:00:00Z'")
	if n, err := f.s.SweepFinished(f.ctx); n != 1 || err != nil {
		t.Fatalf("sweep: %d %v", n, err)
	}
	f.promoteDDL("CREATE TRIGGER reject_promote_transfer BEFORE UPDATE ON supervisor_notes BEGIN SELECT RAISE(ABORT,'reject transfer'); END")
	if _, err := begin(); err == nil {
		t.Fatal("a refused protection transfer committed the replacement")
	}
	if open, err := f.s.Open(f.ctx); err != nil || len(open) != 0 {
		t.Fatalf("a partial claim stayed open: %v %v", open, err)
	}
	f.promoteDDL("DROP TRIGGER reject_promote_transfer")
	next, err := begin()
	if err != nil || next == old {
		t.Fatalf("new attempt: %q %v", next, err)
	}
	if err := f.s.Core.Write(f.ctx, func(q db.CoreConn) error {
		return ReleaseUnsentPromoteStopOn(f.ctx, q, "child", "source", old)
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Core.Read(func(q db.CoreConn) error {
		if !errors.Is(CheckPromoteNoteOwnerOn(f.ctx, q, "child", old), ErrPromoteSuperseded) {
			t.Fatal("an old worker still owns the note")
		}
		note, err := promoteNoteOn(f.ctx, q, "child")
		if err != nil || note == nil || note.IntentID != next || note.RunID != "source" {
			t.Fatalf("the original stopped run was not transferred: %v %v", note, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestBeginPromoteRollsBackIfRecordedRunProtectionCannotBeWritten(t *testing.T) {
	f := newFix(t)
	f.promoteDDL("CREATE TRIGGER reject_recorded_protection BEFORE INSERT ON supervisor_notes BEGIN SELECT RAISE(ABORT,'reject recorded protection'); END")
	id, err := f.s.BeginPromote(f.ctx, "child", "local", "boot", "recorded-run", map[string]any{}, 3600)
	if id != "" || err == nil {
		t.Fatalf("failed to roll back the intent: id=%q err=%v", id, err)
	}
	if open, err := f.s.Open(f.ctx); err != nil || len(open) != 0 {
		t.Fatalf("the failed protection left an open intent: %v %v", open, err)
	}
}

func TestIntentSweepBackfillsLegacyPromotesBeforeDiscardingTheirEvidence(t *testing.T) {
	f := newFix(t)
	f.exec("INSERT INTO projects(id,path,label,created_at) VALUES('p','/p','p','t')")
	for _, child := range []string{"abandoned", "failed", "unrelated"} {
		f.exec("INSERT INTO bots(id,project_id,name,kind,managed_by,hook_token,created_at) VALUES(?,'p',?,'claude','child','tok','t')", child, child)
		f.exec("INSERT INTO runs(id,bot_id,state,agent_status,native_session_id,transcript_path,started_at,ended_at) VALUES(?,?,'stopped','idle','same-session','/source','2000-01-01T00:00:00Z','2000-01-03T00:00:00Z')", child, child)
		source := "/source"
		status := child
		if child == "unrelated" {
			source, status = "/different-transcript", "abandoned"
		}
		id := f.insert("promote", child, "local", map[string]any{"session_id": "same-session", "source": source}, 3600).ID
		f.exec("UPDATE intents SET status=?,created_at='2000-01-02T00:00:00Z',updated_at='2000-01-04T00:00:00Z' WHERE id=?", status, id)
	}
	f.promoteDDL("CREATE TRIGGER reject_legacy_promote BEFORE INSERT ON supervisor_notes BEGIN SELECT RAISE(ABORT,'reject legacy write'); END")
	if n, err := f.s.SweepFinished(f.ctx); n != 0 || err == nil {
		t.Fatalf("unwritable backfill did not stop the sweep: %d %v", n, err)
	}
	f.promoteDDL("DROP TRIGGER reject_legacy_promote")
	if n, err := f.s.SweepFinished(f.ctx); n != 3 || err != nil {
		t.Fatalf("sweep: %d %v", n, err)
	}
	for _, child := range []string{"abandoned", "failed", "unrelated"} {
		if err := f.s.Core.Read(func(q db.CoreConn) error {
			keep, err := PromoteProtectedOn(f.ctx, q, child)
			if keep != (child != "unrelated") || err != nil {
				t.Fatalf("%s protected=%t err=%v", child, keep, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}
