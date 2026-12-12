package delivery

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type recordingClock struct {
	ports.Clock
	nowMs  int64
	sleeps []time.Duration
	events *[]string
	onGap  func()
}

func (c *recordingClock) MonoNow() ports.MonoTime { return ports.MonoTime(c.nowMs) }
func (c *recordingClock) Since(t ports.MonoTime) time.Duration {
	return time.Duration(c.nowMs - int64(t))
}
func (c *recordingClock) Sleep(ctx context.Context, d time.Duration) error {
	c.sleeps = append(c.sleeps, d)
	c.nowMs += int64(d)
	if c.events != nil {
		*c.events = append(*c.events, "sleep:"+d.String())
	}
	if d == 300*time.Millisecond && c.onGap != nil {
		c.onGap()
		return ctx.Err()
	}
	return nil
}

func TestMuseWaits300msAfterPasteBeforeEnter(t *testing.T) {
	var events []string
	clock := &recordingClock{events: &events}
	s := sendServices(&fakeLate{})
	s.Clock = clock
	screen := museRule80 + "\n❯ hello there\n" + museRule80 + "\n  muse-ember-1.1 · low\n"
	f := &museScreenFake{screen: museIdleScreen(), afterSend: screen, afterEnter: museEchoScreen("hello there"), events: &events}
	d, err := s.DeliverPrompt(context.Background(), f, runWithPane(), db.Bot{Kind: "muse"}, "hello there", true, false)
	if err != nil {
		t.Fatal(err)
	}
	if d.Reason == "composer_unreadable" || len(f.keys) == 0 || f.keys[0] != "Enter" {
		t.Fatalf("muse draft in view must be submitted: %+v keys=%v", d, f.keys)
	}
	gapAt := slices.Index(events, "sleep:300ms")
	enterAt := slices.Index(events, "key:Enter")
	if gapAt < 0 || enterAt < 0 || gapAt > enterAt {
		t.Fatalf("the 300ms wait must come after the paste and before Enter: %v", events)
	}
	if !slices.Contains(events[:gapAt], "sendtext") {
		t.Fatalf("the wait must follow the paste: %v", events)
	}
}

func TestMuseCancelDuringTheSubmitGapNeverPressesEnter(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	clock := &recordingClock{onGap: cancel}
	s := sendServices(&fakeLate{})
	s.Clock = clock
	screen := museRule80 + "\n❯ hello there\n" + museRule80 + "\n  muse-ember-1.1 · low\n"
	f := &museScreenFake{screen: museIdleScreen(), afterSend: screen, afterEnter: museEchoScreen("hello there")}
	_, err := s.DeliverPrompt(ctx, f, runWithPane(), db.Bot{Kind: "muse"}, "hello there", true, false)
	if err == nil {
		t.Fatal("cancelling during the gap must surface an error")
	}
	for _, k := range f.keys {
		if strings.Contains(k, "Enter") {
			t.Fatalf("no Enter may be pressed after cancellation, keys=%v", f.keys)
		}
	}
}

func TestOtherKindsDoNotWait300msBeforeEnter(t *testing.T) {
	clock := &recordingClock{}
	s := sendServices(&fakeLate{})
	s.Clock = clock
	f := &fakeTypist{}
	d, err := s.DeliverPrompt(context.Background(), f, runWithPane(), db.Bot{Kind: "claude"}, "hello there", true, false)
	if err != nil {
		t.Fatal(err)
	}
	if d.Kind != Submitted || len(f.keys) == 0 || f.keys[0] != "Enter" {
		t.Fatalf("claude delivery sanity: %+v keys=%v", d, f.keys)
	}
	if slices.Contains(clock.sleeps, 300*time.Millisecond) {
		t.Fatalf("only muse waits 300ms, sleeps=%v", clock.sleeps)
	}
}
