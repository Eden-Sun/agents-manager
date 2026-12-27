package meeting

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestMeetingHTTP(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		var logged bytes.Buffer
		old := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
		defer slog.SetDefault(old)
		const secret = "other-marker-635"
		check := func(text string) bool { return strings.Contains(text, marker) || strings.Contains(text, secret) }
		mux := http.NewServeMux()
		for _, p := range []string{"POST /api/bots/{id}/meeting", "POST /api/bots/{id}/meeting/briefing", "GET /api/meeting", "GET /api/meeting/captions", "POST /api/meeting/gates", "POST /api/meeting/leave", "POST /api/meeting/wishes/handled"} {
			mux.Handle(p, s)
		}
		do := func(method, path, body string, status int) string {
			t.Helper()
			req := httptest.NewRequest(method, path, strings.NewReader(body))
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			synctest.Wait()
			if w.Code != status || status != 404 && !json.Valid(w.Body.Bytes()) || check(w.Body.String()) || check(strings.Join(f.events, "")) || check(logged.String()) {
				t.Fatalf("%s %s unexpected status %d or leaked marker", method, path, w.Code)
			}
			return w.Body.String()
		}
		const path = "/api/bots/bot/meeting"
		do("GET", "/api/meeting", "", 200)
		for _, other := range []string{"/api/bots/other/meeting/briefing", "/api/bots/other/meeting"} {
			if got := do("POST", other, `{"link":"x","password":"p","briefing":"terms"}`, 422); !strings.Contains(got, `"error":"meeting_other_bot"`) || !strings.Contains(got, "選定的專案的總管") {
				t.Errorf("%s: %s", other, got)
			}
		}
		if s.Current() != nil {
			t.Error("a refused bot started something")
		}
		do("POST", path+"/briefing", "", 202)
		do("POST", path, `{"link":"`+marker+`"}`, 400)
		do("POST", path, `{"`+marker+`":1}`, 400)
		do("POST", path, `{"link":"`+testLink+`","password":"p","briefing":"terms","minutes":30}`, 400)
		body := `{"link":"` + testLink + `","password":"` + secret + `","briefing":"terms"}`
		f.joinErr = errors.New(testLink + secret)
		do("POST", path, body, 202)
		if s.Current().State != Failed {
			t.Fatal("expected failure")
		}
		do("GET", "/api/meeting", "", 200)
		f.joinErr = nil
		do("POST", path, body, 202)
		do("POST", "/api/meeting/gates", `{"listen":true}`, 400)
		for _, speak := range []string{"true", "false", `"loud"`, `""`, "null"} {
			do("POST", "/api/meeting/gates", `{"listen":true,"speak":`+speak+`}`, 400)
		}
		if !strings.Contains(do("POST", "/api/meeting/gates", `{"listen":true,"speak":"called"}`, 200), `"speak":"called","name":"弱雞"`) {
			t.Fatal("speak and name missing")
		}
		do("POST", "/api/meeting/limit", `{"minutes":120}`, 404)
		do("GET", "/api/meeting", "", 200)
		if !s.Current().Listen {
			t.Fatal("phone reload muted the meeting")
		}
		f.captions <- Caption{Who: "user", Text: testLink}
		f.captions <- Caption{Who: "claude", Text: "answer"}
		advance(2 * time.Second)
		if !strings.Contains(do("GET", "/api/meeting/captions?after=0", "", 200), "answer") {
			t.Fatal("caption missing")
		}
		do("GET", "/api/meeting/captions?after=bad", "", 400)
		f.wishes = []string{secret}
		do("POST", "/api/meeting/leave", "", 200)
		if !strings.Contains(do("GET", "/api/meeting", "", 200), `"wishes":["•••"]`) {
			t.Fatal("the wish is lost")
		}
		do("POST", "/api/meeting/wishes/handled", `{"id":"`+s.Current().ID+`"}`, 200)
		do("POST", path, body, 202)
		f.wishes = []string{"later", "next"}
		do("POST", "/api/meeting/leave", "", 200)
		if !strings.Contains(do("GET", "/api/meeting", "", 200), `"wishes":["later","next"]`) {
			t.Fatal("wishes list")
		}
		if !strings.Contains(do("POST", path, body, 409), "meeting_wishes_open") {
			t.Fatal("missing open wishes reason")
		}
		do("POST", "/api/meeting/wishes/handled", `{"id":"`+s.Current().ID+`"}`, 200)
	})
}
