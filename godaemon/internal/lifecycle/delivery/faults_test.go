package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type faultClock struct {
	*autoClock
	lp *livePane
}

func (c faultClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := c.lp.fault("sleep"); err != nil {
		return err
	}
	return c.autoClock.Sleep(ctx, d)
}

type faultCase struct {
	name string
	rig  func(t *testing.T) *liveRig
	run  func(t *testing.T, r *liveRig) (Delivered, error)
}

func deliverText(text string) func(t *testing.T, r *liveRig) (Delivered, error) {
	return func(_ *testing.T, r *liveRig) (Delivered, error) {
		return r.s.DeliverPrompt(context.Background(), r.lp, r.run, r.bot, text, false, false)
	}
}

func typeOnly(text string, proof ProofKind) func(t *testing.T, r *liveRig) (Delivered, error) {
	return func(_ *testing.T, r *liveRig) (Delivered, error) {
		ty, err := r.s.TypeText(context.Background(), r.lp, r.run, r.bot, text, typed(proof))
		if ty.Ready {
			return Delivered{Kind: Submitted}, err
		}
		return ty.Done, err
	}
}

func faultCases(t *testing.T) []faultCase {
	cold := fixture(t, "claude-2.1.304-cold-resume-unsent-synthetic.txt")
	agyText := rustFixture(t, "agy-mid.sent.txt")
	return []faultCase{
		{"claude echo", func(t *testing.T) *liveRig { return newRig(t, wide("claude")) }, deliverText("hello there")},
		{"claude transcript", func(t *testing.T) *liveRig { r := newRig(t, wide("claude")); r.withTranscript(t); return r }, deliverText("第一行\n第二行")},
		{"swallowed paste", func(t *testing.T) *liveRig { lp := wide("claude"); lp.swallowText = true; return newRig(t, lp) }, deliverText("Reply with PONG please")},
		{"unverified late redraw", func(t *testing.T) *liveRig {
			lp := wide("grok")
			lp.swallowText = true
			lp.afterRead = redrawAfterSend([]string{"第一行", "第二行"}, 2)
			return newRig(t, lp)
		}, deliverText("第一行\n第二行")},
		{"swallowed enter", func(t *testing.T) *liveRig { lp := wide("codex"); lp.swallowEnter = true; return newRig(t, lp) }, deliverText("第一行\n第二行")},
		{"agent prompt", func(t *testing.T) *liveRig {
			lp := wide("claude")
			lp.bound = true
			r := newRig(t, lp)
			r.host.typed = false
			return r
		}, deliverText("Reply with PONG please")},
		{"agy help before", func(t *testing.T) *liveRig { r, _ := agyRig(t); r.lp.overlay = agyHelp; return r }, typeOnly("hello there", ProofEchoRow)},
		{"agy survey before with stray zero", func(t *testing.T) *liveRig {
			r, _ := agyRig(t)
			r.lp.overlay = agySurvey
			r.lp.onKey = func(lp *livePane, k string) bool {
				if k == "0" {
					lp.overlay, lp.composer = "", []string{"0"}
					return true
				}
				return false
			}
			return r
		}, typeOnly("hello there", ProofEchoRow)},
		{"agy help after", func(t *testing.T) *liveRig {
			r, _ := agyRig(t)
			r.lp.afterTyped = func(lp *livePane) { lp.overlay = agyHelp }
			return r
		}, typeOnly("hello there", ProofEchoRow)},
		{"agy survey after with stray zero", func(t *testing.T) *liveRig {
			r, _ := agyRig(t)
			r.lp.afterTyped = func(lp *livePane) { lp.overlay = agySurvey }
			r.lp.onKey = func(lp *livePane, k string) bool {
				if k == "0" {
					lp.overlay = ""
					lp.composer = append(lp.composer, "0")
					return true
				}
				return false
			}
			return r
		}, typeOnly("hello there", ProofEchoRow)},
		{"cold resume after typing", func(t *testing.T) *liveRig {
			r := newRig(t, wide("claude"))
			r.lp.afterTyped = func(lp *livePane) { lp.overlay = cold }
			r.s.Resume = resumeThat(func() { r.lp.overlay = "" })
			return r
		}, typeOnly("hello there", ProofEchoRow)},
		{"claude truncated", func(t *testing.T) *liveRig { return pasteRig(t, "claude", 100) }, deliverText(strings.Join(rustLines(longPaste())[:20], "\n"))},
		{"agy truncated", func(t *testing.T) *liveRig { r, _ := agyRig(t); r.lp.dropHeadOver = 100; return r }, typeOnly(agyText, ProofEchoRow)},
		{"agy truncated never clears", func(t *testing.T) *liveRig {
			r, _ := agyRig(t)
			r.lp.dropHeadOver = 100
			r.lp.onKey = func(*livePane, string) bool { return true }
			return r
		}, typeOnly(agyText, ProofEchoRow)},
		{"codex menu while typing", func(t *testing.T) *liveRig {
			r := codexRig(t, "")
			r.lp.onKey = closesOn("escape")
			return r
		}, typeOnly("第一行\n第二行 $AM_OUTBOX", ProofUnverified)},
		{"codex menu while confirming", func(t *testing.T) *liveRig {
			r := newRig(t, wide("codex"))
			shown := false
			r.lp.onKey = func(lp *livePane, k string) bool {
				switch {
				case k == "enter" && !shown:
					shown = true
					lp.overlay = codexMenu + lp.renderPlain()
					return true
				case k == "escape":
					lp.overlay = ""
					return true
				}
				return false
			}
			return r
		}, deliverText("第一行\n第二行")},
	}
}

