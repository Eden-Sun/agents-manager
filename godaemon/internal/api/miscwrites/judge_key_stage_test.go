package miscwrites

import (
	"context"
	"errors"
	"testing"
)

func TestJudgeStagedKeyWriteFailureChangesNothingAndLeavesNoFile(t *testing.T) {
	r := newJudgeRig(t)
	if err := r.files.MkdirAll(context.Background(), "/judge", 0o755); err != nil {
		t.Fatal(err)
	}
	r.files.Fail("write_file_atomic", "", errors.New("disk full"))
	before := r.cfg.cfg.Judge
	if _, err := r.js.put(context.Background(), judgeSettingsBody{Enabled: ptr(true), Projects: &[]string{"b"}, Token: ptr("new-key")}); err == nil {
		t.Fatal("a failed staged key write must be an error")
	}
	if r.cfg.cfg.Judge.Enabled != before.Enabled || len(r.cfg.cfg.Judge.Projects) != 1 || r.cfg.cfg.Judge.Projects[0] != "a" {
		t.Fatalf("settings must not change when the staged key was never written: %+v", r.cfg.cfg.Judge)
	}
	if names := r.keyDirEntries(t); len(names) != 0 {
		t.Fatalf("no key or staged file may be left behind, found %v", names)
	}
}

func TestJudgeRenameFailureKeepsTheOldKeyAndLeavesNoStagedFile(t *testing.T) {
	r := newJudgeRig(t)
	if err := r.files.MkdirAll(context.Background(), "/judge", 0o755); err != nil {
		t.Fatal(err)
	}
	r.files.Seed(judgeKeyPath, []byte("old-key\n"), 0o600)
	r.files.Fail("rename", "", errors.New("disk full"))
	if _, err := r.js.put(context.Background(), judgeSettingsBody{Token: ptr("new-key")}); err == nil {
		t.Fatal("a failed rename must be an error")
	}
	got, err := r.files.ReadFile(context.Background(), judgeKeyPath, 4096)
	if err != nil || string(got) != "old-key\n" {
		t.Fatalf("the old key must survive a failed rename, got %q err=%v", got, err)
	}
	if names := r.keyDirEntries(t); len(names) != 1 || names[0] != "key" {
		t.Fatalf("the staged file must be discarded after a failed rename, leftovers: %v", names)
	}
}
