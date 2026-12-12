package releasetriagecheck

import (
	"bytes"
	"testing"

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
