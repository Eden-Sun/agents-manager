package meeting

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/jpeg"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

const slideLabel = "分享畫面"

func slidesService(t *testing.T, trial bool) (*Service, *fake) {
	t.Helper()
	f := &fake{changes: make(chan PageState, 1), fakeAudio: audio(), captions: make(chan Caption), redials: make(chan bool)}
	f.call = &fakeCall{fakeAudio: audio(), captions: f.captions, redials: f.redials}
	f.count.Store(2)
	s, err := New(t.Context(), Config{Phone: f, Joiner: f, Calls: &voicecall.Service{}, Dir: t.TempDir(), Entry: func(_ context.Context, id string) bool { return id != "other" }, Eligible: func(_ context.Context, id string) bool { return id == "bot" }, Slides: trial, Emit: func(_ context.Context, kind string, v any) error {
		data, err := json.Marshal(v)
		f.events = append(f.events, kind+string(data))
		return err
	}})
	if err != nil {
		t.Fatal(err)
	}
	if s == nil {
		t.Fatal("no service")
	}
	return s, f
}

func postSlides(t *testing.T, s *Service, body string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle("POST /api/meeting/slides", s)
	mux.Handle("POST /api/meeting/slides/pages/begin", s)
	mux.Handle("POST /api/meeting/slides/pages/finish", s)
	mux.Handle("POST /api/meeting/slides/pages/{n}", s)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/meeting/slides", strings.NewReader(body)))
	return w
}

func TestSlidesRouteOffIs404(t *testing.T) {
	s, f := slidesService(t, false)
	w := postSlides(t, s, `{"command":"state"}`)
	if w.Code != http.StatusNotFound {
		t.Fatalf("trial off: status %d body %s", w.Code, w.Body.String())
	}
	if len(f.slideCmds) != 0 {
		t.Fatalf("trial off must not reach the joiner: %v", f.slideCmds)
	}
	if _, err := s.Slides(t.Context(), "state", "", ""); err == nil {
		t.Fatal("service Slides must refuse with the trial off")
	}
}

func slideJPEGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, image.Black)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func paddedJPEG(t *testing.T, size int) []byte {
	t.Helper()
	jpegBytes := slideJPEGBytes(t, 320, 180)
	for len(jpegBytes) < size {
		jpegBytes = append(jpegBytes, 0)
	}
	return jpegBytes[:size]
}

func postPage(t *testing.T, s *Service, path string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle("POST /api/meeting/slides/pages/begin", s)
	mux.Handle("POST /api/meeting/slides/pages/finish", s)
	mux.Handle("POST /api/meeting/slides/pages/{n}", s)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("POST", path, bytes.NewReader(body)))
	return w
}

func liveSlides(t *testing.T) (*Service, *fake) {
	t.Helper()
	s, f := slidesService(t, true)
	s.mu.Lock()
	s.current = &session{view: Meeting{State: InMeeting, Ready: true, Slides: true}, slides: newSlidePages()}
	s.mu.Unlock()
	return s, f
}

