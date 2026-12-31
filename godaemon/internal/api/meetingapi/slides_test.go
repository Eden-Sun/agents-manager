package meetingapi

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/meeting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

type noPhone struct{ meeting.Phone }
type noJoiner struct{ meeting.Joiner }

func TestStagedSlideRoutesWhoMayDoWhat(t *testing.T) {
	_, ro := testdb.Fresh(t, `
 INSERT INTO projects (id,path,label,created_at) VALUES ('p','/tmp/p','P',CURRENT_TIMESTAMP);
 INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('lead','p','lead','claude','token-lead',CURRENT_TIMESTAMP);
 INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('expert','p','expert','claude','token-expert',CURRENT_TIMESTAMP);
 INSERT INTO bots (id,project_id,name,kind,hook_token,created_at) VALUES ('worker','p','worker','claude','token-worker',CURRENT_TIMESTAMP);`)
	deps.Configure(deps.Deps{DB: ro, Live: true, Upstream: http.NotFoundHandler(), UIToken: auth.Fixed("test-user")})
	s, err := meeting.New(t.Context(), meeting.Config{Phone: noPhone{}, Joiner: noJoiner{}, Calls: &voicecall.Service{}, Dir: t.TempDir(), Slides: true,
		Entry:    func(_ context.Context, bot string) bool { return bot == "lead" || bot == "expert" },
		Eligible: func(context.Context, string) bool { return true },
		Emit:     func(context.Context, string, any) error { return nil },
		Project:  func() string { return "p" },
		Member:   func(_ context.Context, bot string) (string, string, error) { return "p", bot, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	Configure(s)
	t.Cleanup(func() { deps.Reset(); Configure(nil) })
	h := routes.Handler(http.NotFoundHandler())
	var picture bytes.Buffer
	_ = png.Encode(&picture, image.NewGray(image.Rect(0, 0, 2, 2)))
	var last []byte
	call := func(method, path, bot string, body []byte) int {
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "image/png")
		if bot == "" {
			req.Header.Set("X-AM-Token", "test-user")
		} else {
			req.Header.Set("X-AM-Bot-Id", bot)
			req.Header.Set("X-AM-Bot-Token", "token-"+bot)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		last = w.Body.Bytes()
		return w.Code
	}
	const list, file = "/api/meeting/staged-slides", "/api/meeting/staged-slides/file"
	put := func(bot, as string, body []byte) int {
		return call("PUT", "/api/bots/"+bot+"/meeting/slides", as, body)
	}
	download := func() int {
		call("GET", list, "", nil)
		var v struct{ Staged struct{ ID string } }
		_ = json.Unmarshal(last, &v)
		return call("GET", file+"?id="+v.Staged.ID, "", nil)
	}
	for _, c := range []struct {
		what      string
		got, want int
	}{
		{"manager", put("lead", "lead", picture.Bytes()), 200},
		{"another entry bot", put("expert", "expert", picture.Bytes()), 409},
		{"not an entry bot", put("worker", "worker", picture.Bytes()), 403},
		{"for another bot", put("lead", "expert", picture.Bytes()), 403},
		{"the user", put("lead", "", picture.Bytes()), 403},
		{"over 50 MiB", put("lead", "lead", make([]byte, 50<<20+1)), 413},
		{"over 50 MiB from a bot that may not stage", put("worker", "worker", make([]byte, 50<<20+1)), 403},
		{"bot reads", call("GET", list, "lead", nil), 403},
		{"bot downloads", call("GET", file, "lead", nil), 403},
		{"bot removes", call("DELETE", list, "lead", nil), 403},
		{"user reads", call("GET", list, "", nil), 200},
		{"user downloads without an id", call("GET", file, "", nil), 409},
		{"user removes", call("DELETE", list, "", nil), 200},
		{"specialist", put("expert", "expert", picture.Bytes()), 200},
	} {
		if c.got != c.want {
			t.Errorf("%s = %d, want %d", c.what, c.got, c.want)
		}
	}
	if got := download(); got != 200 {
		t.Error("user downloads the shown deck", got)
	}
}
