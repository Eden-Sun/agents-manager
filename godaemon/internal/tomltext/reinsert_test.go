package tomltext

import "testing"

func TestReinsertRestoresRemovedBlocksFromTheEarlierText(t *testing.T) {
	from := "[server]\nx = 1\n\n# one\n[[projects]]\nid = 'p1'\nextra = 1\n\n# bot a\n[[projects.bots]]\nid = 'a'\nnote = 'keep'\n\n[[projects.bots]]\nid = 'b'\n\n# two\n[[projects]]\nid = \"p2\"  # tail\nfuture = true\n\n[[projects.bots]]\nid = 'c'\n\n[tail]\ny = 2\n"
	old := "[server]\nx = 1\n\n# one\n[[projects]]\nid = 'p1'\nextra = 1\n\n[[projects.bots]]\nid = 'b'\n\n[tail]\ny = 2\n"
	all := func(string, string) bool { return true }
	got, err := Reinsert(old, from, "projects", "bots", all)
	if err != nil {
		t.Fatal(err)
	}
	want := "[server]\nx = 1\n\n# one\n[[projects]]\nid = 'p1'\nextra = 1\n\n[[projects.bots]]\nid = 'b'\n\n# bot a\n[[projects.bots]]\nid = 'a'\nnote = 'keep'\n\n# two\n[[projects]]\nid = \"p2\"  # tail\nfuture = true\n\n[[projects.bots]]\nid = 'c'\n\n[tail]\ny = 2\n"
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	only := func(parent, id string) bool { return parent == "p1" && id == "a" }
	got, err = Reinsert(old, from, "projects", "bots", only)
	if err != nil {
		t.Fatal(err)
	}
	if want := "[server]\nx = 1\n\n# one\n[[projects]]\nid = 'p1'\nextra = 1\n\n[[projects.bots]]\nid = 'b'\n\n# bot a\n[[projects.bots]]\nid = 'a'\nnote = 'keep'\n\n[tail]\ny = 2\n"; got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	if got, err := Reinsert(old, from, "projects", "bots", func(string, string) bool { return false }); err != nil || got != old {
		t.Fatalf("nothing wanted leaves the text alone: %v\n%s", err, got)
	}
	if got, err := Reinsert("", from, "projects", "bots", func(p, id string) bool { return p == "" && id == "p2" }); err != nil || got != "\n# two\n[[projects]]\nid = \"p2\"  # tail\nfuture = true\n\n[[projects.bots]]\nid = 'c'\n" {
		t.Fatalf("%v\n%q", err, got)
	}
}
