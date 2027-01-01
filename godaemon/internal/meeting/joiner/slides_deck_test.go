package joiner

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/meeting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

var deckColors = []color.RGBA{{220, 30, 30, 255}, {30, 180, 30, 255}, {30, 60, 220, 255}, {230, 220, 30, 255}, {220, 30, 220, 255}}

func deckJPEG(t *testing.T, page int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 320, 180))
	for y := 0; y < 180; y++ {
		for x := 0; x < 320; x++ {
			c := deckColors[page-1]
			if left := 40 + 50*(page-1); x >= left && x < left+30 {
				c = color.RGBA{0, 0, 0, 255}
			}
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func receivedPage(t *testing.T, r *room) int {
	t.Helper()
	var px [][]float64
	js := "(() => { const v = window.__video; if (!v || !v.videoWidth) return null; const c = document.createElement('canvas'); c.width = v.videoWidth; c.height = v.videoHeight; const g = c.getContext('2d'); g.drawImage(v, 0, 0); return [[20,20],[220,360],[420,360],[620,360],[820,360],[1020,360]].map(([x, y]) => Array.from(g.getImageData(x * v.videoWidth / 1280, y * v.videoHeight / 720, 1, 1).data.slice(0, 3))) })()"
	if err := r.other.eval(js, &px); err != nil {
		t.Fatal(err)
	}
	if len(px) != 6 {
		return -1
	}
	var dark []int
	for i := 1; i < 6; i++ {
		if near(px[i], 0, 0, 0) {
			dark = append(dark, i)
		}
	}
	if len(dark) == 5 && near(px[0], 0, 0, 0) {
		return 0
	}
	if len(dark) != 1 {
		return -1
	}
	if c := deckColors[dark[0]-1]; !near(px[0], float64(c.R), float64(c.G), float64(c.B)) {
		return -1
	}
	return dark[0]
}

func awaitPage(t *testing.T, r *room, want int) {
	t.Helper()
	got := -2
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if got = receivedPage(t, r); got == want {
			return
		}
	}
	t.Fatalf("received page %d, want %d", got, want)
}

func holdPage(t *testing.T, r *room, want int) {
	t.Helper()
	for end := time.Now().Add(500 * time.Millisecond); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if got := receivedPage(t, r); got != want {
			t.Fatalf("received page changed to %d, want %d", got, want)
		}
	}
}

