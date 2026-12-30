package meeting

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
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
		for _, p := range []string{"POST /api/bots/{id}/meeting", "POST /api/bots/{id}/meeting/prepare", "GET /api/meeting", "GET /api/meeting/captions", "POST /api/meeting/gates", "POST /api/meeting/presentation", "POST /api/meeting/leave"} {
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
		if got := do("POST", "/api/bots/other/meeting", `{"link":"x","password":"p"}`, 422); !strings.Contains(got, `"error":"meeting_other_bot"`) || !strings.Contains(got, "總管或專家可以加入會議") {
			t.Error(got)
		}
		if s.Current() != nil {
			t.Error("a refused bot started something")
		}
		do("POST", path+"/briefing", "", 404)
		do("POST", "/api/bots/other/meeting/prepare", `{"open":true}`, 422)
		if do("POST", "/api/bots/other/meeting/prepare", `{"open":false}`, 422); f.discarded.Load() != 0 {
			t.Error("another bot closed the browser")
		}
		do("POST", path+"/prepare", `{}`, 400)
		do("POST", path+"/prepare", `{"open":true,"link":"`+testLink+`"}`, 400)
		if f.prepared.Load() != 0 {
			t.Error("a refused request started the browser")
		}
		if got := do("POST", path+"/prepare", `{"open":true}`, 200); !strings.Contains(got, `"prepared":true`) || f.prepared.Load() != 1 {
			t.Error(got)
		}
		f.prepareErr = errors.New("no browser")
		if got := do("POST", path+"/prepare", `{"open":true}`, 200); !strings.Contains(got, `"prepared":false`) {
			t.Error(got)
		}
		if do("POST", path+"/prepare", `{"open":false}`, 200); f.discarded.Load() != 1 || s.Current() != nil {
			t.Error("not discarded")
		}
		do("POST", path, `{"link":"`+marker+`"}`, 400)
		do("POST", path, `{"`+marker+`":1}`, 400)
		do("POST", path, `{"link":"`+testLink+`","password":"p","briefing":"terms"}`, 400)
		body := `{"link":"` + testLink + `","password":"` + secret + `"}`
		f.joinErr = errors.New(testLink + secret)
		do("POST", path, body, 202)
		if s.Current().State != Failed {
			t.Fatal("expected failure")
		}
		if f.discarded.Load() != 2 {
			t.Error("an unused browser blocks the cleanup")
		}
		do("GET", "/api/meeting", "", 200)
		f.joinErr = nil
		do("POST", path, body, 202)
		if do("POST", path+"/prepare", `{"open":true}`, 409); f.prepared.Load() != 2 {
			t.Error("prepared during a meeting")
		}
		do("POST", "/api/meeting/gates", `{"listen":true}`, 400)
		for _, speak := range []string{"true", "false", `"loud"`, `""`, "null"} {
			do("POST", "/api/meeting/gates", `{"listen":true,"speak":`+speak+`}`, 400)
		}
		if !strings.Contains(do("POST", "/api/meeting/gates", fmt.Sprintf(`{"meeting_id":%q,"gate":%d,"listen":true,"speak":"called"}`, s.Current().ID, s.Current().Gate), 200), `"speak":"called","gate":0,"name":"弱雞"`) {
			t.Fatal("speak and name missing")
		}
		for _, body := range []string{`{}`, `{"action":"stop"}`, `{"action":"qa","qa_seconds":901}`, `{"action":"end","more":1}`} {
			do("POST", "/api/meeting/presentation", body, 400)
		}
		if got := do("POST", "/api/meeting/presentation", `{"action":"qa","qa_seconds":30}`, 200); !strings.Contains(got, `"presentation":"qa"`) || !strings.Contains(got, `"qa_until"`) {
			t.Fatal(got)
		}
		do("POST", "/api/meeting/presentation", `{"action":"end"}`, 200)
		do("POST", "/api/meeting/limit", `{"minutes":120}`, 404)
		do("GET", "/api/meeting", "", 200)
		if !s.Current().Listen {
			t.Fatal("phone reload muted the meeting")
		}
		f.captions <- Caption{Who: "user", Text: testLink}
		f.captions <- Caption{Who: "user", Text: secret}
		f.captions <- Caption{Who: "claude", Text: "answer"}
		advance(2 * time.Second)
		if !strings.Contains(do("GET", "/api/meeting/captions?after=0", "", 200), "answer") {
			t.Fatal("caption missing")
		}
		do("GET", "/api/meeting/captions?after=bad", "", 400)
		do("POST", "/api/meeting/leave", "", 200)
		if v := s.Current(); v.State != Ended {
			t.Fatal(v)
		}
	})
}
