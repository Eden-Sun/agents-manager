package calltalk

import (
	"strconv"
	"testing"
	"time"
)

func TestAVeryLongCallKeepsItsLastLines(t *testing.T) {
	start := time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)
	all := make([]Line, maxLines+5)
	for i := range all {
		all[i] = Line{ID: strconv.Itoa(i), At: stamp(start.Add(time.Duration(i) * time.Second)), Who: WhoUser, Text: "x"}
	}
	rec := Record{StartedAt: stamp(start)}
	if !rec.add(all[:maxLines], time.Time{}, 0) || !rec.add(all[maxLines:], time.Time{}, 0) {
		t.Fatal("new lines were not taken")
	}
	if n := len(rec.Lines); n != maxLines || rec.Lines[0].ID != "5" || rec.Lines[n-1].ID != strconv.Itoa(maxLines+4) {
		t.Fatalf("%d lines, %s to %s", n, rec.Lines[0].ID, rec.Lines[n-1].ID)
	}
	if rec.add(all, time.Time{}, 0) {
		t.Fatal("reading the dropped lines again counts as a change")
	}
}
