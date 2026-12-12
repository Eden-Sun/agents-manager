//go:build unix

package agycopy

import (
	"bytes"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestTheWorkspaceIsTheFirstFileURI(t *testing.T) {
	for _, c := range []struct {
		blob []byte
		want string
		ok   bool
	}{{meta(oldDir), oldDir, true}, {meta("/tmp/a%20b"), "/tmp/a b", true}, {[]byte("\x0a\x03abc"), "", false}, {meta("/tmp/a%2"), "", false}, {meta(oldDir)[:20], "", false}} {
		if got, ok := WorkspaceOf(c.blob); got != c.want || ok != c.ok {
			t.Errorf("%q %v, want %q", got, ok, c.want)
		}
	}
}

func TestAMovedRootIsRewrittenWithEveryLengthRecomputed(t *testing.T) {
	long := "/Users/u/" + strings.Repeat("x", 200)
	for _, c := range []struct{ from, to string }{{oldDir, newDir}, {newDir, long}} {
		next, ok := Rewrite(meta(c.from), Patterns(c.from, c.to))
		if !ok || !bytes.Equal(next, meta(c.to)) {
			t.Fatalf("%s -> %s: %v\n%X", c.from, c.to, ok, next)
		}
		if _, ok := Rewrite(next, Patterns(c.from, c.to)); ok {
			t.Fatalf("%s: already moved", c.to)
		}
	}
	inner := func(root string) []byte {
		return slices.Concat(lenField(1, []byte("file://"+root)), lenField(15, []byte("xy")))
	}
	nested := func(root string) []byte { return slices.Concat(lenField(3, inner(root)), intField(4, 1)) }
	if next, ok := Rewrite(nested(oldDir), Patterns(oldDir, newDir)); !ok || !bytes.Equal(next, nested(newDir)) {
		t.Fatalf("a path followed by a letter-like tag byte: %v %X", ok, next)
	}
}

func TestAPathInTextIsReplacedButItsSiblingsAreNot(t *testing.T) {
	text := func(root string) []byte {
		return slices.Concat(intField(1, 7), lenField(2, []byte("cd "+root+" && ls "+root+"/src; "+oldDir+"-backup "+oldDir+"2 "+oldDir+".old "+oldDir+"_x")))
	}
	if next, ok := Rewrite(text(oldDir), Patterns(oldDir, newDir)); !ok || !bytes.Equal(next, text(newDir)) {
		t.Fatalf("%v %s", ok, next)
	}
	for name, raw := range map[string][]byte{"not protobuf": []byte("\x07" + oldDir), "cut short": meta(oldDir)[:60]} {
		if next, ok := Rewrite(raw, Patterns(oldDir, newDir)); ok {
			t.Errorf("%s was rewritten: %X", name, next)
		}
	}
}

func TestTheSameOrARelativeRootNeedsNoRewrite(t *testing.T) {
	for _, c := range []struct {
		from, to string
		n        int
	}{{newDir, newDir, 0}, {newDir + "/", newDir, 0}, {" " + newDir, newDir + "//", 0}, {"rel/dir", newDir, 0}, {newDir, "rel", 0}, {oldDir, newDir, 1}, {"/a b", "/c", 2}, {"/c", "/a b", 2}} {
		if got := len(Patterns(c.from, c.to)); got != c.n {
			t.Errorf("%q -> %q: %d patterns, want %d", c.from, c.to, got, c.n)
		}
	}
	if p := Patterns("/a b", "/ü"); string(p[1].From) != "/a%20b" || string(p[1].To) != "/%C3%BC" {
		t.Fatalf("%s %s", p[1].From, p[1].To)
	}
}

func TestProbeAndUpdateSQLIgnoreNamesAndRowsThatAreNotPlain(t *testing.T) {
	probe := ParseProbe(fmt.Sprintf("M|%X\nC|steps|step_payload\r\nC|bad name|x\nC|a.b|x\nC|executor_metadata|data\nM|00|extra\n", meta(oldDir)))
	if probe.Workspace == nil || *probe.Workspace != oldDir || probe.HasWorkspaceBlob() {
		t.Fatalf("%+v", probe)
	}
	if want := []Column{{"steps", "step_payload"}, {"executor_metadata", "data"}}; !reflect.DeepEqual(probe.Columns, want) {
		t.Fatalf("%+v", probe.Columns)
	}
	if !ParseProbe("C|trajectory_metadata_blob|data\n").HasWorkspaceBlob() {
		t.Fatal("the workspace column was not seen")
	}
	pats := Patterns(oldDir, newDir)
	cells, ok := CellsSQL(probe.Columns[:1], pats)
	if want := fmt.Sprintf(`SELECT 'steps', 'step_payload', rowid, hex("step_payload") FROM "steps" WHERE typeof("step_payload") = 'blob' AND (instr("step_payload", X'%X') > 0);`, oldDir); !ok || cells != want {
		t.Fatalf("%s\nwant %s", cells, want)
	}
	if _, ok := CellsSQL(nil, pats); ok {
		t.Fatal("no columns, no query")
	}
	if _, ok := CellsSQL(probe.Columns, nil); ok {
		t.Fatal("no patterns, no query")
	}
	rows := fmt.Sprintf("trajectory_metadata_blob|data|1|%X\nsteps|step_payload|2|%X\nsteps|x;drop|3|%X\nsteps|step_payload|1 OR 1|%X\n", meta(oldDir), "\x07nope", meta(oldDir), meta(oldDir))
	update, n := UpdateSQL(rows, pats)
	if want := fmt.Sprintf("BEGIN;\nUPDATE \"trajectory_metadata_blob\" SET \"data\" = X'%X' WHERE rowid = 1;\nCOMMIT;\n", meta(newDir)); n != 1 || update != want {
		t.Fatalf("%d %s\nwant %s", n, update, want)
	}
	if update, n := UpdateSQL("", pats); n != 0 || update != "" {
		t.Fatalf("%d %q", n, update)
	}
}
