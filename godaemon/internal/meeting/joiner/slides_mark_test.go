package joiner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/meeting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

func markPageJPEG(t *testing.T, width int, shade uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, 720))
	for y := range 720 {
		for x := range width {
			img.Set(x, y, color.RGBA{shade, shade, shade, 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

const markScan = `const read = v => {
	const c = window.__mc || (window.__mc = Object.assign(document.createElement('canvas'), { width: 1280, height: 720 }));
	const g = c.getContext('2d', { willReadFrequently: true });
	g.drawImage(v, 0, 0, 1280, 720);
	const d = g.getImageData(0, 0, 1280, 720).data;
	const red = (x, y) => { const i = (y * 1280 + x) * 4; return d[i] > 150 && d[i + 1] < 110 && d[i + 2] < 120 };
	let l = 1280, t = 720, r = -1, b = -1, n = 0;
	for (let y = 0; y < 720; y++) for (let x = 0; x < 1280; x++) if (red(x, y)) { n++; if (x < l) l = x; if (x > r) r = x; if (y < t) t = y; if (y > b) b = y }
	let thick = 0, filled = false;
	if (n) {
		const mx = (l + r) >> 1, my = (t + b) >> 1;
		for (let x = l; x <= r && red(x, my); x++) thick++;
		filled = red(mx, my);
	}
	return { l, t, r: r + 1, b: b + 1, n, thick, filled, shade: d[(700 * 1280 + 640) * 4] };
}`

type markSeen struct {
	L, T, R, B, N, Thick, Shade int
	Filled                      bool
}

func seeMark(t *testing.T, r *room) markSeen {
	t.Helper()
	var got markSeen
	if err := r.other.eval("(() => { "+markScan+"; const v = window.__video; return v && v.videoWidth ? read(v) : { n: -1 } })()", &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func (m markSeen) frames(want meeting.SlideMark) bool {
	off := func(got int, frac float64, size int) bool {
		d := float64(got) - frac*float64(size)
		return d < -3 || d > 3
	}
	return m.N > 0 && !m.Filled && m.Thick >= 3 && m.Thick <= 9 &&
		!off(m.L, want.X, 1280) && !off(m.T, want.Y, 720) && !off(m.R, want.X+want.W, 1280) && !off(m.B, want.Y+want.H, 720)
}

func awaitSeen(t *testing.T, r *room, what string, ok func(markSeen) bool) markSeen {
	t.Helper()
	var got markSeen
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if got = seeMark(t, r); ok(got) {
			return got
		}
	}
	t.Fatalf("%s: last seen %+v", what, got)
	return got
}

func holdSeen(t *testing.T, r *room, what string, ok func(markSeen) bool) {
	t.Helper()
	for end := time.Now().Add(700 * time.Millisecond); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if got := seeMark(t, r); !ok(got) {
			t.Fatalf("%s: %+v", what, got)
		}
	}
}

func shadeNear(got, want int) bool { return got > want-15 && got < want+15 }

func TestSlidesMarkReachesTheSecondPeer(t *testing.T) {
	r := newRoom(t)
	r.join2(t)
	var svc *meeting.Service
	j, err := New(Config{Dir: filepath.Join(t.TempDir(), "meeting"), Chrome: needChrome(t), Name: func() string { return testName }, Slides: true, SlidesEvent: func(payload string) {
		if svc != nil {
			svc.SlidesEvent(payload)
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	loopback(j)
	g := &phone{done: make(chan error), caps: make(chan meeting.Caption)}
	svc, err = meeting.New(context.Background(), meeting.Config{Phone: g, Joiner: j, Calls: &voicecall.Service{}, Dir: filepath.Dir(j.cfg.Dir), Slides: true,
		Entry: func(context.Context, string) bool { return true }, Eligible: func(context.Context, string) bool { return true }, Emit: func(context.Context, string, any) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Start(context.Background(), "bot", r.link("slides"), testPassword); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		svc.Leave()
		waitFor(t, 15*time.Second, "end", func() bool { return over(svc) })
	})
	waitFor(t, 15*time.Second, "in the meeting and ready", func() bool {
		v := svc.Current()
		return v != nil && v.State == meeting.InMeeting && v.Ready
	})
	if _, err := openAll(svc); err != nil {
		t.Fatal(err)
	}
	id := svc.Current().ID
	deck, err := svc.BeginSlidesPages(id)
	if err != nil {
		t.Fatal(err)
	}
	shades := []int{235, 190, 140}
	for n, width := range []int{1280, 960, 405} {
		if err := svc.PutSlidesPage(n+1, markPageJPEG(t, width, uint8(shades[n])), id, deck); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.FinishSlidesPages(context.Background(), id, deck); err != nil {
		t.Fatal(err)
	}
	command := func(cmd string) any {
		t.Helper()
		label := ""
		if cmd == "share" {
			label = slideShareLabel
		}
		out, err := svc.Slides(context.Background(), cmd, label, id, deck)
		if err != nil {
			t.Fatalf("%s: %v", cmd, err)
		}
		return out
	}
	mark := func(m meeting.SlideMark) {
		t.Helper()
		if out, err := svc.MarkSlide(context.Background(), id, deck, m); err != nil || out != true {
			t.Fatalf("mark: %v %v", out, err)
		}
	}
	stateMark := func() *meeting.SlideMark {
		t.Helper()
		m, _ := command("state").(map[string]any)
		got, _ := m["mark"].(*meeting.SlideMark)
		return got
	}
	evalSession := func(js string) {
		t.Helper()
		j.mu.Lock()
		s := j.now
		j.mu.Unlock()
		var ignored any
		if err := s.eval(js+"; true", &ignored); err != nil {
			t.Fatal(err)
		}
	}
	noRed := func(shade int) func(markSeen) bool {
		return func(m markSeen) bool { return m.N == 0 && shadeNear(m.Shade, shade) }
	}
	framed := func(want meeting.SlideMark, shade int) func(markSeen) bool {
		return func(m markSeen) bool { return m.frames(want) && shadeNear(m.Shade, shade) }
	}

	out := command("share")
	if m, _ := out.(map[string]any); m["reason"] == "page_reset" {
		out = command("share")
	}
	if m, _ := out.(map[string]any); m["ok"] != true {
		t.Fatalf("share: %v", out)
	}
	awaitSeen(t, r, "page 1", noRed(shades[0]))

	box := meeting.SlideMark{Page: 1, Index: 2, X: 0.25, Y: 0.25, W: 0.5, H: 0.25}
	var took []time.Duration
	for i := range 10 {
		want := box
		want.X, want.Y = 0.05+0.04*float64(i), 0.1+0.05*float64(i)
		started := time.Now()
		mark(want)
		got := awaitSeen(t, r, "frame", framed(want, shades[0]))
		took = append(took, time.Since(started))
		t.Logf("mark %d seen at %d,%d-%d,%d thick %d after %v", i, got.L, got.T, got.R, got.B, got.Thick, took[i])
	}
	slices.Sort(took)
	t.Logf("command to second peer: median %v, min %v, max %v", (took[4]+took[5])/2, took[0], took[9])

	command("clear_mark")
	awaitSeen(t, r, "clear", noRed(shades[0]))
	holdSeen(t, r, "after clear", noRed(shades[0]))

	whole := meeting.SlideMark{Page: 1, W: 1, H: 1}
	mark(whole)
	awaitSeen(t, r, "whole picture", framed(whole, shades[0]))
	mark(box)
	awaitSeen(t, r, "replaced", framed(box, shades[0]))

	evalSession("window.__write = WritableStreamDefaultWriter.prototype.write; const probe = new OffscreenCanvas(1, 1).getContext('2d', { willReadFrequently: true }); WritableStreamDefaultWriter.prototype.write = function (f) { probe.drawImage(f, 640, 700, 1, 1, 0, 0, 1, 1); const shade = probe.getImageData(0, 0, 1, 1).data[0]; return Math.abs(shade - 190) < 10 ? Promise.reject(new Error('x')) : window.__write.call(this, f) }")
	answer, _ := command("next").(map[string]any)
	if answer["reason"] != "write_failed" {
		t.Fatalf("turn: %v", answer)
	}
	awaitSeen(t, r, "old page with its mark", framed(box, shades[0]))
	holdSeen(t, r, "after the failed turn", framed(box, shades[0]))
	if got := stateMark(); got == nil || *got != box {
		t.Fatalf("state after the failed turn: %v", got)
	}
	evalSession("WritableStreamDefaultWriter.prototype.write = window.__write")

	var collected bool
	if err := r.other.eval("(() => { "+markScan+"; const v = window.__video; window.__frames = []; const tick = () => { const s = read(v); window.__frames.push([s.shade, s.n]); if (window.__frames.length < 200) v.requestVideoFrameCallback(tick) }; v.requestVideoFrameCallback(tick); return true })()", &collected); err != nil {
		t.Fatal(err)
	}
	if command("next") != true {
		t.Fatal("turn to page 2")
	}
	awaitSeen(t, r, "page 2", noRed(shades[1]))
	holdSeen(t, r, "after the turn", noRed(shades[1]))
	var frames [][2]int
	if err := r.other.eval("window.__frames", &frames); err != nil {
		t.Fatal(err)
	}
	fresh := 0
	for _, f := range frames {
		if shadeNear(f[0], shades[1]) {
			fresh++
			if f[1] != 0 {
				t.Fatalf("the new page carried the old mark: %v", frames)
			}
		}
	}
	t.Logf("turn: %d frames watched, %d of the new page, none with red", len(frames), fresh)
	if fresh == 0 || stateMark() != nil {
		t.Fatalf("fresh %d state %v", fresh, stateMark())
	}

	for _, page := range []int{2, 3} {
		want := box
		want.Page = page
		mark(want)
		awaitSeen(t, r, "narrow page", framed(want, shades[page-1]))
		if page == 2 {
			if command("next") != true {
				t.Fatal("turn to page 3")
			}
		}
	}

	command("stop")
	awaitSeen(t, r, "stop", func(m markSeen) bool { return m.N == 0 && m.Shade < 30 })
	if stateMark() != nil {
		t.Fatal("state mark after stop")
	}
}

func TestSlidesThinMarkKeepsItsInsideAndItsDeck(t *testing.T) {
	_, s, _ := joinedSlides(t, true)
	loaded, err := s.ShowSlide(context.Background(), 1, markPageJPEG(t, 1280, 235), SlideShow{Deck: 4})
	if err != nil || !loaded {
		t.Fatal(loaded, err)
	}
	if ok, reason := shareResult(t, slideShare(t, s, slideShareLabel)); !ok {
		t.Fatalf("share: %q", reason)
	}
	awaitSharing(t, s, true)
	evalOK(t, s, "const keep = new OffscreenCanvas(1280, 720).getContext('2d', { willReadFrequently: true }); window.__keep = keep; const orig = WritableStreamDefaultWriter.prototype.write; WritableStreamDefaultWriter.prototype.write = function (f) { keep.drawImage(f, 0, 0); return orig.call(this, f) }")
	place := func(deck, page int, x, y, w, h float64) any {
		t.Helper()
		label, _ := json.Marshal(map[string]any{"deck": deck, "page": page, "index": 0, "x": x, "y": y, "w": w, "h": h})
		out, err := s.Slides(context.Background(), "mark", string(label))
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	for _, wrong := range [][2]int{{3, 1}, {4, 2}} {
		if out := place(wrong[0], wrong[1], 0.5, 0.5, 0.2, 0.2); out != "page_changed" {
			t.Fatalf("deck %d page %d: %v", wrong[0], wrong[1], out)
		}
	}
	line := func(name, js, want string) {
		t.Helper()
		var got string
		waitFor(t, 5*time.Second, name, func() bool {
			if err := s.eval(js, &got); err != nil {
				t.Fatal(err)
			}
			return got == want
		})
	}
	red := "[...Array(%d).keys()].map(i => { const d = window.__keep.getImageData(%s, %s, 1, 1).data; return d[0] > 150 && d[1] < 110 ? '#' : '.' }).join('')"
	if out := place(4, 1, 0.25, 0.5, 0.5, 0.01); out != true {
		t.Fatal(out)
	}
	line("0.01 high", fmt.Sprintf(red, 9, "640", "359 + i"), ".##...##.")
	if out := place(4, 1, 0.5, 0.25, 0.01, 0.5); out != true {
		t.Fatal(out)
	}
	line("0.01 wide", fmt.Sprintf(red, 15, "639 + i", "360"), ".####.....####.")
}
