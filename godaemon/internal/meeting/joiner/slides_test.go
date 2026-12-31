package joiner

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const slideShareLabel = "分享畫面"

func joinedSlides(t *testing.T, trial bool) (*room, *session, *Joiner) {
	t.Helper()
	r := newRoom(t)
	j, err := New(Config{Dir: filepath.Join(t.TempDir(), "meeting"), Slides: trial})
	if err != nil {
		t.Fatal(err)
	}
	loopback(j)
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
	out, err := s.Slides(context.Background(), cmd, "")
	if err != nil {
		t.Fatalf("slides(%s): %v", cmd, err)
	}
	return out
}

func evalCount(t *testing.T, s *session, expr string) int {
	t.Helper()
	var n int
	if err := s.eval(expr, &n); err != nil {
		t.Fatal(err)
	}
	return n
}

func slideShare(t *testing.T, s *session, label string) any {
	t.Helper()
	out, err := s.Slides(context.Background(), "share", label)
	if err != nil {
		t.Fatalf("slides(share): %v", err)
	}
	return out
}

func shareResult(t *testing.T, out any) (bool, string) {
	t.Helper()
	m, _ := out.(map[string]any)
	ok, _ := m["ok"].(bool)
	reason, _ := m["reason"].(string)
	return ok, reason
}

