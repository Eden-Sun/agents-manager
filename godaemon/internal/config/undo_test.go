package config

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

func normalizeTree(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			x[k] = normalizeTree(val)
		}
		return x
	case []map[string]any:
		out := make([]any, len(x))
		for i, m := range x {
			out[i] = normalizeTree(m)
		}
		return out
	case []any:
		for i, val := range x {
			x[i] = normalizeTree(val)
		}
		return x
	}
	return v
}

func parseTree(t *testing.T, s string) map[string]any {
	t.Helper()
	m := map[string]any{}
	if _, err := toml.Decode(s, &m); err != nil {
		t.Fatal(err)
	}
	return normalizeTree(m).(map[string]any)
}

func undoText(t *testing.T, latest, before, applied string) (map[string]any, error) {
	t.Helper()
	l := parseTree(t, latest)
	err := undoTable(l, parseTree(t, before), parseTree(t, applied), "")
	return l, err
}

func TestUndoRestoresAddedDeletedAndModifiedRowsByKey(t *testing.T) {
	before := `
hosts = [{name="a", value="old"}, {name="b", value="restore"}]
projects = [{id="p", label="before", bots=[{id="b", name="A"}]}]
`
	applied := `
hosts = [{name="a", value="new"}, {name="c", value="remove"}]
projects = [{id="p", label="after", bots=[{id="b", name="A"}]}]
`
	latest := `
hosts = [{name="a", value="new", extra=true}, {name="c", value="remove"}, {name="d", value="keep"}]
projects = [{id="p", label="after", bots=[{id="b", name="B"}]}]
`
	expected := parseTree(t, `
hosts = [{name="a", value="old", extra=true}, {name="b", value="restore"}, {name="d", value="keep"}]
projects = [{id="p", label="before", bots=[{id="b", name="B"}]}]
`)
	got, err := undoText(t, latest, before, applied)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, expected) {
		t.Fatalf("got %#v\nwant %#v", got, expected)
	}
}

func TestUndoConflictsNameTheAffectedRowOrField(t *testing.T) {
	cases := []struct{ before, applied, latest, path string }{
		{"hosts = [{name='a', value='before'}]", "hosts = [{name='a', value='after'}]", "hosts = [{name='a', value='concurrent'}]", "hosts[0].value"},
		{"hosts = []", "hosts = [{name='a', value='added'}]", "hosts = [{name='a', value='edited after addition'}]", "hosts[0]"},
		{"hosts = [{name='a', value='removed'}]", "hosts = []", "hosts = [{name='a', value='recreated differently'}]", "hosts[0]"},
	}
	for _, c := range cases {
		_, err := undoText(t, c.latest, c.before, c.applied)
		if err == nil || !strings.Contains(err.Error(), c.path) {
			t.Fatalf("want error naming %s, got %v", c.path, err)
		}
	}
}

func TestUndoRestoringDeletedBotConflictsWhenItsNameWasReused(t *testing.T) {
	before := `projects = [{id="p", bots=[{id="old", name="same"}]}]`
	applied := `projects = [{id="p", bots=[]}]`
	latest := `projects = [{id="p", bots=[{id="new", name="same"}]}]`
	_, err := undoText(t, latest, before, applied)
	if err == nil || !strings.Contains(err.Error(), "duplicate a bot name at projects[0].bots") {
		t.Fatalf("got %v", err)
	}
}

func projectBlock(id, host, path string, bots ...[2]string) string {
	var b strings.Builder
	b.WriteString("[[projects]]\nid='" + id + "'\nlabel='" + id + "'\nhost='" + host + "'\npath='" + path + "'\n")
	for _, bot := range bots {
		b.WriteString("[[projects.bots]]\nid='" + bot[0] + "'\nname='" + bot[1] + "'\nkind='claude'\n")
	}
	return b.String()
}

