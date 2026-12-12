package releasetriagecheck

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestTheDefaultOpenerWritesTheBaselineAndTheNextRunReadsItBack(t *testing.T) {
	dir, ro := testdb.Fresh(t, "")
	t.Cleanup(func() { _ = ro.Close() })
	t.Setenv("AM_DATA_DIR", dir)
	feed := writeFeed(t, "claude_2.1.276-278.md")
	args := []string{"--kind", "claude", "--feed-file", feed, "--to", "2.1.278"}
	var out, errb bytes.Buffer
	if code := runWith(DefaultDeps(), append(args, "--installed", "2.1.276"), &out, &errb); code != 0 || !bytes.Contains(out.Bytes(), []byte(`"from":"2.1.276"`)) {
		t.Fatalf("baseline run: exit %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}
	out.Reset()
	if code := runWith(DefaultDeps(), args, &out, &errb); code != 0 || !bytes.Contains(out.Bytes(), []byte(`"pending":[{`)) {
		t.Fatalf("the next run must read the baseline back and report pending versions: exit %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}
}

func TestWithoutAmDataDirTheLedgerIsTheHomeDataDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AM_DATA_DIR", "")
	dataDir := filepath.Join(home, ".config", "agents-manager")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	fresh, ro := testdb.Fresh(t, "")
	t.Cleanup(func() { _ = ro.Close() })
	tpl, err := os.ReadFile(db.Path(fresh))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(db.Path(dataDir), tpl, 0o600); err != nil {
		t.Fatal(err)
	}
	feed := writeFeed(t, "claude_2.1.276-278.md")
	args := []string{"--kind", "claude", "--feed-file", feed, "--to", "2.1.278"}
	var out, errb bytes.Buffer
	if code := runWith(DefaultDeps(), append(args, "--installed", "2.1.276"), &out, &errb); code != 0 {
		t.Fatalf("baseline run: exit %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}
	out.Reset()
	if code := runWith(DefaultDeps(), args, &out, &errb); code != 0 || !bytes.Contains(out.Bytes(), []byte(`"pending":[{`)) {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}
}
