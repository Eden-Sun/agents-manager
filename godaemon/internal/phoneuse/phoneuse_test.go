package phoneuse

import (
	"fmt"
	"testing"
	"time"
)

type clock struct{ now time.Time }

func rig() (*clock, *Tracker) {
	c := &clock{now: time.Unix(1_800_000_000, 0)}
	t := New(func() time.Time { return c.now })
	t.StartAt(c.now.Add(-time.Hour))
	return c, t
}

func report(phone, visible bool, idle time.Duration) []byte {
	return fmt.Appendf(nil, `{"type":"phone_use","phone":%v,"visible":%v,"idle_ms":%d}`, phone, visible, idle.Milliseconds())
}

func TestOnlyAVisibleRecentlyTouchedPhoneCounts(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  []byte
		want bool
	}{
		{"touched just now", report(true, true, 0), true},
		{"touched under three minutes ago", report(true, true, ActiveFor-time.Second), true},
		{"touched three minutes ago", report(true, true, ActiveFor), false},
		{"hidden", report(true, false, 0), false},
		{"desktop", report(false, true, 0), false},
		{"clock ahead", report(true, true, -time.Hour), true},
		{"other message", []byte(`{"type":"hello","phone":true,"visible":true,"idle_ms":0}`), false},
		{"no idle time", []byte(`{"type":"phone_use","phone":true,"visible":true}`), false},
		{"not json", []byte(`x`), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, tr := rig()
			tr.Open().Report(tc.raw)
			if got := tr.InUse(); got != tc.want {
				t.Fatalf("in use = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestUseEndsWithTimeHidingOrTheSocket(t *testing.T) {
	c, tr := rig()
	page := tr.Open()
	page.Report(report(true, true, time.Minute))
	c.now = c.now.Add(2*time.Minute - time.Second)
	if !tr.InUse() {
		t.Fatal("the touch is under three minutes old")
	}
	c.now = c.now.Add(time.Second)
	if tr.InUse() {
		t.Fatal("a stale report must end the use")
	}
	page.Report(report(true, true, 0))
	page.Report(report(true, false, 0))
	if tr.InUse() {
		t.Fatal("hiding the page must end the use")
	}
	other := tr.Open()
	other.Report(report(true, true, 0))
	page.Close()
	if !tr.InUse() {
		t.Fatal("another phone is still in use")
	}
	other.Close()
	other.Report(report(true, true, 0))
	if tr.InUse() || len(tr.pages) != 0 {
		t.Fatal("a closed socket must leave nothing behind")
	}
}

func TestBlocksUntilSettled(t *testing.T) {
	c, _ := rig()
	tr := New(func() time.Time { return c.now })
	if !tr.Blocks() || tr.InUse() {
		t.Fatal("before the start nobody can have reported")
	}
	tr.StartAt(c.now)
	c.now = c.now.Add(Settle - time.Second)
	if !tr.Blocks() {
		t.Fatal("a phone may still be reconnecting")
	}
	c.now = c.now.Add(time.Second)
	if tr.Blocks() {
		t.Fatal("settled and nobody reported")
	}
}
