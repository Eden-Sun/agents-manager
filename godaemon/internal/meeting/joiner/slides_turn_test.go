package joiner

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func written(t *testing.T, s *session) (bool, float64) {
	t.Helper()
	out, err := s.Slides(context.Background(), "written", "1500")
	if err != nil {
		t.Fatal(err)
	}
	m, _ := out.(map[string]any)
	ok, _ := m["written"].(bool)
	n, _ := m["frames"].(float64)
	return ok, n
}

func sentFrames(t *testing.T, s *session) float64 {
	t.Helper()
	ok, n := written(t, s)
	if !ok {
		t.Fatal("page frame not written")
	}
	return n
}

func seen(t *testing.T, r *room, what string, red, green, blue float64) {
	t.Helper()
	waitFor(t, 20*time.Second, what, func() bool { return near(sampleAt(t, r, 20, 20), red, green, blue) })
}

func TestSlidesStopLeavesABlankFrame(t *testing.T) {
	r, s, events := joinedSlidesCapture(t)
	shareBlue(t, s)
	seen(t, r, "blue", 29, 78, 216)
	started := time.Now()
	if out := slideCmd(t, s, "stop"); out != true {
		t.Fatalf("stop: %v", out)
	}
	if d := time.Since(started); d > 2*time.Second {
		t.Fatalf("stop took %v", d)
	}
	seen(t, r, "blank after stop", 0, 0, 0)
	got := slideEventsAfter(t, events, time.Second)
	onlyEvent(t, got, "stopped_by_user")
}

func TestSlidesPageStopWritesNoBlank(t *testing.T) {
	r, s, _ := joinedSlides(t, true)
	shareBlue(t, s)
	seen(t, r, "blue", 29, 78, 216)
	evalOK(t, s, "__remoteStop()")
	time.Sleep(1500 * time.Millisecond)
	if px := sampleAt(t, r, 20, 20); !near(px, 29, 78, 216) {
		t.Fatalf("a stop by the page must not blank: %v", px)
	}
}

func TestSlidesStopNeverWaitsForAStuckOrBrokenWriter(t *testing.T) {
	for name, write := range map[string]string{"stuck": "return new Promise(() => {})", "rejects": "return Promise.reject(new Error('x'))", "throws": "throw new Error('x')"} {
		t.Run(name, func(t *testing.T) {
			_, s, _ := joinedSlides(t, true)
			shareBlue(t, s)
			evalOK(t, s, "WritableStreamDefaultWriter.prototype.write = () => { "+write+" }")
			started := time.Now()
			if out := slideCmd(t, s, "stop"); out != true {
				t.Fatalf("stop: %v", out)
			}
			if d := time.Since(started); d > 2*time.Second {
				t.Fatalf("stop took %v", d)
			}
			var st string
			if err := s.eval("__shareTrack.readyState", &st); err != nil || st != "ended" {
				t.Fatalf("track: %q %v", st, err)
			}
		})
	}
}

func TestSlidesSentCountsOnlyOurSender(t *testing.T) {
	_, s, _ := joinedSlides(t, true)
	shareBlue(t, s)
	waitFor(t, 10*time.Second, "frames of our sender rise", func() bool { return sentFrames(t, s) > 0 })
	evalOK(t, s, "const cv = document.createElement('canvas'); cv.width = 64; cv.height = 64; const g = cv.getContext('2d'); let i = 0; setInterval(() => { g.fillStyle = i++ % 2 ? '#f00' : '#0f0'; g.fillRect(0, 0, 64, 64) }, 50); const st = cv.captureStream(20); pc.addTrack(st.getVideoTracks()[0], st); pc.createOffer().then(async o => { await pc.setLocalDescription(o); post('send?to=other', { offer: { type: o.type, sdp: o.sdp } }) }); WritableStreamDefaultWriter.prototype.write = () => Promise.resolve()")
	time.Sleep(3 * time.Second)
	if n := sentFrames(t, s); n != 0 {
		t.Fatalf("another video sender was counted: %v", n)
	}
}

func TestSlidesTurnAfterAReconnectIsDelivered(t *testing.T) {
	r, s, _ := joinedSlides(t, true)
	shareBlue(t, s)
	var ok bool
	if err := s.eval("__reshare()", &ok); err != nil || !ok {
		t.Fatalf("reshare: %v %v", ok, err)
	}
	showSlide(t, s, 2, slideJPEG(t, slideOrange))
	if ok, _ := written(t, s); !ok {
		t.Fatal("turn after reconnect not written")
	}
	waitFor(t, 20*time.Second, "orange after reconnect", func() bool { return videoTracks(t, r) >= 1 && near(sampleAt(t, r, 20, 20), 180, 83, 9) })
}

