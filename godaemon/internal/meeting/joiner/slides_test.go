package joiner

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const slideShareLabel = "分享畫面"

func joinedSlides(t *testing.T, trial bool) (*room, *session, *Joiner) {
	t.Helper()
	r := newRoom(t)
	j, err := New(Config{Dir: filepath.Join(t.TempDir(), "meeting"), SlideTrial: trial})
	if err != nil {
		t.Fatal(err)
	}
	loopback(j)
	j.profile.Share = slideShareLabel
	r.join2(t)
	s, err := j.open(context.Background(), r.link("slides"), testPassword)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Leave)
	waitFor(t, 10*time.Second, "open gates", func() bool {
		return s.SetGates(context.Background(), true, true, s.State().Closings) == nil
	})
	profile, _ := record(t, j.cfg.Dir)
	profiles.Store(s, profile)
	return r, s, j
}

func slideCmd(t *testing.T, s *session, cmd string) any {
	t.Helper()
	out, err := s.Slides(context.Background(), cmd)
	if err != nil {
		t.Fatalf("slides(%s): %v", cmd, err)
	}
	return out
}

func slideState(t *testing.T, s *session) (bool, float64) {
	t.Helper()
	out := slideCmd(t, s, "state")
	m, _ := out.(map[string]any)
	sharing, _ := m["sharing"].(bool)
	slide, _ := m["slide"].(float64)
	return sharing, slide
}

func sampleAt(t *testing.T, r *room, x, y int) []float64 {
	t.Helper()
	var px []float64
	if err := r.other.eval(fmt.Sprintf("__sample(%d,%d)", x, y), &px); err != nil {
		t.Fatal(err)
	}
	return px
}

func near(px []float64, r, g, b float64) bool {
	return len(px) == 3 && px[0] > r-70 && px[0] < r+70 && px[1] > g-70 && px[1] < g+70 && px[2] > b-70 && px[2] < b+70
}

func videoTracks(t *testing.T, r *room) int {
	t.Helper()
	var n int
	if err := r.other.eval("__vtracks.length", &n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSlidesTrialOffStaysDenied(t *testing.T) {
	_, s, _ := joinedSlides(t, false)
	var kind string
	if err := s.eval("typeof __am.slides", &kind); err != nil || kind != "undefined" {
		t.Fatalf("trial off must not install slides: %q %v", kind, err)
	}
	var res string
	if err := s.eval("__tryShare()", &res); err != nil || res != "err:NotAllowedError" {
		t.Fatalf("trial off getDisplayMedia must stay denied: %q %v", res, err)
	}
	var canvases int
	if err := s.eval("document.querySelectorAll('canvas').length", &canvases); err != nil || canvases != 0 {
		t.Fatalf("trial off must not create a canvas: %d %v", canvases, err)
	}
	if _, err := s.Slides(context.Background(), "arm"); err == nil {
		t.Fatal("slides commands must fail with the trial off")
	}
}

func TestSlidesShareFlow(t *testing.T) {
	r, s, _ := joinedSlides(t, true)
	ctx := context.Background()

	var res string
	if err := s.eval("__tryShare()", &res); err != nil || res != "err:NotAllowedError" {
		t.Fatalf("unarmed getDisplayMedia must be denied: %q %v", res, err)
	}
	var wrong any
	if err := s.eval("__am.slides('arm','wrong-token')", &wrong); err != nil || wrong != false {
		t.Fatalf("the page must not arm sharing without the daemon token: %v %v", wrong, err)
	}
	if out := slideCmd(t, s, "arm"); out != true {
		t.Fatalf("arm: %v", out)
	}
	if out := slideCmd(t, s, "share"); out != true {
		t.Fatalf("share button press: %v", out)
	}
	waitFor(t, 20*time.Second, "video track on the other page", func() bool { return videoTracks(t, r) >= 1 })
	waitFor(t, 20*time.Second, "slide 1 visible", func() bool { return near(sampleAt(t, r, 20, 20), 29, 78, 216) })
	if sharing, slide := slideState(t, s); !sharing || slide != 1 {
		t.Fatalf("state after share: sharing=%v slide=%v", sharing, slide)
	}

	var info []map[string]any
	if err := r.other.eval("__trackInfo()", &info); err != nil {
		t.Fatal(err)
	}
	t.Logf("received video trackInfo: %v", info)
	if len(info) == 0 || info[0]["kind"] != "video" {
		t.Fatalf("expected one received video track: %v", info)
	}
	if settings, _ := info[0]["settings"].(map[string]any); settings != nil {
		if settings["width"] != float64(1280) || settings["height"] != float64(720) {
			t.Fatalf("received video settings: %v", settings)
		}
	}

	if err := s.eval("__tryShare()", &res); err != nil || res != "err:NotAllowedError" {
		t.Fatalf("the arm must be consumed by the first share: %q %v", res, err)
	}

	v := talk(t, s)
	v.freq.Store(660)
	waitFor(t, 10*time.Second, "voice must keep flowing while sharing", func() bool {
		return r.heardByOther(660, 300) > 0.05
	})

	var row1, row2 []float64
	if err := r.other.eval("__sampleRow(672)", &row1); err != nil {
		t.Fatal(err)
	}
	time.Sleep(700 * time.Millisecond)
	if err := r.other.eval("__sampleRow(672)", &row2); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(row1) == fmt.Sprint(row2) {
		t.Fatal("the shared canvas looks frozen: frame row unchanged over 700ms")
	}

	if out := slideCmd(t, s, "next"); out != true {
		t.Fatalf("next: %v", out)
	}
	waitFor(t, 10*time.Second, "slide 2 visible", func() bool { return near(sampleAt(t, r, 20, 20), 180, 83, 9) })
	if out := slideCmd(t, s, "previous"); out != true {
		t.Fatalf("previous: %v", out)
	}
	waitFor(t, 10*time.Second, "slide 1 again", func() bool { return near(sampleAt(t, r, 20, 20), 29, 78, 216) })

	var reshared bool
	if err := s.eval("__reshare()", &reshared); err != nil || !reshared {
		t.Fatal(err)
	}
	waitFor(t, 20*time.Second, "renegotiated video track", func() bool { return videoTracks(t, r) >= 2 })

	if err := s.eval("__remoteStop()", nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "slides cleaned up after remote stop", func() bool {
		sharing, _ := slideState(t, s)
		return !sharing
	})

	if out := slideCmd(t, s, "arm"); out != true {
		t.Fatalf("re-arm: %v", out)
	}
	if out := slideCmd(t, s, "share"); out != true {
		t.Fatalf("re-share button press after remote stop: %v", out)
	}
	waitFor(t, 20*time.Second, "video track after re-share", func() bool { return videoTracks(t, r) >= 3 })

	labels := slideCmd(t, s, "buttons")
	joinedLabels, _ := labels.([]any)
	found := false
	for _, l := range joinedLabels {
		if l == slideShareLabel {
			found = true
		}
		if str, _ := l.(string); strings.Contains(strings.ToLower(str), "record") {
			t.Fatalf("recording controls must not be listed: %v", labels)
		}
	}
	if !found {
		t.Fatalf("buttons learning must list the share control: %v", labels)
	}

	if out := slideCmd(t, s, "stop"); out != true {
		t.Fatalf("stop: %v", out)
	}
	waitFor(t, 10*time.Second, "sharing stopped", func() bool {
		sharing, _ := slideState(t, s)
		return !sharing
	})

	_ = ctx
}
