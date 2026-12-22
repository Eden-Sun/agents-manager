package lateproof

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

type realEvidence struct {
	*fakeHost
	app *AppHost
}

func (h realEvidence) Evidence(ctx context.Context, kind string, proof delivery.Proof, offset uint64, screen, text string) (int, error) {
	return h.app.Evidence(ctx, kind, proof, offset, screen, text)
}

func TestATranscriptAbsentAtTheBaselineSurvivesPersistingAndRestartRecovery(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	path := filepath.Join(t.TempDir(), "s1.jsonl")
	e.exec("UPDATE runs SET transcript_path=?", path)
	e.s = New(Deps{Store: e.store, Clock: e.clock, Tasks: e.tasks, Host: realEvidence{fakeHost: e.h, app: &AppHost{d: HostDeps{Files: localfs.New()}}}, Every: time.Second, Times: 3})
	p := NewPending("claude", "pane", delivery.Proof{Kind: delivery.ProofTranscript, Format: delivery.LogClaude, Path: path, SessionID: "s1", AbsentAtBaseline: true},
		0, 0, "prompt", "2026-01-01T00:00:00.000Z", e.clock.MonoNow())
	eq(t, e.s.Look(ctx, "b", "t1", p), LookWait, "in process: absent is zero hits")
	e.h.hooks = true
	eq(t, e.s.Look(ctx, "b", "t1", p), LookActive, "in process: the other evidence still counts")

	if err := e.s.PersistPendingAt(ctx, "r", p, "2026-01-01T00:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	n, err := e.s.RecoverAtStartupAt(ctx, "2026-01-01T00:01:00.000Z")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, n, 1, "restored")
	rows, err := e.s.loadDurable(ctx, `SELECT p.turn_id, p.run_id, r.bot_id, p.kind, p.pane, p.proof_kind, p.proof_format, p.proof_path,
		p.proof_session_id, p.proof_offset, p.baseline, p.prompt_text, p.since FROM late_proof_pending p JOIN runs r ON r.id = p.run_id`)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	restored, err := e.s.pendingOf(rows[0])
	if err != nil {
		t.Fatal(err)
	}
	eq(t, restored.Offset == 0 && restored.Baseline == 0 && !restored.Proof.AbsentAtBaseline, true, "offset zero, nothing new stored")
	eq(t, e.s.Look(ctx, "b", "t1", restored), LookWait, "restored: an unreadable file fails closed")
	if err := os.WriteFile(path, []byte(`{"type":"user","message":{"role":"user","content":"prompt"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	eq(t, e.s.Look(ctx, "b", "t1", restored), LookSubmitted, "restored: proven once the file exists")
	eq(t, e.s.Look(ctx, "b", "t1", p), LookSubmitted, "in process: proven once the file exists")
}