func TestRollbackNeverCreatesADuplicateUniqueKey(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "alpha")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	sameDir := real + "/../alpha"
	cases := []struct {
		what, before, applied, latest, key string
	}{
		{"搬走後舊路徑被新專案用掉",
			projectBlock("a", "box", "/alpha"),
			projectBlock("a", "box", "/moved"),
			projectBlock("a", "box", "/moved") + projectBlock("b", "box", "/alpha"),
			"project path"},
		{"本機路徑寫法不同但正規化後相同",
			projectBlock("a", "local", real),
			projectBlock("a", "local", "/moved"),
			projectBlock("a", "local", "/moved") + projectBlock("b", "local", sameDir),
			"project path"},
		{"刪掉的專案同路徑重建",
			projectBlock("a", "box", "/alpha"),
			"",
			projectBlock("b", "box", "/alpha"),
			"project path"},
		{"bot 已移到別的專案",
			projectBlock("a", "box", "/alpha", [2]string{"x", "x"}) + projectBlock("b", "box", "/beta"),
			projectBlock("a", "box", "/alpha") + projectBlock("b", "box", "/beta"),
			projectBlock("a", "box", "/alpha") + projectBlock("b", "box", "/beta", [2]string{"x", "x"}),
			"bot id"},
	}
	for _, c := range cases {
		latest := parseTree(t, c.latest)
		before := parseTree(t, c.before)
		applied := parseTree(t, c.applied)
		untouched := parseTree(t, c.latest)
		err := undoTable(latest, before, applied, "")
		if err == nil {
			err = undoEnsureNoNewDuplicates(latest, untouched, before)
		}
		if err == nil || !strings.Contains(err.Error(), "config rollback would duplicate a "+c.key) {
			t.Fatalf("%s: got %v", c.what, err)
		}
	}
}

func TestRollbackStillRunsWhenNoNewDuplicateAppears(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "alpha")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	sameDir := real + "/../alpha"
	dup := projectBlock("c", "box", "/dup") + projectBlock("d", "box", "/dup")
	for _, c := range []struct{ host, path, otherHost, otherPath string }{
		{"box", "/alpha", "other", "/alpha"},
		{"box", real, "box", sameDir},
	} {
		before := parseTree(t, projectBlock("a", c.host, c.path)+dup)
		applied := parseTree(t, projectBlock("a", c.host, "/moved")+dup)
		latest := parseTree(t, projectBlock("a", c.host, "/moved")+projectBlock("b", c.otherHost, c.otherPath)+dup)
		untouched := parseTree(t, projectBlock("a", c.host, "/moved")+projectBlock("b", c.otherHost, c.otherPath)+dup)
		if err := undoTable(latest, before, applied, ""); err != nil {
			t.Fatal(err)
		}
		if err := undoEnsureNoNewDuplicates(latest, untouched, before); err != nil {
			t.Fatal(err)
		}
		projects := latest["projects"].([]any)
		if len(projects) != 4 {
			t.Fatalf("want 4 projects, got %d", len(projects))
		}
		if got := projects[0].(map[string]any)["path"]; got != c.path {
			t.Fatalf("path = %v, want %v", got, c.path)
		}
	}
}

func TestProjectedPathExpandsOnlyTildeLikeRust(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("HOME env semantics differ")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	proj := filepath.Join(home, "proj")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(proj)
	if err != nil {
		t.Fatal(err)
	}
	if got := ProjectedPath("local", "~/proj"); got != want {
		t.Fatalf("~/proj: got %q, want %q", got, want)
	}
	for _, raw := range []string{"$HOME/proj", "${HOME}/proj"} {
		if got := ProjectedPath("local", raw); got != raw {
			t.Fatalf("%s: got %q, want raw %q", raw, got, raw)
		}
	}
}

func TestProjectedPathCanonicalizesOnlyLocalExistingPaths(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics differ")
	}
	dir := t.TempDir()
	real := filepath.Join(dir, "real")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}
	if got := ProjectedPath("local", link); got != want {
		t.Fatalf("local symlink: got %q, want %q", got, want)
	}
	missing := filepath.Join(dir, "missing")
	if got := ProjectedPath("local", missing); got != missing {
		t.Fatalf("local missing: got %q, want raw %q", got, missing)
	}
	if got := ProjectedPath("box", link); got != link {
		t.Fatalf("remote: got %q, want raw %q", got, link)
	}
}