func slideJPEG(t *testing.T, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 320, 180))
	for y := 0; y < 180; y++ {
		for x := 0; x < 320; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func showSlide(t *testing.T, s *session, page int, jpeg []byte) {
	t.Helper()
	loaded, err := s.ShowSlide(context.Background(), page, jpeg)
	if err != nil || !loaded {
		t.Fatalf("show slide %d: loaded=%v err=%v", page, loaded, err)
	}
}

var (
	slideBlue   = color.RGBA{29, 78, 216, 255}
	slideOrange = color.RGBA{180, 83, 9, 255}
)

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

func dropPicture(t *testing.T, r *room) {
	t.Helper()
	var dropped bool
	if err := r.other.eval("window.__video = null, true", &dropped); err != nil || !dropped {
		t.Fatalf("drop the old picture: %v %v", dropped, err)
	}
}

func freshPeer(t *testing.T, r *room) {
	t.Helper()
	dropPicture(t, r)
	var replaced bool
	if err := r.other.eval("(() => { const n = new RTCPeerConnection(); n.ontrack = pc.ontrack; n.onicecandidate = pc.onicecandidate; pc.close(); pc = n; return true })()", &replaced); err != nil || !replaced {
		t.Fatalf("fresh second peer: %v %v", replaced, err)
	}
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
	if _, err := s.Slides(context.Background(), "state", ""); err == nil {
		t.Fatal("slides commands must fail with the trial off")
	}
}

func TestSlidesShareFlow(t *testing.T) {
	r, s, _ := joinedSlides(t, true)

	var res string
	if err := s.eval("__tryShare()", &res); err != nil || res != "err:NotAllowedError" {
		t.Fatalf("unarmed getDisplayMedia must be denied: %q %v", res, err)
	}
	var wrong any
	if err := s.eval("__am.slides('state','wrong-token')", &wrong); err != nil || wrong != false {
		t.Fatalf("the page must not answer slides without the daemon token: %v %v", wrong, err)
	}
	v := talk(t, s)
	v.freq.Store(660)
	waitFor(t, 10*time.Second, "voice before sharing", func() bool {
		return r.heardByOther(660, 300) > 0.15
	})

	labels := slideCmd(t, s, "buttons")
	if joinedLabels, _ := labels.([]any); len(joinedLabels) != 0 {
		t.Fatalf("buttons must always be empty now: %v", labels)
	}

	if ok, reason := shareResult(t, slideShare(t, s, slideShareLabel)); !ok {
		t.Fatalf("share button press by label: reason=%q", reason)
	}
	showSlide(t, s, 1, slideJPEG(t, slideBlue))
	var recPressed string
	if err := s.eval("window.__recPressed || 'none'", &recPressed); err != nil || recPressed != "none" {
		t.Fatalf("a recording lookalike was pressed: %q %v", recPressed, err)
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

	waitFor(t, 10*time.Second, "voice must keep flowing while sharing", func() bool {
		return r.heardByOther(660, 300) > 0.15
	})

	var before int
	if err := r.other.eval("__frames()", &before); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "new frames of the same page", func() bool {
		var now int
		return r.other.eval("__frames()", &now) == nil && now >= before+3
	})

	showSlide(t, s, 2, slideJPEG(t, slideOrange))
	waitFor(t, 10*time.Second, "slide 2 visible", func() bool { return near(sampleAt(t, r, 20, 20), 180, 83, 9) })
	if _, slide := slideState(t, s); slide != 2 {
		t.Fatalf("state after page 2: slide=%v", slide)
	}
	waitFor(t, 10*time.Second, "voice must keep flowing while turning pages", func() bool {
		return r.heardByOther(660, 300) > 0.15
	})
	showSlide(t, s, 1, slideJPEG(t, slideBlue))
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
	waitFor(t, 10*time.Second, "share button unpressed", func() bool {
		var v string
		return s.eval("$('share').getAttribute('aria-pressed')", &v) == nil && v == "false"
	})

	if ok, reason := shareResult(t, slideShare(t, s, slideShareLabel)); !ok {
		t.Fatalf("re-share by label after remote stop: reason=%q", reason)
	}
	waitFor(t, 20*time.Second, "video track after re-share", func() bool { return videoTracks(t, r) >= 3 })

	if out := slideCmd(t, s, "stop"); out != true {
		t.Fatalf("stop: %v", out)
	}
	waitFor(t, 10*time.Second, "sharing stopped", func() bool {
		sharing, _ := slideState(t, s)
		return !sharing
	})

}

func TestSlidesPressArmClearedByStop(t *testing.T) {
	_, s, _ := joinedSlides(t, true)
	var res string
	if err := s.eval("(() => { const b = document.createElement('button'); b.type = 'button'; b.textContent = '分享選單'; b.onclick = () => {}; document.body.appendChild(b); return 'added' })()", &res); err != nil {
		t.Fatal(err)
	}
	if ok, reason := shareResult(t, slideShare(t, s, "分享選單")); !ok {
		t.Fatalf("menu press must succeed: reason=%q", reason)
	}
	if out := slideCmd(t, s, "stop"); out != true {
		t.Fatalf("stop: %v", out)
	}
	if err := s.eval("__tryShare()", &res); err != nil || res != "err:NotAllowedError" {
		t.Fatalf("a stopped press arm must not share: %q %v", res, err)
	}
}

func TestSlidesAudioAskAndDoubleCall(t *testing.T) {
	_, s, _ := joinedSlides(t, true)
	var res string
	if err := s.eval("$('share').onclick = () => { window.__clicks = (window.__clicks || 0) + 1 }; 'armed'", &res); err != nil {
		t.Fatal(err)
	}
	if ok, reason := shareResult(t, slideShare(t, s, slideShareLabel)); !ok {
		t.Fatalf("pinned press must succeed: reason=%q", reason)
	}
	if err := s.eval("__tryShareAudio()", &res); err != nil || res != "ok:1:0" {
		t.Fatalf("asking for audio must still yield no audio track: %q %v", res, err)
	}
	out := slideShare(t, s, slideShareLabel)
	m, _ := out.(map[string]any)
	if m["already"] != true {
		t.Fatalf("second press while granted-not-ended must return already: %v", out)
	}
	if err := s.eval("__tryShare()", &res); err != nil || res != "err:NotAllowedError" {
		t.Fatalf("already must not arm a screen request: %q %v", res, err)
	}
	if stopped := slideCmd(t, s, "stop"); stopped != true {
		t.Fatalf("stop cmd: %v", stopped)
	}
	if ok, reason := shareResult(t, slideShare(t, s, slideShareLabel)); !ok {
		t.Fatalf("press after stop must succeed: reason=%q", reason)
	}
	if err := s.eval("Promise.allSettled([navigator.mediaDevices.getDisplayMedia({ video: true }), navigator.mediaDevices.getDisplayMedia({ video: true })]).then(rs => rs.map(r => r.status + ':' + (r.status === 'fulfilled' ? r.value.getVideoTracks().length + '/' + r.value.getAudioTracks().length : r.reason.name)).join(' '))", &res); err != nil {
		t.Fatal(err)
	}
	ok, denied := 0, 0
	for _, part := range strings.Fields(res) {
		switch part {
		case "fulfilled:1/0":
			ok++
		case "rejected:NotAllowedError":
			denied++
		}
	}
	if ok != 1 || denied != 1 {
		t.Fatalf("two calls in one press window must give exactly one share: %q", res)
	}
}

func TestSlidesCameraDeniedWhileSharing(t *testing.T) {
	r, s, _ := joinedSlides(t, true)
	if ok, reason := shareResult(t, slideShare(t, s, slideShareLabel)); !ok {
		t.Fatalf("share: %q", reason)
	}
	waitFor(t, 20*time.Second, "video track on the other page", func() bool { return videoTracks(t, r) >= 1 })
	var res string
	if err := s.eval("__tryCam()", &res); err != nil || res != "err:NotAllowedError" {
		t.Fatalf("getUserMedia video must stay denied while sharing: %q %v", res, err)
	}
}

func TestSlidesDropWhileSharing(t *testing.T) {
	r, s, _ := joinedSlides(t, true)
	if ok, reason := shareResult(t, slideShare(t, s, slideShareLabel)); !ok {
		t.Fatalf("share: %q", reason)
	}
	waitFor(t, 20*time.Second, "video track on the other page", func() bool { return videoTracks(t, r) >= 1 })
	if err := s.eval("__am.drop()", nil); err != nil {
		t.Fatalf("drop while sharing must not throw: %v", err)
	}
	waitFor(t, 10*time.Second, "track ended after drop", func() bool {
		var st string
		return s.eval("__shareTrack.readyState", &st) == nil && st == "ended"
	})
	if sharing, _ := slideState(t, s); sharing {
		t.Fatal("sharing must be off after drop")
	}
}

func TestSlidesQuitWhileSharing(t *testing.T) {
	r, s, _ := joinedSlides(t, true)
	if ok, reason := shareResult(t, slideShare(t, s, slideShareLabel)); !ok {
		t.Fatalf("share: %q", reason)
	}
	waitFor(t, 20*time.Second, "video track on the other page", func() bool { return videoTracks(t, r) >= 1 })
	if err := s.eval("__am.quit()", nil); err != nil {
		t.Fatalf("quit (goodbye path) while sharing must not throw: %v", err)
	}
	if err := s.eval("__am.drop()", nil); err != nil {
		t.Fatalf("drop after quit must not throw: %v", err)
	}
	var st string
	if err := s.eval("__shareTrack.readyState", &st); err != nil || st != "ended" {
		t.Fatalf("track must end on the goodbye path: %q %v", st, err)
	}
}

func TestSlidesFreshPcReconnect(t *testing.T) {
	r, s, _ := joinedSlides(t, true)
	if ok, reason := shareResult(t, slideShare(t, s, slideShareLabel)); !ok {
		t.Fatalf("share: %q", reason)
	}
	waitFor(t, 20*time.Second, "first video track", func() bool { return videoTracks(t, r) >= 1 })
	showSlide(t, s, 1, slideJPEG(t, slideBlue))
	waitFor(t, 20*time.Second, "slide 1 before the reconnect", func() bool { return near(sampleAt(t, r, 20, 20), 29, 78, 216) })
	freshPeer(t, r)
	var fresh bool
	if err := s.eval("__freshPc()", &fresh); err != nil || !fresh {
		t.Fatalf("fresh pc: %v %v", fresh, err)
	}
	var ignored any
	if err := s.eval("__shareTrack.stop(); true", &ignored); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "loss confirmed", func() bool { return slideEnded(t, s) == "stopped_by_page" })
	waitFor(t, 10*time.Second, "share button unpressed", func() bool {
		var v string
		return s.eval("$('share').getAttribute('aria-pressed')", &v) == nil && v == "false"
	})
	if ok, reason := shareResult(t, slideShare(t, s, slideShareLabel)); !ok {
		t.Fatalf("share on fresh pc: %q", reason)
	}
	waitFor(t, 20*time.Second, "fresh pc connected", func() bool {
		var st string
		return s.eval("pc.connectionState", &st) == nil && st == "connected"
	})
	waitFor(t, 10*time.Second, "slide 1 on fresh pc", func() bool { return near(sampleAt(t, r, 20, 20), 29, 78, 216) })
}

func TestSlidesNoExtraTarget(t *testing.T) {
	_, s, _ := joinedSlides(t, true)
	if ok, reason := shareResult(t, slideShare(t, s, slideShareLabel)); !ok {
		t.Fatalf("share: %q", reason)
	}
	var created struct {
		TargetID string `json:"targetId"`
	}
	if err := s.page.call(context.Background(), "", "Target.createTarget", map[string]any{"url": "about:blank"}, &created); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, "extra target closed", func() bool {
		var targets struct {
			TargetInfos []struct {
				Type string `json:"type"`
			} `json:"targetInfos"`
		}
		if err := s.page.call(context.Background(), "", "Target.getTargets", nil, &targets); err != nil {
			return false
		}
		n := 0
		for _, ti := range targets.TargetInfos {
			if ti.Type == "page" {
				n++
			}
		}
		return n == 1
	})
}

