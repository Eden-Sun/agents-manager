package tomltext

import (
	"errors"
	"testing"
)

func ownedAll([]string) bool { return true }

func TestMergeKeepsAnEmptyParentTableHeaderThatStillHasSubtables(t *testing.T) {
	old := "# 各用途開關\n[claude_api.uses]\n\n[claude_api.uses.message_translate]\nenabled = true\n\n[other]\nx = 1\n"
	next := "[claude_api.uses.message_translate]\nenabled = true\n\n[other]\nx = 2\n"
	want := "# 各用途開關\n[claude_api.uses]\n\n[claude_api.uses.message_translate]\nenabled = true\n\n[other]\nx = 2\n"
	got, err := Merge(old, next, ownedAll)
	if err != nil || got != want {
		t.Fatalf("%v\n got %q\nwant %q", err, got, want)
	}
}

func TestMergeKeepsAnEmptySubtableHeaderOfABotWhileItsSubtableStays(t *testing.T) {
	old := "[[projects]]\nid = \"p1\"\nlabel = \"a\"\n\n[projects.runtime]\n\n[projects.runtime.x]\nv = 1\n"
	next := "[[projects]]\nid = \"p1\"\nlabel = \"b\"\n\n[projects.runtime.x]\nv = 1\n"
	want := "[[projects]]\nid = \"p1\"\nlabel = \"b\"\n\n[projects.runtime]\n\n[projects.runtime.x]\nv = 1\n"
	got, err := Merge(old, next, ownedAll)
	if err != nil || got != want {
		t.Fatalf("%v\n got %q\nwant %q", err, got, want)
	}
}

func TestMergeDeletesAnEmptyParentHeaderWhenEverySubtableIsGone(t *testing.T) {
	old := "[[projects]]\nid = \"p1\"\nlabel = \"a\"\n\n[projects.runtime]\n\n[projects.runtime.x]\nv = 1\n"
	next := "[[projects]]\nid = \"p1\"\nlabel = \"b\"\n"
	want := "[[projects]]\nid = \"p1\"\nlabel = \"b\"\n"
	got, err := Merge(old, next, ownedAll)
	if err != nil || got != want {
		t.Fatalf("%v\n got %q\nwant %q", err, got, want)
	}
}

func TestMergeFallsBackWhenACommentedEmptyArrayBecomesAnArrayOfTables(t *testing.T) {
	old := "# 專案總覽\nprojects = []\n"
	next := "[[projects]]\nid = \"p1\"\n"
	if got, err := Merge(old, next, ownedAll); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Merge = %q, %v; want ErrUnsupported so the tree rewrite keeps the comment", got, err)
	}
	got, err := MergeTree(old, next, ownedAll, nil)
	want := "# 專案總覽\n[[projects]]\nid = \"p1\"\n"
	if err != nil || got != want {
		t.Fatalf("MergeTree: %v\n got %q\nwant %q", err, got, want)
	}
}

func TestMergeFallsBackWhenACommentedInlineTableBecomesATable(t *testing.T) {
	old := "[t]\n# 環境註解\nenv = { A = \"1\" }\n"
	next := "[t]\n[t.env]\nA = \"1\"\n"
	if got, err := Merge(old, next, ownedAll); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Merge = %q, %v; want ErrUnsupported so the tree rewrite keeps the comment", got, err)
	}
}

func TestMergeFallsBackWhenDeletingAProjectWouldTakeAForeignTableWithIt(t *testing.T) {
	old := "[[projects]]\nid = \"p1\"\n\n[future_table]\nx = 1\n\n[[projects.bots]]\nid = \"b1\"\n\n[[projects]]\nid = \"p2\"\n"
	next := "[[projects]]\nid = \"p2\"\n"
	if got, err := Merge(old, next, ownedAll); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Merge = %q, %v; want ErrUnsupported so the foreign table survives a full rewrite", got, err)
	}
}