func TestSlidesTurnDuringSpeech(t *testing.T) {
	r, s, _ := joinedSlides(t, true)
	shareBlue(t, s)
	seen(t, r, "blue", 29, 78, 216)
	if err := s.SetGates(context.Background(), true, true, s.State().Closings); err != nil {
		t.Fatal(err)
	}
	talk(t, s).freq.Store(660)
	waitFor(t, 10*time.Second, "speech", func() bool { return r.heardByOther(660, 300) > 0.2 })
	showSlide(t, s, 2, slideJPEG(t, slideOrange))
	if ok, _ := written(t, s); !ok {
		t.Fatal("turn while speaking not written")
	}
	seen(t, r, "orange while speaking", 180, 83, 9)
	waitFor(t, 10*time.Second, "still speaking", func() bool { return r.heardByOther(660, 300) > 0.2 })
}

func TestSlidesTurnWaitsForTheRunningWriteThenWritesItsOwn(t *testing.T) {
	_, s, _ := joinedSlides(t, true)
	shareBlue(t, s)
	evalOK(t, s, "window.__w = []; const orig = WritableStreamDefaultWriter.prototype.write; let slow = true; WritableStreamDefaultWriter.prototype.write = function (f) { const i = window.__w.push('start') ; const first = slow; slow = false; const p = orig.call(this, f); return first ? p.then(() => new Promise(r => setTimeout(() => { window.__w.push('slow done'); r() }, 500))) : p }")
	time.Sleep(250 * time.Millisecond)
	showSlide(t, s, 2, slideJPEG(t, slideOrange))
	if ok, _ := written(t, s); !ok {
		t.Fatal("not written")
	}
	var seq string
	if err := s.eval("window.__w.join(',')", &seq); err != nil || !strings.HasPrefix(seq, "start,slow done,start") {
		t.Fatalf("writes: %q %v", seq, err)
	}
}

func TestSlidesWriteThatNeverResolvesIsRefusedInTime(t *testing.T) {
	_, s, _ := joinedSlides(t, true)
	shareBlue(t, s)
	evalOK(t, s, "WritableStreamDefaultWriter.prototype.write = () => new Promise(() => {})")
	time.Sleep(300 * time.Millisecond)
	showSlide(t, s, 2, slideJPEG(t, slideOrange))
	started := time.Now()
	if ok, _ := written(t, s); ok {
		t.Fatal("a stuck write was reported as written")
	}
	if d := time.Since(started); d > 1500*time.Millisecond {
		t.Fatalf("took %v", d)
	}
}

func TestSlidesInvalidatedPageIsNeverWritten(t *testing.T) {
	r, s, _ := joinedSlides(t, true)
	shareBlue(t, s)
	seen(t, r, "blue", 29, 78, 216)
	payload, _ := json.Marshal(map[string]any{"n": 2, "b64": base64.StdEncoding.EncodeToString(slideJPEG(t, slideOrange))})
	token, _ := json.Marshal(s.j.profile.SlidesToken)
	label, _ := json.Marshal(string(payload))
	var loaded bool
	js := fmt.Sprintf("(() => { const p = __am.slides('page', %s, %s); __am.slides('invalidate', %s, ''); return p })()", token, label, token)
	if err := s.eval(js, &loaded); err != nil || loaded {
		t.Fatalf("late decode: loaded=%v err=%v", loaded, err)
	}
	evalOK(t, s, "window.__writes = 0; const orig = WritableStreamDefaultWriter.prototype.write; WritableStreamDefaultWriter.prototype.write = function (f) { window.__writes++; return orig.call(this, f) }")
	time.Sleep(800 * time.Millisecond)
	if n := evalCount(t, s, "window.__writes"); n != 0 {
		t.Fatalf("writes while invalidated: %d", n)
	}
	if ok, _ := written(t, s); ok {
		t.Fatal("an invalidated page was written")
	}
	showSlide(t, s, 1, slideJPEG(t, slideBlue))
	if ok, _ := written(t, s); !ok {
		t.Fatal("the restored page was not written")
	}
}
