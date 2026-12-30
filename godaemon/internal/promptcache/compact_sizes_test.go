package promptcache

import "testing"

func TestACodexCompactionKeepsTheBeforeSizeAndFillsTheAfterSizeOnce(t *testing.T) {
	s := &Store{entries: map[string]*entry{"r": {}}}
	read := func(u CodexUsage) {
		t.Helper()
		applyReadingLocked(s.entries["r"], u, nil, true)
	}
	read(CodexUsage{Input: 321000, Window: 400000})
	read(CodexUsage{Input: 0, Window: 400000})
	if before, ok := s.CompactBefore("r"); !ok || before != 321000 {
		t.Fatal(before, ok)
	}
	if _, ok := s.TakeCompactAfter("r"); ok {
		t.Fatal("no after size before a non-zero reading")
	}
	read(CodexUsage{Input: 150000, Window: 400000, Compacted: true})
	if _, ok := s.TakeCompactAfter("r"); ok {
		t.Fatal("a compacted marker is not a size")
	}
	read(CodexUsage{Input: 98000, Window: 400000})
	if after, ok := s.TakeCompactAfter("r"); !ok || after != 98000 {
		t.Fatal(after, ok)
	}
	read(CodexUsage{Input: 100000, Window: 400000})
	if _, ok := s.TakeCompactAfter("r"); ok {
		t.Fatal("a later turn must not produce a second after size")
	}
	if before, ok := s.CompactBefore("r"); !ok || before != 321000 {
		t.Fatal(before, ok)
	}
}
