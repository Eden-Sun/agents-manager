package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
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
	return w.FinalizeStagedTranscript(context.Background(), src, dest, pr1SID, nil, nil)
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

func TestPR5RemoveCreatedThroughWorldSkipsDisallowed(t *testing.T) {
	c := shadowCore(t, nil)
	inside := filepath.Join(c.shadowRoot, "staged-pr5.jsonl")
	outside := filepath.Join(t.TempDir(), "staged-pr5.jsonl")
	pr5WriteTranscript(t, inside, "x\n")
	pr5WriteTranscript(t, outside, "x\n")
	source := filepath.Join(c.shadowRoot, "source-pr5.jsonl")
	pr5WriteTranscript(t, source, "x\n")
	w := &reconcileWorld{c: c}
	w.RemoveCreated([]string{outside, inside}, source)
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("disallowed path must survive recovery removal: %v", err)
	}
	if _, err := os.Stat(inside); err == nil {
		t.Fatal("allowed path must be removed by recovery")
	}
}