func TestSlidesFivePageDeckReachesTheSecondPeer(t *testing.T) {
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
	newestDeck := 0
	upload := func() int {
		deck, err := svc.BeginSlidesPages(id)
		if err != nil {
			t.Fatal(err)
		}
		for n := 1; n <= 5; n++ {
			if err := svc.PutSlidesPage(n, deckJPEG(t, n), id, deck); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := svc.FinishSlidesPages(context.Background(), id, deck); err != nil {
			t.Fatal(err)
		}
		newestDeck = deck
		return deck
	}
	oldDeck := upload()
	slides := func(cmd string, deck ...int) (any, error) {
		label := ""
		if cmd == "share" {
			label = slideShareLabel
		}
		return svc.Slides(context.Background(), cmd, label, id, deck...)
	}
	state := func() map[string]any {
		out, err := slides("state")
		if err != nil {
			t.Fatal(err)
		}
		m, _ := out.(map[string]any)
		return m
	}
	share := func(want int) {
		dropPicture(t, r)
		out, err := slides("share")
		if m, _ := out.(map[string]any); m["reason"] == "page_reset" {
			t.Logf("share answered page_reset, pressing again")
			out, err = slides("share")
		}
		if m, _ := out.(map[string]any); err != nil || m["ok"] != true {
			t.Fatalf("share: %v %v", out, err)
		}
		awaitPage(t, r, want)
	}
	var latencies []time.Duration
	page, unsent := 1, 0
	turn := func(cmd string) {
		t.Helper()
		if cmd == "next" {
			page = min(page+1, 5)
		} else {
			page = max(page-1, 1)
		}
		started := time.Now()
		out, err := slides(cmd)
		if m, _ := out.(map[string]any); err == nil && m["ok"] == true && m["sent"] == false {
			unsent++
		} else if err != nil || out != true {
			t.Fatalf("%s to %d: %v %v", cmd, page, out, err)
		}
		awaitPage(t, r, page)
		latencies = append(latencies, time.Since(started))
		if got := state()["page"]; got != page {
			t.Fatalf("state page %v, want %d", got, page)
		}
	}
	evalSession := func(js string) {
		t.Helper()
		j.mu.Lock()
		s := j.now
		j.mu.Unlock()
		var ignored any
		if err := s.eval(js, &ignored); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(cmd, reason string) {
		t.Helper()
		before := state()["page"]
		out, err := slides(cmd)
		m, _ := out.(map[string]any)
		if err != nil || m["ok"] != false || m["reason"] != reason {
			t.Fatalf("%s: %v %v, want %s", cmd, out, err, reason)
		}
		if after := state()["page"]; after != before {
			t.Fatalf("refused %s moved the page %v -> %v", cmd, before, after)
		}
	}

	share(1)

	for range 4 {
		turn("next")
	}
	out, err := slides("next")
	if err != nil || out != true || state()["page"] != 5 {
		t.Fatalf("past the last page: %v %v", out, err)
	}
	holdPage(t, r, 5)
	for range 4 {
		turn("previous")
	}
	out, err = slides("previous")
	if err != nil || out != true || state()["page"] != 1 {
		t.Fatalf("past the first page: %v %v", out, err)
	}
	holdPage(t, r, 1)

	for _, n := range []int{4, 2, 5, 1} {
		j.mu.Lock()
		s := j.now
		j.mu.Unlock()
		showSlide(t, s, n, deckJPEG(t, n))
		if ok, _ := written(t, s); !ok {
			t.Fatalf("jump to %d not written", n)
		}
		awaitPage(t, r, n)
	}

	burst := []string{"next", "next", "next", "next", "previous", "previous", "previous", "next", "next", "previous"}
	started := time.Now()
	for _, cmd := range burst {
		if out, err := slides(cmd); err != nil || out != true {
			t.Logf("burst %s: %v %v", cmd, out, err)
			if m, _ := out.(map[string]any); err != nil || m["ok"] != true {
				t.FailNow()
			}
			unsent++
		}
	}
	lastAsked := time.Now()
	page = 3
	framedPixel := func() []float64 { return sampleAt(t, r, 640, 579) }
	if out, err := svc.MarkSlide(context.Background(), id, newestDeck, meeting.SlideMark{Page: 3, X: 0.25, Y: 0.8, W: 0.5, H: 0.1}); err != nil || out != true {
		t.Fatalf("mark after the burst: %v %v", out, err)
	}
	waitFor(t, 20*time.Second, "the mark placed after the burst", func() bool { return near(framedPixel(), 229, 32, 43) && receivedPage(t, r) == 3 })
	if out, err := slides("clear_mark"); err != nil || out != true {
		t.Fatalf("clear: %v %v", out, err)
	}
	waitFor(t, 20*time.Second, "the mark gone", func() bool { return !near(framedPixel(), 229, 32, 43) })
	awaitPage(t, r, 3)
	t.Logf("10 sequential turns: calls %v, last received %v after the last answer", lastAsked.Sub(started), time.Since(lastAsked))
	holdPage(t, r, 3)
	done := make(chan string, 10)
	for range 10 {
		go func() {
			out, err := slides("next")
			done <- fmt.Sprint(out, err)
		}()
	}
	for range 10 {
		if got := <-done; got != "true <nil>" {
			t.Logf("concurrent turn: %s", got)
			if !strings.HasPrefix(got, "map[ok:true ") {
				t.Fail()
			}
		}
	}
	page = 5
	awaitPage(t, r, 5)
	holdPage(t, r, 5)

	evalSession("window.__write = WritableStreamDefaultWriter.prototype.write; WritableStreamDefaultWriter.prototype.write = () => Promise.resolve()")
	time.Sleep(700 * time.Millisecond)
	out, err = slides("previous")
	m, _ := out.(map[string]any)
	if err != nil || m["ok"] != true || m["sent"] != false || state()["page"] != 4 {
		t.Fatalf("turn without a frame going out: %v %v", out, err)
	}
	holdPage(t, r, 5)
	evalSession("WritableStreamDefaultWriter.prototype.write = () => Promise.reject(new Error('x'))")
	refused("previous", "restore_failed")
	if state()["screen_unknown"] != true {
		t.Fatalf("state: %v", state())
	}
	target := deckColors[2]
	evalSession(fmt.Sprintf("const probe = new OffscreenCanvas(1, 1).getContext('2d', { willReadFrequently: true }); WritableStreamDefaultWriter.prototype.write = function (f) { probe.drawImage(f, 20, 20, 1, 1, 0, 0, 1, 1); const d = probe.getImageData(0, 0, 1, 1).data; return Math.abs(d[0] - %d) < 40 && Math.abs(d[1] - %d) < 40 && Math.abs(d[2] - %d) < 40 ? Promise.reject(new Error('x')) : window.__write.call(this, f) }", target.R, target.G, target.B))
	refused("previous", "write_failed")
	evalSession("WritableStreamDefaultWriter.prototype.write = window.__write")
	page = 4
	turn("previous")

	newDeck := upload()
	page = 1
	awaitPage(t, r, 1)
	for _, cmd := range []string{"next", "previous", "share"} {
		if _, err := slides(cmd, oldDeck); err != meeting.ErrDeckChanged {
			t.Fatalf("%s from the old deck: %v", cmd, err)
		}
	}
	if _, err := svc.Slides(context.Background(), "next", "", "other", newDeck); err != meeting.ErrChanged {
		t.Fatalf("turn for another meeting: %v", err)
	}
	holdPage(t, r, 1)
	for range 4 {
		turn("next")
	}

	if out, err := slides("stop"); err != nil || out != true {
		t.Fatalf("stop: %v %v", out, err)
	}
	awaitPage(t, r, 0)
	holdPage(t, r, 0)
	refused("previous", "not_sharing")
	refused("next", "not_sharing")
	holdPage(t, r, 0)
	share(1)
	holdPage(t, r, 1)
	page = 1
	turn("next")
	turn("next")

	evalSession("__remoteStop(); true")
	waitFor(t, 15*time.Second, "lost", func() bool { return state()["phase"] == "lost" })
	refused("next", "not_sharing")
	refused("previous", "not_sharing")
	share(3)
	turn("next")

	evalSession("__freshPc()")
	out, err = slides("next")
	if m, _ := out.(map[string]any); err != nil || m["ok"] != true || m["sent"] != false {
		t.Fatalf("turn right after the connection was replaced: %v %v", out, err)
	}

	slices.Sort(latencies)
	t.Logf("turns %d median %v max %v unsent %d", len(latencies), latencies[len(latencies)/2], latencies[len(latencies)-1], unsent)
}
