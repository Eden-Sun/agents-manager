//go:build unix

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/cclass"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/promote"
)

func pr5WriteTranscript(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func pr5Finalize(t *testing.T, c *core, src, dest string) error {
	t.Helper()
	w := &reconcileWorld{c: c}
	return w.FinalizeStagedTranscript(context.Background(), "", map[string]any{"source": src, "dest": dest}, src, dest, pr1SID, nil, nil)
}

func TestPR5FinalizeRefusesDestOutsideShadowRoot(t *testing.T) {
	c := shadowCore(t, nil)
	body := "{\"type\":\"user\",\"message\":\"先做 X\"}\n"
	src := filepath.Join(c.shadowRoot, "claude-cc1", "projects", "pr1childcwd", pr1SID+".jsonl")
	dest := filepath.Join(t.TempDir(), "outside", "projects", "pr1repo", pr1SID+".jsonl")
	pr5WriteTranscript(t, src, body)
	pr5WriteTranscript(t, dest, body)

	if err := pr5Finalize(t, c, src, dest); err == nil {
		t.Fatal("finalize must refuse a dest outside the shadow root")
	}
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != body {
		t.Fatalf("outside dest must be untouched: %q %v", got, err)
	}
	inside := filepath.Join(c.shadowRoot, "claude-cc1", "projects", "pr1repo", pr1SID+".jsonl")
	pr5WriteTranscript(t, inside, body)
	if err := pr5Finalize(t, c, src, inside); err != nil {
		t.Fatalf("finalize inside the shadow root must succeed: %v", err)
	}
}

func TestPR5FinalizeRefusesSymlinkedDestEscapingShadowRoot(t *testing.T) {
	c := shadowCore(t, nil)
	body := "{\"type\":\"user\",\"message\":\"先做 X\"}\n"
	src := filepath.Join(c.shadowRoot, "claude-cc1", "projects", "pr1childcwd", pr1SID+".jsonl")
	pr5WriteTranscript(t, src, body)

	outside := t.TempDir()
	target := filepath.Join(outside, "projects", "pr1repo", pr1SID+".jsonl")
	pr5WriteTranscript(t, target, body)
	linkDir := filepath.Join(c.shadowRoot, "escape")
	if err := os.MkdirAll(linkDir, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(linkDir, "projects")
	if err := os.Symlink(filepath.Join(outside, "projects"), link); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(link, "pr1repo", pr1SID+".jsonl")
	if err := c.transcriptWriteAllowed(dest); err == nil {
		t.Fatal("write gate must refuse a symlink dest escaping the shadow root")
	}
	if err := pr5Finalize(t, c, src, dest); err == nil {
		t.Fatal("finalize must refuse a symlink dest escaping the shadow root")
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != body {
		t.Fatalf("escaped dest must be untouched: %q %v", got, err)
	}
}

type interruptedStaging struct{ *pr1LiveDeps }

func (d interruptedStaging) SavePromote(ctx context.Context, in promote.Intent, step string, p map[string]any) error {
	if step == "ready" {
		panic("interrupted before recording ready")
	}
	return d.Deps.SavePromote(ctx, in, step, p)
}

type interruptBeforeAbandon struct{ promote.Deps }

func (interruptBeforeAbandon) AbandonIntent(context.Context, promote.Intent, string) error {
	return errors.New("interrupted before abandon")
}

func TestPR5RecoveryPreservesOnceAndNotifies(t *testing.T) {
	var repo, cfg, data string
	c := shadowCore(t, pr1Options(t, &repo, &cfg, &data))
	src, body := pr1Seed(t, c, repo, cfg)
	c.hostSvc.promoter.D = interruptedStaging{&pr1LiveDeps{Deps: c.hostSvc.promoter.D, c: c, src: src}}
	ctx := context.Background()
	if _, err := c.hosts.cclass.Promoter.Promote(ctx, "pr1child", cclass.PromoteRequest{}); err == nil {
		t.Fatal("no interruption")
	}
	open, err := c.run.intents.Open(ctx)
	if err != nil || len(open) != 1 || open[0].Step == nil || *open[0].Step != "staging" {
		t.Fatal(open, err)
	}
	in := open[0]
	p := in.Payload().(map[string]any)
	dest := p["dest"].(string)
	pr5WriteTranscript(t, dest, body+"latest")
	w := &reconcileWorld{c: c}
	original := c.hostSvc.promoter.D
	c.hostSvc.promoter.D = interruptBeforeAbandon{original}
	if err = w.RollbackPromote(ctx, in.ID, p, "interrupted"); err == nil || err.Error() != "interrupted before abandon" {
		t.Fatal(err)
	}
	c.hostSvc.promoter.D = original
	matches, err := filepath.Glob(dest + ".preserved-*")
	if err != nil || len(matches) != 1 {
		t.Fatal(matches, err)
	}
	pr5WriteTranscript(t, dest, "another session")
	pr1Exec(t, c, "UPDATE runs SET state='stopped',ended_at='t' WHERE id='pr1run'")
	if out := c.run.reconcile.promote.DriveOnce(ctx, in.ID); !out.Finished() {
		t.Fatal(out)
	}
	for path, want := range map[string]string{src: body, matches[0]: body + "latest", dest: "another session"} {
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Fatal(path, string(got), err)
		}
	}
	if pr1QueryInt(t, c, "SELECT count(*) FROM supervisor_inbox WHERE kind='ops_alert' AND json_extract(payload_json,'$.path')=?", matches[0]) != 1 || pr1QueryInt(t, c, "SELECT count(*) FROM intents WHERE id=? AND status='abandoned'", in.ID) != 1 {
		t.Fatal("lost or duplicate notice, or wrong terminal state")
	}
}

func TestPR5PreserveRejectsOutsideShadowRoot(t *testing.T) {
	c := shadowCore(t, nil)
	outside := filepath.Join(t.TempDir(), "projects", "cwd", "s.jsonl")
	pr5WriteTranscript(t, outside, "secret")
	fi, err := os.Stat(outside)
	if err != nil {
		t.Fatal(err)
	}
	stat := fi.Sys().(*syscall.Stat_t)
	p := map[string]any{"dest": outside, "source": "/other", "created": []string{outside}, "source_identity": promote.FileIdentity{Ino: 1}, "staged_identity": promote.FileIdentity{Dev: uint64(stat.Dev), Ino: uint64(stat.Ino)}}
	ctx := context.Background()
	in, err := c.hostSvc.promoter.D.BeginIntent(ctx, "promote", "child", p)
	if err != nil {
		t.Fatal(err)
	}
	w := &reconcileWorld{c: c}
	if err = w.RollbackPromote(ctx, in.ID, p, "test"); err == nil {
		t.Fatal("gate ignored")
	}
	if got, e := os.ReadFile(outside); e != nil || string(got) != "secret" {
		t.Fatal(string(got), e)
	}
}
