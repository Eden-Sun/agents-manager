package meeting

import (
	"testing"
)

func TestIntroCacheKeepsLoadedFramesAndRetriesWhenEmpty(t *testing.T) {
	want := [][]byte{{1, 2, 3}}
	available := want
	calls := 0
	spoken := introCache(func(name, style string) [][]byte {
		calls++
		return available
	}, "弱雞", "請用台灣的說法")
	if calls != 1 {
		t.Fatalf("loaded %d times at start, want 1", calls)
	}
	available = nil
	if got := spoken(); len(got) != 1 || got[0][0] != 1 {
		t.Fatalf("first call lost cached frames: %v", got)
	}
	if got := spoken(); len(got) != 1 || got[0][0] != 1 {
		t.Fatalf("redial lost cached frames after file removal: %v", got)
	}
	if calls != 1 {
		t.Fatalf("re-read disk %d times, want 1", calls)
	}

	var late [][]byte
	lateCalls := 0
	retry := introCache(func(name, style string) [][]byte {
		lateCalls++
		return late
	}, "若姬", "請用柔和的女聲，用台灣的說法")
	if got := retry(); len(got) != 0 {
		t.Fatalf("expected empty before ready, got %v", got)
	}
	late = [][]byte{{9, 8}}
	if got := retry(); len(got) != 1 || got[0][0] != 9 {
		t.Fatalf("did not retry on redial: %v", got)
	}
	late = nil
	if got := retry(); len(got) != 1 || got[0][0] != 9 {
		t.Fatalf("did not keep frames after late load: %v", got)
	}
	if lateCalls != 3 {
		t.Fatalf("lateCalls = %d, want 3", lateCalls)
	}
}