func TestAFailedPaneWriteReadOrSleepStopsEveryFurtherStep(t *testing.T) {
	for _, c := range faultCases(t) {
		base := c.rig(t)
		base.s.Clock = faultClock{&autoClock{}, base.lp}
		if _, err := c.run(t, base); err != nil {
			t.Fatalf("%s: baseline: %v", c.name, err)
		}
		total := base.lp.ops
		if total == 0 {
			t.Fatalf("%s: no ops", c.name)
		}
		for n := 1; n <= total; n++ {
			r := c.rig(t)
			r.s.Clock = faultClock{&autoClock{}, r.lp}
			r.lp.failAt = n
			d, err := c.run(t, r)
			where := fmt.Sprintf("%s: op %d/%d", c.name, n, total)
			if r.lp.ops != n {
				t.Fatalf("%s: %d more steps after the failure (calls %v)", where, r.lp.ops-n, r.lp.calls)
			}
			if err == nil && (d.Kind == Submitted || d.Kind == Handed || d.Kind == Unverified || d.Reason == "") {
				t.Fatalf("%s: reported %v after a failed %s", where, d, r.lp.failed)
			}
			mustErr := r.lp.failed != "pane.read" || r.lp.wrote
			if mustErr && err == nil {
				t.Fatalf("%s: a failed %s was turned into %v instead of an error", where, r.lp.failed, d)
			}
		}
	}
}

type faultFS struct {
	ports.LocalFS
	lp      *livePane
	opens   int
	failAt  int
	afterIO bool
}

func (f *faultFS) OpenRegular(ctx context.Context, path string) (ports.FileHandle, error) {
	f.opens++
	if f.failAt > 0 && f.opens == f.failAt {
		f.afterIO = f.lp.wrote && f.lp.count("pane.send_keys") == 0
		return nil, errors.New("transcript unreadable")
	}
	return f.LocalFS.OpenRegular(ctx, path)
}

func TestATranscriptReadFailingBetweenTypingAndEnterIsAnErrorNotAGuess(t *testing.T) {
	cases := []faultCase{
		{"transcript", func(t *testing.T) *liveRig { r := newRig(t, wide("claude")); r.withTranscript(t); return r }, deliverText("第一行\n第二行")},
		{"swallowed paste", func(t *testing.T) *liveRig {
			lp := wide("claude")
			lp.swallowText = true
			r := newRig(t, lp)
			r.withTranscript(t)
			return r
		}, deliverText("第一行\n第二行")},
		{"submitted while typing", func(t *testing.T) *liveRig {
			r := newRig(t, wide("claude"))
			r.withTranscript(t)
			r.lp.afterTyped = func(lp *livePane) { lp.submit() }
			return r
		}, deliverText("第一行\n第二行")},
	}
	for _, c := range cases {
		base := c.rig(t)
		fs := &faultFS{LocalFS: base.s.Files, lp: base.lp}
		base.s.Files = fs
		if _, err := c.run(t, base); err != nil {
			t.Fatalf("%s: baseline: %v", c.name, err)
		}
		total := fs.opens
		for n := 1; n <= total; n++ {
			r := c.rig(t)
			f := &faultFS{LocalFS: r.s.Files, lp: r.lp, failAt: n}
			r.s.Files = f
			d, err := c.run(t, r)
			if f.afterIO && err == nil {
				t.Fatalf("%s: read %d/%d after typing failed but returned %v", c.name, n, total, d)
			}
		}
	}
}