func TestSlidesRouteOnValidatesCommands(t *testing.T) {
	s, f := slidesService(t, true)
	if w := postSlides(t, s, `{"command":"state"}`); w.Code != http.StatusConflict {
		t.Fatalf("no live session: status %d body %s", w.Code, w.Body.String())
	}
	s.mu.Lock()
	s.current = &session{view: Meeting{State: InMeeting, Ready: true, Slides: true}, slides: newSlidePages()}
	s.mu.Unlock()
	s.mu.Lock()
	s.current.view.State = Joining
	s.current.view.Ready = false
	s.mu.Unlock()
	if w := postSlides(t, s, `{"command":"state"}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"sharing":false`) || !strings.Contains(w.Body.String(), `"pages":0`) {
		t.Fatalf("state while joining must still answer: status %d body %s", w.Code, w.Body.String())
	}
	if w := postSlides(t, s, `{"command":"share","label":"`+slideLabel+`"}`); w.Code != http.StatusConflict {
		t.Fatalf("share while joining: status %d body %s", w.Code, w.Body.String())
	}
	if w := postPage(t, s, "/api/meeting/slides/pages/begin", nil); w.Code != http.StatusConflict {
		t.Fatalf("begin while joining: status %d body %s", w.Code, w.Body.String())
	}
	s.mu.Lock()
	s.current.view.State = InMeeting
	s.current.view.Ready = true
	s.mu.Unlock()
	f.slideCmds = nil
	if w := postSlides(t, s, `{"command":"bogus"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("bad command: status %d body %s", w.Code, w.Body.String())
	}
	if w := postSlides(t, s, `{"command":"arm"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("arm command must not exist: status %d body %s", w.Code, w.Body.String())
	}
	if w := postSlides(t, s, `{}`); w.Code != http.StatusBadRequest {
		t.Fatalf("empty command: status %d body %s", w.Code, w.Body.String())
	}
	if w := postSlides(t, s, `{"command":"share"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("share without a finished set: status %d body %s", w.Code, w.Body.String())
	}
	if w := postSlides(t, s, `{"command":"next"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("next without a finished set: status %d body %s", w.Code, w.Body.String())
	}
	if len(f.slideCmds) != 0 {
		t.Fatalf("invalid commands must not reach the joiner: %v", f.slideCmds)
	}
	if w := postPage(t, s, "/api/meeting/slides/pages/begin", nil); w.Code != http.StatusOK {
		t.Fatalf("begin: status %d body %s", w.Code, w.Body.String())
	}
	good := slideJPEGBytes(t, 320, 180)
	if w := postPage(t, s, "/api/meeting/slides/pages/2", good); w.Code != http.StatusBadRequest {
		t.Fatalf("page out of order: status %d body %s", w.Code, w.Body.String())
	}
	if w := postPage(t, s, "/api/meeting/slides/pages/1", []byte("not a jpeg")); w.Code != http.StatusBadRequest {
		t.Fatalf("bad magic: status %d body %s", w.Code, w.Body.String())
	}
	if w := postPage(t, s, "/api/meeting/slides/pages/1", []byte{0xFF}); w.Code != http.StatusBadRequest {
		t.Fatalf("one-byte body: status %d body %s", w.Code, w.Body.String())
	}
	if w := postPage(t, s, "/api/meeting/slides/pages/1", []byte{0xFF, 0xD8}); w.Code != http.StatusBadRequest {
		t.Fatalf("two-byte body: status %d body %s", w.Code, w.Body.String())
	}
	if w := postPage(t, s, "/api/meeting/slides/pages/1", good); w.Code != http.StatusOK {
		t.Fatalf("page 1: status %d body %s", w.Code, w.Body.String())
	}
	if w := postPage(t, s, "/api/meeting/slides/pages/2", good); w.Code != http.StatusOK {
		t.Fatalf("page 2: status %d body %s", w.Code, w.Body.String())
	}
	if w := postPage(t, s, "/api/meeting/slides/pages/finish", nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"pages":2`) {
		t.Fatalf("finish: status %d body %s", w.Code, w.Body.String())
	}
	w := postSlides(t, s, `{"command":"share","label":"`+slideLabel+`"}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ok":true`) {
		t.Fatalf("share with label: status %d body %s", w.Code, w.Body.String())
	}
	if got := strings.Join(f.slideCmds, ","); got != "state,state,page:1,share:"+slideLabel {
		t.Fatalf("joiner commands after share: %v", f.slideCmds)
	}
	f.slideCmds = nil
	if w := postSlides(t, s, `{"command":"next"}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"result":true`) {
		t.Fatalf("next: status %d body %s", w.Code, w.Body.String())
	}
	if got := strings.Join(f.slideCmds, ","); !strings.Contains(got, "page:2") {
		t.Fatalf("next must push page 2: %v", f.slideCmds)
	}
	if w := postSlides(t, s, `{"command":"previous"}`); w.Code != http.StatusOK {
		t.Fatalf("previous: status %d body %s", w.Code, w.Body.String())
	}
	w = postSlides(t, s, `{"command":"state"}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"pages":2`) || !strings.Contains(w.Body.String(), `"page":1`) {
		t.Fatalf("state: status %d body %s", w.Code, w.Body.String())
	}
}

func TestSlidesPagesLimits(t *testing.T) {
	s, _ := liveSlides(t)
	good := slideJPEGBytes(t, 320, 180)
	if w := postPage(t, s, "/api/meeting/slides/pages/begin", nil); w.Code != http.StatusOK {
		t.Fatalf("begin: %d %s", w.Code, w.Body.String())
	}
	if w := postPage(t, s, "/api/meeting/slides/pages/1", paddedJPEG(t, maxSlidePageBytes+1)); w.Code != http.StatusBadRequest {
		t.Fatalf("page over 1 MB: %d %s", w.Code, w.Body.String())
	}
	tooWide := slideJPEGBytes(t, maxSlideWidth+1, 10)
	if w := postPage(t, s, "/api/meeting/slides/pages/1", tooWide); w.Code != http.StatusBadRequest {
		t.Fatalf("page too wide: %d %s", w.Code, w.Body.String())
	}
	tooTall := slideJPEGBytes(t, 10, maxSlideHeight+1)
	if w := postPage(t, s, "/api/meeting/slides/pages/1", tooTall); w.Code != http.StatusBadRequest {
		t.Fatalf("page too tall: %d %s", w.Code, w.Body.String())
	}
	for n := 1; n <= maxSlidePages; n++ {
		if w := postPage(t, s, "/api/meeting/slides/pages/"+itoa(n), good); w.Code != http.StatusOK {
			t.Fatalf("page %d of %d: %d %s", n, maxSlidePages, w.Code, w.Body.String())
		}
	}
	if w := postPage(t, s, "/api/meeting/slides/pages/101", good); w.Code != http.StatusBadRequest {
		t.Fatalf("page 101: %d %s", w.Code, w.Body.String())
	}
	if w := postPage(t, s, "/api/meeting/slides/pages/begin", nil); w.Code != http.StatusOK {
		t.Fatalf("begin again: %d %s", w.Code, w.Body.String())
	}
	big := paddedJPEG(t, maxSlidePageBytes)
	for n := 1; n <= 60; n++ {
		if w := postPage(t, s, "/api/meeting/slides/pages/"+itoa(n), big); w.Code != http.StatusOK {
			t.Fatalf("big page %d: %d %s", n, w.Code, w.Body.String())
		}
	}
	if w := postPage(t, s, "/api/meeting/slides/pages/61", big); w.Code != http.StatusBadRequest {
		t.Fatalf("total over 60 MB: %d %s", w.Code, w.Body.String())
	}
	if w := postPage(t, s, "/api/meeting/slides/pages/begin", nil); w.Code != http.StatusOK {
		t.Fatalf("begin empty: %d %s", w.Code, w.Body.String())
	}
	if w := postPage(t, s, "/api/meeting/slides/pages/finish", nil); w.Code != http.StatusBadRequest {
		t.Fatalf("finish empty set: %d %s", w.Code, w.Body.String())
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	digits := ""
	for n > 0 {
		digits = string(rune('0'+n%10)) + digits
		n /= 10
	}
	return digits
}

func TestSlidesPagesStayOutOfLogsAndEvents(t *testing.T) {
	s, f := liveSlides(t)
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(previous)
	const secretLabel = "SECRET-LABEL-XYZ"
	if _, err := s.BeginSlidesPages(""); err != nil {
		t.Fatal(err)
	}
	bad := []byte("not a jpeg")
	if err := s.PutSlidesPage(1, bad, "", 0); err == nil || strings.Contains(err.Error(), "not a jpeg") {
		t.Fatalf("bad page error must stay generic: %v", err)
	}
	if err := s.PutSlidesPage(1, slideJPEGBytes(t, 320, 180), "", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishSlidesPages(t.Context(), "", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Slides(t.Context(), "share", secretLabel, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Slides(t.Context(), "next", "", ""); err != nil {
		t.Fatal(err)
	}
	joinedEvents := strings.Join(f.events, "\n")
	for _, leaked := range []string{secretLabel, "/9j/"} {
		if strings.Contains(buf.String(), leaked) || strings.Contains(joinedEvents, leaked) {
			t.Fatalf("page content leaked into logs or events (%q)", leaked)
		}
	}
}

func TestSlidesPagesClearedWhenMeetingEnds(t *testing.T) {
	s, _ := liveSlides(t)
	good := slideJPEGBytes(t, 320, 180)
	if _, err := s.BeginSlidesPages(""); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSlidesPage(1, good, "", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishSlidesPages(t.Context(), "", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BeginSlidesPages(""); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSlidesPage(1, good, "", 0); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	r := s.current
	r.view.State = Ended
	s.publish(r)
	s.mu.Unlock()
	shown, _ := r.slides.snapshot()
	if len(shown) != 0 {
		t.Fatalf("shown set must be dropped when the meeting ends, still has %d pages", len(shown))
	}
	s.mu.Lock()
	r.view.State = InMeeting
	r.view.Ready = true
	s.mu.Unlock()
	if _, err := s.FinishSlidesPages(t.Context(), "", 0); err == nil {
		t.Fatal("pending set must be dropped when the meeting ends")
	}
}

func TestSlidesJoinerMeetingMismatch(t *testing.T) {
	s, f := liveSlides(t)
	s.mu.Lock()
	s.current.view.ID = "m1"
	s.mu.Unlock()
	f.joinerMeeting = "other"
	if w := postSlides(t, s, `{"command":"state"}`); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "meeting_changed") {
		t.Fatalf("joiner on another meeting must refuse as meeting_changed: status %d body %s", w.Code, w.Body.String())
	}
	if len(f.slideCmds) != 0 {
		t.Fatalf("nothing may reach another meeting's joiner, got %v", f.slideCmds)
	}
	f.joinerMeeting = "m1"
	if w := postSlides(t, s, `{"command":"state"}`); w.Code != http.StatusOK {
		t.Fatalf("joiner on the validated meeting: status %d body %s", w.Code, w.Body.String())
	}
	if f.slideMeetingID != "m1" {
		t.Fatalf("service must pass its own meeting to the joiner even without a client meeting_id, got %q", f.slideMeetingID)
	}
}

func TestSlidesWaitOrAlreadyDoesNotResetPage(t *testing.T) {
	s, f := liveSlides(t)
	if _, err := s.BeginSlidesPages(""); err != nil {
		t.Fatal(err)
	}
	good := slideJPEGBytes(t, 320, 180)
	if err := s.PutSlidesPage(1, good, "", 0); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSlidesPage(2, good, "", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishSlidesPages(t.Context(), "", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Slides(t.Context(), "share", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Slides(t.Context(), "next", "", ""); err != nil {
		t.Fatal(err)
	}
	for _, reply := range []any{
		map[string]any{"ok": false, "reason": "wait"},
		map[string]any{"ok": true, "already": true},
	} {
		f.slideShareReply = reply
		if _, err := s.Slides(t.Context(), "share", "", ""); err != nil {
			t.Fatal(err)
		}
		out, err := s.Slides(t.Context(), "state", "", "")
		if err != nil {
			t.Fatal(err)
		}
		m, _ := out.(map[string]any)
		if m["page"] != 2 {
			t.Fatalf("a wait/already answer must not reset to page 1: %v", out)
		}
	}
}

func TestSlidesMeetingAndDeckGuards(t *testing.T) {
	s, _ := liveSlides(t)
	s.mu.Lock()
	s.current.view.ID = "m1"
	s.mu.Unlock()
	good := slideJPEGBytes(t, 320, 180)
	if w := postPage(t, s, "/api/meeting/slides/pages/begin?meeting_id=other", nil); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "meeting_changed") {
		t.Fatalf("begin for another meeting: status %d body %s", w.Code, w.Body.String())
	}
	if w := postPage(t, s, "/api/meeting/slides/pages/begin?meeting_id=m1", nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"deck":1`) {
		t.Fatalf("begin must return deck 1: status %d body %s", w.Code, w.Body.String())
	}
	if w := postPage(t, s, "/api/meeting/slides/pages/1?meeting_id=other", good); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "meeting_changed") {
		t.Fatalf("page for another meeting: status %d body %s", w.Code, w.Body.String())
	}
	if w := postPage(t, s, "/api/meeting/slides/pages/1?deck=1", good); w.Code != http.StatusOK {
		t.Fatalf("page with the newest deck: status %d body %s", w.Code, w.Body.String())
	}
	if w := postPage(t, s, "/api/meeting/slides/pages/begin", nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"deck":2`) {
		t.Fatalf("second begin must return deck 2: status %d body %s", w.Code, w.Body.String())
	}
	if w := postPage(t, s, "/api/meeting/slides/pages/1?deck=1", good); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "deck_changed") {
		t.Fatalf("page with a superseded deck: status %d body %s", w.Code, w.Body.String())
	}
	if w := postPage(t, s, "/api/meeting/slides/pages/1?deck=2", good); w.Code != http.StatusOK {
		t.Fatalf("page with deck 2: status %d body %s", w.Code, w.Body.String())
	}
	if w := postPage(t, s, "/api/meeting/slides/pages/2?deck=abc", good); w.Code != http.StatusBadRequest {
		t.Fatalf("unreadable deck: status %d body %s", w.Code, w.Body.String())
	}
	if w := postPage(t, s, "/api/meeting/slides/pages/2?deck=0", good); w.Code != http.StatusOK {
		t.Fatalf("deck 0 must stay unchecked: status %d body %s", w.Code, w.Body.String())
	}
	if w := postPage(t, s, "/api/meeting/slides/pages/finish?deck=1", nil); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "deck_changed") {
		t.Fatalf("finish with a superseded deck: status %d body %s", w.Code, w.Body.String())
	}
	if w := postPage(t, s, "/api/meeting/slides/pages/finish?meeting_id=other", nil); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "meeting_changed") {
		t.Fatalf("finish for another meeting: status %d body %s", w.Code, w.Body.String())
	}
	if w := postPage(t, s, "/api/meeting/slides/pages/finish?deck=2&meeting_id=m1", nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"pages":2`) {
		t.Fatalf("finish with deck 2: status %d body %s", w.Code, w.Body.String())
	}
	mux := http.NewServeMux()
	mux.Handle("POST /api/meeting/slides", s)
	for path, want := range map[string]int{"/api/meeting/slides?meeting_id=other": http.StatusConflict, "/api/meeting/slides?meeting_id=m1": http.StatusOK, "/api/meeting/slides": http.StatusOK} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", path, strings.NewReader(`{"command":"state"}`)))
		if w.Code != want {
			t.Fatalf("slides command %s: status %d body %s", path, w.Code, w.Body.String())
		}
		if want == http.StatusConflict && !strings.Contains(w.Body.String(), "meeting_changed") {
			t.Fatalf("slides command %s must refuse as meeting_changed: %s", path, w.Body.String())
		}
	}
}