func TestSlidesRecordingLabelNotPressable(t *testing.T) {
	_, s, _ := joinedSlides(t, true)
	var res string
	if err := s.eval("document.getElementById('share').hidden = true; 'hidden'", &res); err != nil {
		t.Fatal(err)
	}
	ok, reason := shareResult(t, slideShare(t, s, slideShareLabel))
	if ok || reason != "not_found" {
		t.Fatalf("recording lookalikes must not be pressable by label: ok=%v reason=%q", ok, reason)
	}
	if err := s.eval("window.__recPressed || 'none'", &res); err != nil || res != "none" {
		t.Fatalf("a recording lookalike was pressed: %q %v", res, err)
	}
}

func TestSlidesRefusedPressDoesNotArm(t *testing.T) {
	_, s, _ := joinedSlides(t, true)
	var res string
	if err := s.eval("$('share').disabled = true; 'off'", &res); err != nil {
		t.Fatal(err)
	}
	ok, reason := shareResult(t, slideShare(t, s, slideShareLabel))
	if ok || reason != "disabled" {
		t.Fatalf("refused press: ok=%v reason=%q", ok, reason)
	}
	if err := s.eval("__tryShare()", &res); err != nil || res != "err:NotAllowedError" {
		t.Fatalf("a refused press must not arm sharing: %q %v", res, err)
	}
	if err := s.eval("$('share').disabled = false; $('share').onclick = () => { window.__clicks = (window.__clicks || 0) + 1 }; 'on'", &res); err != nil {
		t.Fatal(err)
	}
	if ok, reason := shareResult(t, slideShare(t, s, slideShareLabel)); !ok {
		t.Fatalf("pinned press must succeed: reason=%q", reason)
	}
	shareResult(t, slideShare(t, s, "不存在的按鈕"))
	if err := s.eval("__tryShare()", &res); err != nil || res != "ok:1:0" {
		t.Fatalf("a refused press must not consume the press window: %q %v", res, err)
	}
	if err := s.eval("__tryShare()", &res); err != nil || res != "err:NotAllowedError" {
		t.Fatalf("the press window must be one-shot: %q %v", res, err)
	}
}

func TestSlidesShareWithoutLabel(t *testing.T) {
	r, s, _ := joinedSlides(t, true)
	var res string
	if err := s.eval("document.getElementById('sharetitle').hidden = false; 'shown'", &res); err != nil {
		t.Fatal(err)
	}
	out := slideCmd(t, s, "share")
	m, _ := out.(map[string]any)
	if m["ok"] != true {
		t.Fatalf("an unlabelled share must press the pinned control: %v", out)
	}
	if n := evalCount(t, s, "window.__clicks || 0"); n != 1 {
		t.Fatalf("pinned control must be clicked exactly once: %d", n)
	}
	waitFor(t, 20*time.Second, "video track after pinned press", func() bool { return videoTracks(t, r) >= 1 })
}

func TestSlidesLateAskKeepsFirstPage(t *testing.T) {
	r, s, _ := joinedSlides(t, true)
	var res string
	if err := s.eval("$('share').onclick = () => { setTimeout(() => { window.__share().catch(() => {}) }, 1500) }; 'delayed'", &res); err != nil {
		t.Fatal(err)
	}
	showSlide(t, s, 1, slideJPEG(t, slideBlue))
	if ok, reason := shareResult(t, slideShare(t, s, slideShareLabel)); !ok {
		t.Fatalf("late share press: reason=%q", reason)
	}
	waitFor(t, 20*time.Second, "video track from late ask", func() bool { return videoTracks(t, r) >= 1 })
	waitFor(t, 10*time.Second, "first page kept after late ask", func() bool { return near(sampleAt(t, r, 20, 20), 29, 78, 216) })
}

func TestSlidesStopFiresEnded(t *testing.T) {
	r, s, _ := joinedSlides(t, true)
	if ok, reason := shareResult(t, slideShare(t, s, slideShareLabel)); !ok {
		t.Fatalf("share: %q", reason)
	}
	showSlide(t, s, 1, slideJPEG(t, slideBlue))
	waitFor(t, 20*time.Second, "video track on the other page", func() bool { return videoTracks(t, r) >= 1 })
	if out := slideCmd(t, s, "stop"); out != true {
		t.Fatalf("stop: %v", out)
	}
	waitFor(t, 10*time.Second, "ended fired and sender removed", func() bool {
		var done bool
		return s.eval("window.__endedFired === true && !window.__shareSender", &done) == nil && done
	})
	if ok, reason := shareResult(t, slideShare(t, s, slideShareLabel)); !ok {
		t.Fatalf("second share after stop: %q", reason)
	}
	waitFor(t, 20*time.Second, "second video track after stop", func() bool { return videoTracks(t, r) >= 2 })
}

func TestSlidesExcludedCandidatesNeverPress(t *testing.T) {
	_, s, _ := joinedSlides(t, true)
	var res string
	if err := s.eval("document.getElementById('share').hidden = true; for (const id of ['sharefs', 'sharelink', 'sharestop']) document.getElementById(id).hidden = false; 'shown'", &res); err != nil {
		t.Fatal(err)
	}
	out := slideCmd(t, s, "share")
	m, _ := out.(map[string]any)
	if m["ok"] != false || m["reason"] != "not_found" {
		t.Fatalf("excluded-only candidates must not auto-press: %v", out)
	}
	if ok, reason := shareResult(t, slideShare(t, s, "停止分享")); ok || reason != "not_found" {
		t.Fatalf("pressing an excluded label must refuse: ok=%v reason=%q", ok, reason)
	}
	if sharing, _ := slideState(t, s); sharing {
		t.Fatal("nothing may be sharing after excluded presses")
	}
	if err := s.eval("__tryShare()", &res); err != nil || res != "err:NotAllowedError" {
		t.Fatalf("excluded presses must not arm sharing: %q %v", res, err)
	}
}

func slideEnded(t *testing.T, s *session) string {
	t.Helper()
	out := slideCmd(t, s, "state")
	m, _ := out.(map[string]any)
	ended, _ := m["ended"].(string)
	return ended
}

func awaitSharing(t *testing.T, s *session, want bool) {
	t.Helper()
	waitFor(t, 15*time.Second, "sharing state", func() bool {
		sharing, _ := slideState(t, s)
		return sharing == want
	})
}

func shareBlue(t *testing.T, s *session) {
	t.Helper()
	showSlide(t, s, 1, slideJPEG(t, slideBlue))
	if ok, reason := shareResult(t, slideShare(t, s, slideShareLabel)); !ok {
		t.Fatalf("share: reason=%q", reason)
	}
	awaitSharing(t, s, true)
}

