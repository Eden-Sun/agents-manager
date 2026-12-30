package meeting

import (
	"context"
	"encoding/json"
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
	s, err := New(t.Context(), Config{Phone: f, Joiner: f, Calls: &voicecall.Service{}, Dir: t.TempDir(), Entry: func(_ context.Context, id string) bool { return id != "other" }, Eligible: func(_ context.Context, id string) bool { return id == "bot" }, SlideTrial: trial, Emit: func(_ context.Context, kind string, v any) error {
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
	if _, err := s.Slides(t.Context(), "state", ""); err == nil {
		t.Fatal("service Slides must refuse with the trial off")
	}
}

func TestSlidesRouteOnValidatesCommands(t *testing.T) {
	s, f := slidesService(t, true)
	if w := postSlides(t, s, `{"command":"state"}`); w.Code != http.StatusConflict {
		t.Fatalf("no live session: status %d body %s", w.Code, w.Body.String())
	}
	s.mu.Lock()
	s.current = &session{view: Meeting{State: Joining, SlideTrial: true}}
	s.mu.Unlock()
	if w := postSlides(t, s, `{"command":"bogus"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("bad command: status %d body %s", w.Code, w.Body.String())
	}
	if w := postSlides(t, s, `{"command":"arm"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("arm command must not exist: status %d body %s", w.Code, w.Body.String())
	}
	if w := postSlides(t, s, `{}`); w.Code != http.StatusBadRequest {
		t.Fatalf("empty command: status %d body %s", w.Code, w.Body.String())
	}
	if len(f.slideCmds) != 0 {
		t.Fatalf("invalid commands must not reach the joiner: %v", f.slideCmds)
	}
	if w := postSlides(t, s, `{"command":"share"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("share without label: status %d body %s", w.Code, w.Body.String())
	}
	if len(f.slideCmds) != 0 {
		t.Fatalf("share without label must not reach the joiner: %v", f.slideCmds)
	}
	w := postSlides(t, s, `{"command":"next"}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"result":true`) {
		t.Fatalf("next: status %d body %s", w.Code, w.Body.String())
	}
	if len(f.slideCmds) != 1 || f.slideCmds[0] != "next" {
		t.Fatalf("joiner commands: %v", f.slideCmds)
	}
	long := strings.Repeat("x", 201)
	if w := postSlides(t, s, `{"command":"share","label":"`+long+`"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("label over 200 chars: status %d body %s", w.Code, w.Body.String())
	}
	if len(f.slideCmds) != 1 {
		t.Fatalf("overlong label must not reach the joiner: %v", f.slideCmds)
	}
	exact := strings.Repeat("x", 200)
	if w := postSlides(t, s, `{"command":"share","label":"`+exact+`"}`); w.Code != http.StatusOK {
		t.Fatalf("label of exactly 200 chars: status %d body %s", w.Code, w.Body.String())
	}
	if len(f.slideCmds) != 2 || f.slideCmds[1] != "share:"+exact {
		t.Fatalf("joiner commands after exact-limit share: %v", f.slideCmds)
	}
	w = postSlides(t, s, `{"command":"share","label":"`+slideLabel+`"}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"result":true`) {
		t.Fatalf("share with label: status %d body %s", w.Code, w.Body.String())
	}
	if len(f.slideCmds) != 3 || f.slideCmds[2] != "share:"+slideLabel {
		t.Fatalf("joiner commands after share: %v", f.slideCmds)
	}
}
