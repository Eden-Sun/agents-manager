package judge

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestIssueNumbersAndBranchesFollowTheThreeSources(t *testing.T) {
	if got := issueNumbers("實作 #557 與 issue-12"); !reflect.DeepEqual(got, []string{"557", "12"}) {
		t.Fatalf("issue numbers = %v", got)
	}
	if got := issueNumbers("fix/kd61te-g558"); !reflect.DeepEqual(got, []string{"558"}) {
		t.Fatalf("branch suffix = %v", got)
	}
	if got := issueNumbers("#557abc"); len(got) != 0 {
		t.Fatalf("#557abc = %v, want none", got)
	}
	if got := issueNumbers("#0123"); len(got) != 0 {
		t.Fatalf("#0123 = %v, want none", got)
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "HEAD"), []byte("ref: refs/heads/fix/demo-g7\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if b, ok := branchOf(dir); !ok || b != "fix/demo-g7" {
		t.Fatalf("branch = %q, %v", b, ok)
	}
	nested := filepath.Join(dir, ".claude", "worktrees", "only-the-dirname")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if b, ok := branchOf(nested); !ok || b != "only-the-dirname" {
		t.Fatalf("worktree dirname = %q, %v", b, ok)
	}
}