func TestSlidesCloneKeepsSharing(t *testing.T) {
	_, s, _ := joinedSlides(t, true)
	shareBlue(t, s)
	var cloned bool
	if err := s.eval("__shareClone()", &cloned); err != nil || !cloned {
		t.Fatalf("clone replace: %v %v", cloned, err)
	}
	awaitSharing(t, s, true)
	var cloneState string
	if err := s.eval("__cloneTrack.readyState", &cloneState); err != nil || cloneState != "live" {
		t.Fatalf("clone must be live: %q %v", cloneState, err)
	}
	out := slideCmd(t, s, "stop")
	if out != true {
		t.Fatalf("stop cmd: %v", out)
	}
	waitFor(t, 10*time.Second, "clone stopped by stop cmd", func() bool {
		var st string
		if err := s.eval("__cloneTrack.readyState", &st); err != nil {
			t.Fatal(err)
		}
		return st == "ended"
	})
	awaitSharing(t, s, false)
}

func TestSlidesCloneOnlyStopEndsFrames(t *testing.T) {
	r, s, _ := joinedSlides(t, true)
	shareBlue(t, s)
	var cloned bool
	if err := s.eval("__shareClone()", &cloned); err != nil || !cloned {
		t.Fatalf("clone replace: %v %v", cloned, err)
	}
	awaitSharing(t, s, true)
	out := slideCmd(t, s, "stop")
	if out != true {
		t.Fatalf("stop cmd: %v", out)
	}
	waitFor(t, 10*time.Second, "clone ended", func() bool {
		var st string
		if err := s.eval("__cloneTrack.readyState", &st); err != nil {
			t.Fatal(err)
		}
		return st == "ended"
	})
	before := framesDecoded(t, r)
	time.Sleep(1500 * time.Millisecond)
	after := framesDecoded(t, r)
	if after-before > 15 {
		t.Fatalf("frames must stop after stop ends the clone: before=%d after=%d", before, after)
	}
}

func TestSlidesPageStopEndsAndReshare(t *testing.T) {
	r, s, _ := joinedSlides(t, true)
	shareBlue(t, s)
	waitFor(t, 20*time.Second, "blue visible", func() bool { return near(sampleAt(t, r, 20, 20), 29, 78, 216) })
	showSlide(t, s, 2, slideJPEG(t, slideOrange))
	waitFor(t, 20*time.Second, "orange page 2 visible", func() bool { return near(sampleAt(t, r, 20, 20), 180, 83, 9) })
	var ignored any
	if err := s.eval("__remoteStop(); true", &ignored); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 15*time.Second, "page stop ends sharing", func() bool {
		sharing, _ := slideState(t, s)
		return !sharing && slideEnded(t, s) == "stopped_by_page"
	})
	waitFor(t, 10*time.Second, "share button unpressed", func() bool {
		var v string
		return s.eval("$('share').getAttribute('aria-pressed')", &v) == nil && v == "false"
	})
	if ok, reason := shareResult(t, slideShare(t, s, slideShareLabel)); !ok {
		t.Fatalf("reshare after page stop: reason=%q", reason)
	}
	awaitSharing(t, s, true)
	if _, slide := slideState(t, s); slide != 2 {
		t.Fatalf("re-share after page-caused loss must stay on page 2, got %v", slide)
	}
	waitFor(t, 20*time.Second, "orange after reshare", func() bool { return near(sampleAt(t, r, 20, 20), 180, 83, 9) })
}

func TestSlidesToggleSecondPressKeepsShare(t *testing.T) {
	r, s, _ := joinedSlides(t, true)
	showSlide(t, s, 1, slideJPEG(t, slideBlue))
	errs := make(chan error, 5)
	for range 5 {
		go func() {
			_, err := s.Slides(context.Background(), "share", "")
			errs <- err
		}()
	}
	for range 5 {
		if err := <-errs; err != nil {
			t.Fatalf("parallel share: %v", err)
		}
	}
	out := slideShare(t, s, slideShareLabel)
	m, _ := out.(map[string]any)
	if m["already"] != true {
		t.Fatalf("late label press while live must return already: %v", out)
	}
	var clicks int
	if err := s.eval("window.__clicks || 0", &clicks); err != nil {
		t.Fatal(err)
	}
	if clicks != 1 {
		t.Fatalf("toggle page must be clicked exactly once, got %d", clicks)
	}
	awaitSharing(t, s, true)
	waitFor(t, 20*time.Second, "blue visible", func() bool { return near(sampleAt(t, r, 20, 20), 29, 78, 216) })
	var trackState string
	if err := s.eval("__shareTrack.readyState", &trackState); err != nil || trackState != "live" {
		t.Fatalf("track must stay live after repeated presses: %q %v", trackState, err)
	}
}

func TestSlidesReplaceEndsSharing(t *testing.T) {
	_, s, _ := joinedSlides(t, true)
	shareBlue(t, s)
	time.Sleep(700 * time.Millisecond)
	var replaced bool
	if err := s.eval("__shareReplaceOther()", &replaced); err != nil || !replaced {
		t.Fatalf("replace track: %v %v", replaced, err)
	}
	waitFor(t, 15*time.Second, "replaced ends sharing", func() bool {
		sharing, _ := slideState(t, s)
		return !sharing && slideEnded(t, s) == "replaced"
	})
}

