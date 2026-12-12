//go:build unix

package transcriptstage

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func ts6Source(t *testing.T) (root, src string) {
	t.Helper()
	root = t.TempDir()
	srcDir := filepath.Join(root, "old", "projects", "key")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	src = filepath.Join(srcDir, "sid.jsonl")
	if err := os.WriteFile(src, []byte("main conversation"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root, src
}

func TestTS6SwitchIdentitySameRealDirViaSymlinkAlias(t *testing.T) {
	root, src := ts6Source(t)
	alias := filepath.Join(root, "alias-projects")
	if err := os.Symlink(filepath.Join(root, "old", "projects"), alias); err != nil {
		t.Fatal(err)
	}
	stager := Stager{}
	if got := stager.SwitchIdentity("bot-a", src, alias); got != "" {
		t.Fatalf("SwitchIdentity = %q, want success for the same real projects dir", got)
	}
	entries, err := os.ReadDir(filepath.Dir(src))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "sid.jsonl" {
		t.Fatalf("src dir gained entries: %v", entries)
	}
	if got, err := os.ReadFile(src); err != nil || string(got) != "main conversation" {
		t.Fatalf("src = %q, %v", got, err)
	}
}

func TestTS6SwitchIdentitySameProjectsMissingSource(t *testing.T) {
	root, _ := ts6Source(t)
	src := filepath.Join(root, "old", "projects", "key", "nope.jsonl")
	stager := Stager{Allow: func(string) error { return nil }}
	if got := stager.SwitchIdentity("bot-a", src, filepath.Join(root, "old", "projects")); got != Missing {
		t.Fatalf("SwitchIdentity = %q, want %q even when projects are the same dir", got, Missing)
	}
}

func TestTS6SwitchIdentityMissingSource(t *testing.T) {
	root, _ := ts6Source(t)
	src := filepath.Join(root, "old", "projects", "key", "nope.jsonl")
	newProjects := filepath.Join(root, "new", "projects")
	stager := Stager{Allow: func(string) error { return nil }}
	if got := stager.SwitchIdentity("bot-a", src, newProjects); got != Missing {
		t.Fatalf("SwitchIdentity = %q, want %q", got, Missing)
	}
	if _, err := os.Stat(filepath.Join(root, "new")); !os.IsNotExist(err) {
		t.Fatalf("new identity root was created (stat err = %v)", err)
	}
}

func TestTS6SwitchIdentityAllowNotWired(t *testing.T) {
	root, src := ts6Source(t)
	newProjects := filepath.Join(root, "new", "projects")
	stager := Stager{}
	if got := stager.SwitchIdentity("bot-a", src, newProjects); got != Missing {
		t.Fatalf("SwitchIdentity = %q, want %q", got, Missing)
	}
	if _, err := os.Stat(filepath.Join(root, "new")); !os.IsNotExist(err) {
		t.Fatalf("new identity root was created (stat err = %v)", err)
	}
}

func TestTS6SwitchIdentityAllowRejects(t *testing.T) {
	root, src := ts6Source(t)
	newProjects := filepath.Join(root, "new", "projects")
	stager := Stager{Allow: func(string) error { return errors.New("not allowed here") }}
	if got := stager.SwitchIdentity("bot-a", src, newProjects); got != Missing {
		t.Fatalf("SwitchIdentity = %q, want %q", got, Missing)
	}
	if _, err := os.Stat(filepath.Join(root, "new")); !os.IsNotExist(err) {
		t.Fatalf("new identity root was created (stat err = %v)", err)
	}
}

func TestTS6SwitchIdentityCopyFailure(t *testing.T) {
	root, src := ts6Source(t)
	newProjects := filepath.Join(root, "new", "projects")
	if err := os.MkdirAll(newProjects, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(newProjects, "key"), []byte("a file blocks the cwd dir"), 0o644); err != nil {
		t.Fatal(err)
	}
	stager := Stager{Allow: func(string) error { return nil }}
	if got := stager.SwitchIdentity("bot-a", src, newProjects); got != Missing {
		t.Fatalf("SwitchIdentity = %q, want %q on copy failure", got, Missing)
	}
	if _, err := os.Stat(filepath.Join(newProjects, "key", "sid.jsonl")); err == nil {
		t.Fatal("dest file appeared despite copy failure")
	}
}

func TestTS6SwitchIdentityNonTranscriptSource(t *testing.T) {
	root, _ := ts6Source(t)
	plain := filepath.Join(root, "plain.jsonl")
	if err := os.WriteFile(plain, []byte("not in a projects dir"), 0o644); err != nil {
		t.Fatal(err)
	}
	newProjects := filepath.Join(root, "new", "projects")
	stager := Stager{Allow: func(string) error { return nil }}
	if got := stager.SwitchIdentity("bot-a", plain, newProjects); got != Missing {
		t.Fatalf("SwitchIdentity = %q, want %q for a non-transcript source", got, Missing)
	}
	if _, err := os.Stat(filepath.Join(root, "new")); !os.IsNotExist(err) {
		t.Fatalf("new identity root was created (stat err = %v)", err)
	}
}
