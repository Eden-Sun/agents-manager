//go:build unix

package promote

import (
	"os"
	"path/filepath"
	"testing"
)

func undoPaths(t *testing.T, srcContent, destContent *string) (string, string) {
	t.Helper()
	root := t.TempDir()
	src := filepath.Join(root, "srcfg", "projects", "-cwd", "s.jsonl")
	dest := filepath.Join(root, "dstfg", "projects", "-cwd", "s.jsonl")
	if srcContent != nil {
		mustWrite(t, src, *srcContent)
	}
	if destContent != nil {
		mustWrite(t, dest, *destContent)
	}
	return src, dest
}

func strp(s string) *string { return &s }

func preservedCopy(t *testing.T, dest string) (string, string) {
	t.Helper()
	matches, err := filepath.Glob(dest + ".preserved-*")
	if err != nil || len(matches) != 1 {
		t.Fatalf("preserved copies: %v %v", matches, err)
	}
	b, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	return matches[0], string(b)
}

func TestUndoPreservesACopyThatGrewBeyondTheSource(t *testing.T) {
	src, dest := undoPaths(t, strp("line1\nline2\n"), strp("line1\nline2\nextra\n"))
	st := &Staged{Dest: dest, Source: src, Created: []string{dest}}
	st.Undo()
	if exists(dest) {
		t.Fatal("grown copy must be renamed away, not left in place")
	}
	path, content := preservedCopy(t, dest)
	if content != "line1\nline2\nextra\n" {
		t.Fatalf("preserved content %q", content)
	}
	st2, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st2.Mode().Perm() != 0o600 {
		t.Fatalf("preserved mode %o", st2.Mode().Perm())
	}
}

func TestUndoPreservesACopyWhenTheSourceCannotBeRead(t *testing.T) {
	_, dest := undoPaths(t, nil, strp("line1\n"))
	st := &Staged{Dest: dest, Source: filepath.Join(filepath.Dir(dest), "missing.jsonl"), Created: []string{dest}}
	st.Undo()
	if exists(dest) {
		t.Fatal("dest renamed away")
	}
	if _, content := preservedCopy(t, dest); content != "line1\n" {
		t.Fatalf("preserved content %q", content)
	}
}

func TestUndoStillRemovesACopyThatIsTheSourcesPrefix(t *testing.T) {
	src, dest := undoPaths(t, strp("line1\nline2\n"), strp("line1\n"))
	st := &Staged{Dest: dest, Source: src, Created: []string{dest}}
	st.Undo()
	if exists(dest) {
		t.Fatal("a copy that is still the source prefix is removed")
	}
	if matches, _ := filepath.Glob(dest + ".preserved-*"); len(matches) != 0 {
		t.Fatalf("nothing preserved: %v", matches)
	}
}

func TestRemoveCreatedPreservesAGrownCopy(t *testing.T) {
	src, dest := undoPaths(t, strp("line1\n"), strp("line1\nmore\n"))
	RemoveCreated([]string{dest}, src, func(string) error { return nil })
	if exists(dest) {
		t.Fatal("grown copy renamed away")
	}
	if _, content := preservedCopy(t, dest); content != "line1\nmore\n" {
		t.Fatalf("preserved content %q", content)
	}
}

func TestRemoveCreatedStillRemovesAPrefixCopy(t *testing.T) {
	src, dest := undoPaths(t, strp("line1\nline2\n"), strp("line1\nline2\n"))
	RemoveCreated([]string{dest}, src, func(string) error { return nil })
	if exists(dest) {
		t.Fatal("prefix copy removed")
	}
	if matches, _ := filepath.Glob(dest + ".preserved-*"); len(matches) != 0 {
		t.Fatalf("nothing preserved: %v", matches)
	}
}

func TestUndoPreservesSideDirectoryWithExtraFile(t *testing.T) {
	src, dest := undoPaths(t, strp("same"), strp("same"))
	srcDir := filepath.Join(filepath.Dir(src), "s")
	destDir := filepath.Join(filepath.Dir(dest), "s")
	mustWrite(t, filepath.Join(srcDir, "common"), "same")
	mustWrite(t, filepath.Join(destDir, "common"), "same")
	mustWrite(t, filepath.Join(destDir, "extra"), "new data")
	(&Staged{Dest: dest, Source: src, Created: []string{destDir}}).Undo()
	matches, err := filepath.Glob(destDir + ".preserved-*")
	if err != nil || len(matches) != 1 || exists(destDir) {
		t.Fatalf("preserved directories %v %v", matches, err)
	}
	for name, want := range map[string]string{"common": "same", "extra": "new data"} {
		got, err := os.ReadFile(filepath.Join(matches[0], name))
		if err != nil || string(got) != want {
			t.Fatalf("%s: %q %v", name, got, err)
		}
	}
}

func TestUndoRemovesUnchangedSideDirectory(t *testing.T) {
	src, dest := undoPaths(t, strp("same"), strp("same"))
	srcDir := filepath.Join(filepath.Dir(src), "s")
	destDir := filepath.Join(filepath.Dir(dest), "s")
	mustWrite(t, filepath.Join(srcDir, "nested", "data"), "same")
	mustWrite(t, filepath.Join(destDir, "nested", "data"), "same")
	(&Staged{Dest: dest, Source: src, Created: []string{destDir}}).Undo()
	matches, err := filepath.Glob(destDir + ".preserved-*")
	if err != nil || exists(destDir) || len(matches) != 0 {
		t.Fatalf("unchanged directory remains: %v %v", matches, err)
	}
}

func TestUndoMakesPreservedCopiesPrivate(t *testing.T) {
	src, dest := undoPaths(t, strp("old"), strp("new content"))
	destDir := filepath.Join(filepath.Dir(dest), "s")
	nested := filepath.Join(destDir, "nested", "data")
	mustWrite(t, nested, "private content")
	for _, path := range []string{dest, nested} {
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	(&Staged{Dest: dest, Source: src, Created: []string{dest, destDir}}).Undo()
	file, _ := preservedCopy(t, dest)
	matches, err := filepath.Glob(destDir + ".preserved-*")
	if err != nil || len(matches) != 1 {
		t.Fatalf("preserved directories %v %v", matches, err)
	}
	for _, path := range []string{file, filepath.Join(matches[0], "nested", "data")} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s mode: %v %v", path, info, err)
		}
	}
}