func framesDecoded(t *testing.T, r *room) int {
	t.Helper()
	var n int
	if err := r.other.eval("__framesDecoded()", &n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSlidesPresentationKeepsFrames(t *testing.T) {
	r, s, _ := joinedSlides(t, true)
	shareBlue(t, s)
	waitFor(t, 20*time.Second, "blue visible", func() bool { return near(sampleAt(t, r, 20, 20), 29, 78, 216) })
	before := framesDecoded(t, r)
	for range 3 {
		var ignored any
		if err := s.eval("window.__pres = !window.__pres", &ignored); err != nil {
			t.Fatal(err)
		}
		slideCmd(t, s, "state")
		time.Sleep(1200 * time.Millisecond)
	}
	after := framesDecoded(t, r)
	if after <= before {
		t.Fatalf("frames must keep rising while presentation flags toggle: before=%d after=%d", before, after)
	}
	if sharing, _ := slideState(t, s); !sharing {
		t.Fatal("share must survive presentation toggling")
	}
}

func TestSlidesStillPageLong(t *testing.T) {
	if os.Getenv("AGM_MEETING_MEASURE") != "slides-long" {
		t.Skip("set AGM_MEETING_MEASURE=slides-long to run the 10-minute still-page measurement")
	}
	r, s, _ := joinedSlides(t, true)
	shareBlue(t, s)
	waitFor(t, 20*time.Second, "blue visible", func() bool { return near(sampleAt(t, r, 20, 20), 29, 78, 216) })
	prev := framesDecoded(t, r)
	first := prev
	t.Logf("still-page minute 0 framesDecoded=%d", prev)
	for minute := 1; minute <= 10; minute++ {
		time.Sleep(time.Minute)
		cur := framesDecoded(t, r)
		t.Logf("still-page minute %d framesDecoded=%d delta=%d", minute, cur, cur-prev)
		if cur < prev {
			t.Fatalf("framesDecoded went backwards at minute %d: %d -> %d", minute, prev, cur)
		}
		prev = cur
	}
	if prev <= first {
		t.Fatalf("still page must keep sending frames for 10 minutes: first=%d last=%d", first, prev)
	}
	if sharing, _ := slideState(t, s); !sharing {
		t.Fatal("still page share must still be live after 10 minutes")
	}
}

func joinedSlidesCapture(t *testing.T) (*room, *session, chan string) {
	t.Helper()
	r := newRoom(t)
	events := make(chan string, 512)
	j, err := New(Config{Dir: filepath.Join(t.TempDir(), "meeting"), Slides: true, SlidesEvent: func(p string) {
		select {
		case events <- p:
		default:
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	loopback(j)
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
	return r, s, events
}

func drainSlideEvents(events chan string, wait time.Duration) []string {
	time.Sleep(wait)
	var out []string
	for {
		select {
		case e := <-events:
			out = append(out, e)
		default:
			return out
		}
	}
}

func hasSlideEvent(list []string, code string) bool {
	for _, e := range list {
		if strings.Contains(e, `"code":"`+code+`"`) {
			return true
		}
	}
	return false
}

func TestSlidesLeaveNeverLogsStoppedByPage(t *testing.T) {
	_, s, events := joinedSlidesCapture(t)
	shareBlue(t, s)
	s.Leave()
	got := drainSlideEvents(events, 2*time.Second)
	if hasSlideEvent(got, "stopped_by_page") {
		t.Fatalf("leave while sharing must never log stopped_by_page: %v", got)
	}
}

func TestSlidesRemoteStopNotEndedOther(t *testing.T) {
	_, s, events := joinedSlidesCapture(t)
	shareBlue(t, s)
	var ignored any
	if err := s.eval("__remoteStop(); true", &ignored); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 15*time.Second, "stopped_by_page", func() bool { return slideEnded(t, s) == "stopped_by_page" })
	got := drainSlideEvents(events, 1*time.Second)
	if !hasSlideEvent(got, "stopped_by_page") {
		t.Fatalf("page stop must log stopped_by_page: %v", got)
	}
	if hasSlideEvent(got, "ended_other") {
		t.Fatalf("stopped_by_page must not be followed by ended_other: %v", got)
	}
}

func TestSlidesCloneStoppedWhileMainLive(t *testing.T) {
	_, s, events := joinedSlidesCapture(t)
	shareBlue(t, s)
	var made bool
	if err := s.eval("__makeClone()", &made); err != nil || !made {
		t.Fatalf("make clone: %v %v", made, err)
	}
	var ignored any
	if err := s.eval("__cloneTrack.stop(); true", &ignored); err != nil {
		t.Fatal(err)
	}
	got := drainSlideEvents(events, 1*time.Second)
	if !hasSlideEvent(got, "clone_stopped") {
		t.Fatalf("stopping one clone while the main track is sent must log clone_stopped: %v", got)
	}
	if hasSlideEvent(got, "stopped_by_page") {
		t.Fatalf("clone stop must not log stopped_by_page: %v", got)
	}
	if sharing, _ := slideState(t, s); !sharing {
		t.Fatal("share must continue after a clone stops")
	}
	if ended := slideEnded(t, s); ended != "" {
		t.Fatalf("clone stop must not mark the share ended, got %q", ended)
	}
}

func TestSlidesDetachReattachClearsEnded(t *testing.T) {
	_, s, _ := joinedSlidesCapture(t)
	shareBlue(t, s)
	time.Sleep(700 * time.Millisecond)
	var ignored any
	if err := s.eval("__shareSender.replaceTrack(null); true", &ignored); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 15*time.Second, "detached", func() bool { return slideEnded(t, s) == "detached" })
	var reshared bool
	if err := s.eval("__reshare()", &reshared); err != nil || !reshared {
		t.Fatalf("reshare: %v %v", reshared, err)
	}
	waitFor(t, 15*time.Second, "sharing again with ended cleared", func() bool {
		sharing, _ := slideState(t, s)
		return sharing && slideEnded(t, s) == ""
	})
	if err := s.eval("__shareSender.replaceTrack(null); true", &ignored); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 15*time.Second, "detached again", func() bool { return slideEnded(t, s) == "detached" })
}

func TestSlidesClosedProbeThenQuickSecondShare(t *testing.T) {
	r, s, _ := joinedSlides(t, true)
	var res string
	if err := s.eval("const p = new RTCPeerConnection(); p.close(); 'shown'", &res); err != nil {
		t.Fatal(err)
	}
	showSlide(t, s, 1, slideJPEG(t, slideBlue))
	if ok, reason := shareResult(t, slideShare(t, s, "")); !ok {
		t.Fatalf("first toggle share: reason=%q", reason)
	}
	slideShare(t, s, "")
	var clicks int
	if err := s.eval("window.__clicks || 0", &clicks); err != nil {
		t.Fatal(err)
	}
	if clicks != 1 {
		t.Fatalf("a closed probe connection must not re-arm the toggle guard: clicks=%d", clicks)
	}
	waitFor(t, 20*time.Second, "blue visible", func() bool { return near(sampleAt(t, r, 20, 20), 29, 78, 216) })
}

func TestSlidesDetachReattachWithinGraceSameShare(t *testing.T) {
	r, s, events := joinedSlidesCapture(t)
	shareBlue(t, s)
	waitFor(t, 20*time.Second, "blue visible", func() bool { return near(sampleAt(t, r, 20, 20), 29, 78, 216) })
	var ignored any
	if err := s.eval("__shareSender.replaceTrack(null); true", &ignored); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second)
	var reshared bool
	if err := s.eval("__reshare()", &reshared); err != nil || !reshared {
		t.Fatalf("re-add track: %v %v", reshared, err)
	}
	awaitSharing(t, s, true)
	got := drainSlideEvents(events, 500*time.Millisecond)
	if hasSlideEvent(got, "lost") {
		t.Fatalf("re-attach within grace must not log lost: %v", got)
	}
	if ended := slideEnded(t, s); ended != "" {
		t.Fatalf("ended must stay empty within grace, got %q", ended)
	}
	out := slideShare(t, s, "")
	m, _ := out.(map[string]any)
	if m["already"] != true {
		t.Fatalf("share press after in-grace re-attach must be already: %v", out)
	}
	waitFor(t, 20*time.Second, "blue continues", func() bool { return near(sampleAt(t, r, 20, 20), 29, 78, 216) })
}

func TestSlidesLabelTurnsToStopShareAlready(t *testing.T) {
	_, s, _ := joinedSlides(t, true)
	shareBlue(t, s)
	var ignored any
	if err := s.eval("document.getElementById('share').textContent = '停止分享'; document.getElementById('share').setAttribute('aria-label', '停止分享'); true", &ignored); err != nil {
		t.Fatal(err)
	}
	out := slideShare(t, s, "")
	m, _ := out.(map[string]any)
	if m["already"] != true {
		t.Fatalf("share while the label reads stop must answer already: %v", out)
	}
	if sharing, _ := slideState(t, s); !sharing {
		t.Fatal("share must still be live")
	}
}

func TestSlidesOldShareSenderGapKeepsGuard(t *testing.T) {
	r, s, _ := joinedSlides(t, true)
	showSlide(t, s, 1, slideJPEG(t, slideBlue))
	if ok, reason := shareResult(t, slideShare(t, s, "")); !ok {
		t.Fatalf("toggle share: reason=%q", reason)
	}
	waitFor(t, 20*time.Second, "blue visible", func() bool { return near(sampleAt(t, r, 20, 20), 29, 78, 216) })
	time.Sleep(16 * time.Second)
	var ignored any
	if err := s.eval("__shareSender.replaceTrack(null); true", &ignored); err != nil {
		t.Fatal(err)
	}
	out := slideShare(t, s, "")
	m, _ := out.(map[string]any)
	if m["already"] != true {
		t.Fatalf("press during a sender gap of an old share must be already: %v", out)
	}
	var clicks int
	if err := s.eval("window.__clicks || 0", &clicks); err != nil {
		t.Fatal(err)
	}
	if clicks != 1 {
		t.Fatalf("press during sender gap must not click: clicks=%d", clicks)
	}
	buttons := slideCmd(t, s, "buttons")
	if list, _ := buttons.([]any); len(list) != 0 {
		t.Fatalf("buttons must be empty while the share runs: %v", buttons)
	}
	var reshared bool
	if err := s.eval("__reshare()", &reshared); err != nil || !reshared {
		t.Fatalf("re-add track: %v %v", reshared, err)
	}
	waitFor(t, 15*time.Second, "same share after re-add", func() bool {
		sharing, _ := slideState(t, s)
		return sharing && slideEnded(t, s) == ""
	})
	if err := s.eval("__shareSender.replaceTrack(null); true", &ignored); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 25*time.Second, "lost after grace", func() bool { return slideEnded(t, s) == "detached" })
	slideShare(t, s, "")
	if err := s.eval("window.__clicks || 0", &clicks); err != nil {
		t.Fatal(err)
	}
	if clicks != 2 {
		t.Fatalf("press after confirmed loss must click exactly once more: clicks=%d", clicks)
	}
}

func TestSlidesStreamCloneStopEndsFrames(t *testing.T) {
	r, s, _ := joinedSlides(t, true)
	shareBlue(t, s)
	var cloned bool
	if err := s.eval("__shareStreamClone()", &cloned); err != nil || !cloned {
		t.Fatalf("stream clone replace: %v %v", cloned, err)
	}
	awaitSharing(t, s, true)
	out := slideCmd(t, s, "stop")
	if out != true {
		t.Fatalf("stop cmd: %v", out)
	}
	waitFor(t, 10*time.Second, "stream clone ended", func() bool {
		var st string
		if err := s.eval("__cloneTrack.readyState", &st); err != nil {
			t.Fatal(err)
		}
		return st == "ended"
	})
	awaitSharing(t, s, false)
	before := framesDecoded(t, r)
	time.Sleep(1500 * time.Millisecond)
	after := framesDecoded(t, r)
	if after-before > 15 {
		t.Fatalf("frames must stop after stop ends the stream clone: before=%d after=%d", before, after)
	}
}

func TestSlidesNewStreamCloneStopEndsFrames(t *testing.T) {
	r, s, _ := joinedSlides(t, true)
	shareBlue(t, s)
	var foreign bool
	if err := s.eval("__foreignClone()", &foreign); err != nil || !foreign {
		t.Fatalf("foreign clone: %v %v", foreign, err)
	}
	var cloned bool
	if err := s.eval("__shareNewStreamClone()", &cloned); err != nil || !cloned {
		t.Fatalf("new stream clone replace: %v %v", cloned, err)
	}
	awaitSharing(t, s, true)
	out := slideCmd(t, s, "stop")
	if out != true {
		t.Fatalf("stop cmd: %v", out)
	}
	waitFor(t, 10*time.Second, "new stream clone ended", func() bool {
		var st string
		if err := s.eval("__cloneTrack.readyState", &st); err != nil {
			t.Fatal(err)
		}
		return st == "ended"
	})
	var fst string
	if err := s.eval("__foreignCloneTrack.readyState", &fst); err != nil || fst != "live" {
		t.Fatalf("foreign stream clone must stay live: %q %v", fst, err)
	}
	awaitSharing(t, s, false)
	before := framesDecoded(t, r)
	time.Sleep(1500 * time.Millisecond)
	after := framesDecoded(t, r)
	if after-before > 15 {
		t.Fatalf("frames must stop after stop ends the new-stream clone: before=%d after=%d", before, after)
	}
}

func TestSlidesSwapStopCloneWithinTickKeepsSharing(t *testing.T) {
	_, s, events := joinedSlidesCapture(t)
	shareBlue(t, s)
	var swapped bool
	if err := s.eval("__swapStopClone()", &swapped); err != nil || !swapped {
		t.Fatalf("swap stop clone: %v %v", swapped, err)
	}
	awaitSharing(t, s, true)
	time.Sleep(700 * time.Millisecond)
	if ended := slideEnded(t, s); ended != "" {
		t.Fatalf("swap within one tick must not leave an ended reason, got %q", ended)
	}
	got := drainSlideEvents(events, 100*time.Millisecond)
	if hasSlideEvent(got, "lost") {
		t.Fatalf("swap within one tick must not log lost: %v", got)
	}
	if hasSlideEvent(got, "stopped_by_page") {
		t.Fatalf("swap within one tick must not send stopped_by_page: %v", got)
	}
	if !hasSlideEvent(got, "clone_stopped") {
		t.Fatalf("swap within one tick must resolve as clone_stopped: %v", got)
	}
	out := slideCmd(t, s, "stop")
	if out != true {
		t.Fatalf("stop cmd: %v", out)
	}
	waitFor(t, 10*time.Second, "swap clone ended by stop", func() bool {
		var st string
		if err := s.eval("__cloneTrack.readyState", &st); err != nil {
			t.Fatal(err)
		}
		return st == "ended"
	})
	got = drainSlideEvents(events, 1*time.Second)
	ends := 0
	for _, e := range got {
		for _, code := range []string{"stopped_by_page", "stopped_by_user", "ended_other", "lost"} {
			if strings.Contains(e, `"code":"`+code+`"`) {
				ends++
			}
		}
	}
	if ends != 1 || !hasSlideEvent(got, "stopped_by_user") {
		t.Fatalf("user stop after the swap must write exactly one end line (stopped_by_user), got %d ends in %v", ends, got)
	}
	shareBlue(t, s)
	var ignored any
	if err := s.eval("__remoteStop(); true", &ignored); err != nil {
		t.Fatal(err)
	}
	got = drainSlideEvents(events, 1*time.Second)
	stoppedByPage := 0
	for _, e := range got {
		if strings.Contains(e, `"code":"stopped_by_page"`) {
			stoppedByPage++
		}
	}
	if stoppedByPage != 1 {
		t.Fatalf("a real page stop must send stopped_by_page once, got %d in %v", stoppedByPage, got)
	}
}

func TestSlidesPendingPageStopStateShareThenReplace(t *testing.T) {
	_, s, events := joinedSlidesCapture(t)
	shareBlue(t, s)
	var stopped bool
	if err := s.eval("__swapLateReplace()", &stopped); err != nil || !stopped {
		t.Fatalf("stop sending track: %v %v", stopped, err)
	}
	out := slideCmd(t, s, "state")
	m, _ := out.(map[string]any)
	if sharing, _ := m["sharing"].(bool); !sharing {
		t.Fatalf("state while a page stop is pending must answer sharing: %v", out)
	}
	if phase, _ := m["phase"].(string); phase != "unknown" {
		t.Fatalf("state while a page stop is pending must answer phase unknown: %v", out)
	}
	shareOut := slideShare(t, s, slideShareLabel)
	sm, _ := shareOut.(map[string]any)
	if ok, _ := sm["ok"].(bool); !ok {
		t.Fatalf("share while a page stop is pending must answer ok: %v", shareOut)
	}
	if already, _ := sm["already"].(bool); !already {
		t.Fatalf("share while a page stop is pending must answer already without a click: %v", shareOut)
	}
	var replaced bool
	if err := s.eval("__finishSwap()", &replaced); err != nil || !replaced {
		t.Fatalf("late replace: %v %v", replaced, err)
	}
	awaitSharing(t, s, true)
	time.Sleep(700 * time.Millisecond)
	got := drainSlideEvents(events, 100*time.Millisecond)
	if hasSlideEvent(got, "stopped_by_page") {
		t.Fatalf("pending page stop replaced within 200 ms must not send stopped_by_page: %v", got)
	}
	out = slideCmd(t, s, "stop")
	if out != true {
		t.Fatalf("stop cmd: %v", out)
	}
	waitFor(t, 10*time.Second, "late swap clone ended by stop", func() bool {
		var st string
		if err := s.eval("__cloneTrack.readyState", &st); err != nil {
			t.Fatal(err)
		}
		return st == "ended"
	})
	got = drainSlideEvents(events, 1*time.Second)
	ends := 0
	for _, e := range got {
		for _, code := range []string{"stopped_by_page", "stopped_by_user", "ended_other", "lost"} {
			if strings.Contains(e, `"code":"`+code+`"`) {
				ends++
			}
		}
	}
	if ends != 1 || !hasSlideEvent(got, "stopped_by_user") {
		t.Fatalf("user stop after the late replace must write exactly one end line (stopped_by_user), got %d ends in %v", ends, got)
	}
}

func TestSlidesEndedFirstSenderLiveCloneSecondShares(t *testing.T) {
	_, s, _ := joinedSlidesCapture(t)
	shareBlue(t, s)
	var swapped bool
	if err := s.eval("__swapTwoSenders()", &swapped); err != nil || !swapped {
		t.Fatalf("two senders swap: %v %v", swapped, err)
	}
	waitFor(t, 15*time.Second, "phase sharing via the live clone sender", func() bool {
		out := slideCmd(t, s, "state")
		m, _ := out.(map[string]any)
		phase, _ := m["phase"].(string)
		return phase == "sharing"
	})
	out := slideShare(t, s, slideShareLabel)
	m, _ := out.(map[string]any)
	if ok, _ := m["ok"].(bool); !ok {
		t.Fatalf("share again must answer ok: %v", out)
	}
	if already, _ := m["already"].(bool); !already {
		t.Fatalf("share again must answer already: %v", out)
	}
}

func TestSlidesMixedStreamCloneLeavesForeignRunning(t *testing.T) {
	_, s, _ := joinedSlidesCapture(t)
	shareBlue(t, s)
	var cloned bool
	if err := s.eval("__shareMixedClone()", &cloned); err != nil || !cloned {
		t.Fatalf("mixed clone: %v %v", cloned, err)
	}
	awaitSharing(t, s, true)
	out := slideCmd(t, s, "stop")
	if out != true {
		t.Fatalf("stop cmd: %v", out)
	}
	waitFor(t, 10*time.Second, "our mixed clone ended", func() bool {
		var st string
		if err := s.eval("__cloneTrack.readyState", &st); err != nil {
			t.Fatal(err)
		}
		return st == "ended"
	})
	for _, expr := range []string{"__foreignCloneTrack.readyState", "__foreignTrack.readyState"} {
		var st string
		if err := s.eval(expr, &st); err != nil || st != "live" {
			t.Fatalf("foreign track must stay live after stop: %s=%q %v", expr, st, err)
		}
	}
}

func TestSlidesFiveQuickTapsOneClick(t *testing.T) {
	_, s, _ := joinedSlides(t, true)
	var res string
	if err := s.eval("$('share').onclick = () => { window.__clicks = (window.__clicks || 0) + 1 }; 'countonly'", &res); err != nil {
		t.Fatal(err)
	}
	if ok, reason := shareResult(t, slideShare(t, s, slideShareLabel)); !ok {
		t.Fatalf("first tap: reason=%q", reason)
	}
	for range 4 {
		out := slideShare(t, s, slideShareLabel)
		m, _ := out.(map[string]any)
		if m["ok"] != false || m["reason"] != "wait" {
			t.Fatalf("quick repeat taps must answer wait without clicking: %v", out)
		}
	}
	if n := evalCount(t, s, "window.__clicks || 0"); n != 1 {
		t.Fatalf("five quick taps must click exactly once, got %d", n)
	}
	time.Sleep(5200 * time.Millisecond)
	if ok, reason := shareResult(t, slideShare(t, s, slideShareLabel)); !ok {
		t.Fatalf("tap after the wait window: reason=%q", reason)
	}
	if n := evalCount(t, s, "window.__clicks || 0"); n != 2 {
		t.Fatalf("tap after 5 s must click again, got %d", n)
	}
	var ignored any
	if err := s.eval("$('share').remove(); true", &ignored); err != nil {
		t.Fatal(err)
	}
	if ok, reason := shareResult(t, slideShare(t, s, slideShareLabel)); ok || reason != "not_found" {
		t.Fatalf("a removed pinned element must answer not_found again: ok=%v reason=%q", ok, reason)
	}
}

func TestSlidesPinnedControlShape(t *testing.T) {
	_, s, _ := joinedSlides(t, true)
	var res string
	if err := s.eval("$('share').setAttribute('aria-label', '分享畫面'); 'renamed'", &res); err != nil {
		t.Fatal(err)
	}
	if ok, reason := shareResult(t, slideShare(t, s, slideShareLabel)); ok || reason != "not_found" {
		t.Fatalf("a button with another aria-label must not be the pinned control: ok=%v reason=%q", ok, reason)
	}
	if err := s.eval("$('share').setAttribute('aria-label', '分享螢幕'); document.body.appendChild($('share')); 'moved'", &res); err != nil {
		t.Fatal(err)
	}
	if ok, reason := shareResult(t, slideShare(t, s, slideShareLabel)); ok || reason != "not_found" {
		t.Fatalf("the pinned control outside the toolbar must not be found: ok=%v reason=%q", ok, reason)
	}
	if err := s.eval("$('toolbar').appendChild($('share')); 'back'", &res); err != nil {
		t.Fatal(err)
	}
	if err := s.eval("(() => { const b = document.createElement('button'); b.type = 'button'; b.setAttribute('aria-label', '分享螢幕'); $('toolbar').appendChild(b); return 'dup' })()", &res); err != nil {
		t.Fatal(err)
	}
	if ok, reason := shareResult(t, slideShare(t, s, slideShareLabel)); ok || reason != "not_unique" {
		t.Fatalf("two identical pinned controls must answer not_unique: ok=%v reason=%q", ok, reason)
	}
	if n := evalCount(t, s, "window.__clicks || 0"); n != 0 {
		t.Fatalf("nothing may be clicked while the control is not unique, got %d", n)
	}
}

func TestSlidesStuckPressedPageReset(t *testing.T) {
	_, s, _ := joinedSlides(t, true)
	var made bool
	if err := s.eval("__setPressed(true)", &made); err != nil || !made {
		t.Fatalf("set pressed: %v %v", made, err)
	}
	out := slideShare(t, s, slideShareLabel)
	m, _ := out.(map[string]any)
	if m["ok"] != false || m["reason"] != "page_reset" {
		t.Fatalf("a stuck aria-pressed must answer page_reset: %v", out)
	}
	st := slideCmd(t, s, "state")
	sm, _ := st.(map[string]any)
	if phase, _ := sm["phase"].(string); phase == "starting" {
		t.Fatalf("phase must not be starting after page_reset: %v", st)
	}
	if n := evalCount(t, s, "window.__clicks || 0"); n != 1 {
		t.Fatalf("page_reset press must click exactly once, got %d", n)
	}
	time.Sleep(1000 * time.Millisecond)
	if ok, reason := shareResult(t, slideShare(t, s, slideShareLabel)); !ok {
		t.Fatalf("next tap after page_reset must share: reason=%q", reason)
	}
	awaitSharing(t, s, true)
}

func TestSlidesUngrantedPressPhaseAndArmEndAt10s(t *testing.T) {
	_, s, _ := joinedSlides(t, true)
	var res string
	if err := s.eval("$('share').onclick = () => { window.__clicks = (window.__clicks || 0) + 1 }; 'countonly'", &res); err != nil {
		t.Fatal(err)
	}
	if ok, reason := shareResult(t, slideShare(t, s, slideShareLabel)); !ok {
		t.Fatalf("first tap: reason=%q", reason)
	}
	st := slideCmd(t, s, "state")
	sm, _ := st.(map[string]any)
	if phase, _ := sm["phase"].(string); phase != "starting" {
		t.Fatalf("an ungranted press must count as starting right after: %v", st)
	}
	time.Sleep(10200 * time.Millisecond)
	st = slideCmd(t, s, "state")
	sm, _ = st.(map[string]any)
	if phase, _ := sm["phase"].(string); phase == "starting" {
		t.Fatalf("an ungranted press must stop counting as starting after 10 s: %v", st)
	}
	if err := s.eval("__tryShare()", &res); err != nil || res != "err:NotAllowedError" {
		t.Fatalf("the screen-request arm must end with the 10 s window: %q %v", res, err)
	}
}

func TestSlidesPinnedNodeReusedAsRecordingOrLeave(t *testing.T) {
	_, s, _ := joinedSlides(t, true)
	var res string
	if err := s.eval("$('share').onclick = () => { window.__clicks = (window.__clicks || 0) + 1 }; 'countonly'", &res); err != nil {
		t.Fatal(err)
	}
	if ok, reason := shareResult(t, slideShare(t, s, slideShareLabel)); !ok {
		t.Fatalf("first tap: reason=%q", reason)
	}
	if n := evalCount(t, s, "window.__clicks || 0"); n != 1 {
		t.Fatalf("first tap must click once, got %d", n)
	}
	if err := s.eval("$('share').setAttribute('aria-label', '停止分享'); 'relabeled'", &res); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5200 * time.Millisecond)
	if ok, reason := shareResult(t, slideShare(t, s, slideShareLabel)); !ok {
		t.Fatalf("a label change still containing 分享 must keep counting as the control: reason=%q", reason)
	}
	if n := evalCount(t, s, "window.__clicks || 0"); n != 2 {
		t.Fatalf("the relabelled share control must be clicked again, got %d", n)
	}
	if err := s.eval("$('share').setAttribute('aria-label', '暫停錄音'); 'rec'", &res); err != nil {
		t.Fatal(err)
	}
	if ok, reason := shareResult(t, slideShare(t, s, slideShareLabel)); ok || reason != "not_found" {
		t.Fatalf("a reused node becomes the recording control must never be pressed: ok=%v reason=%q", ok, reason)
	}
	if err := s.eval("$('share').setAttribute('aria-label', '離開'); 'leave'", &res); err != nil {
		t.Fatal(err)
	}
	if ok, reason := shareResult(t, slideShare(t, s, slideShareLabel)); ok || reason != "not_found" {
		t.Fatalf("a reused node becomes leave must never be pressed: ok=%v reason=%q", ok, reason)
	}
	if n := evalCount(t, s, "window.__clicks || 0"); n != 2 {
		t.Fatalf("reused recording/leave node must get 0 further clicks, got %d", n)
	}
}
