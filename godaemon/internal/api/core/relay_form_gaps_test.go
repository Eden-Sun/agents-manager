package core

import (
	"net/http"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestRelayFormAcceptsParametersAfterTheMediaType(t *testing.T) {
	g := newRelayRig(t, ports.ModeLive)
	before := len(g.up.Seen())
	w := formPost("/relay/pane", formType+"; charset=utf-8", "bot_id=b1&pane_id=w1-8", tok("tok-b1"))
	if w.Code != http.StatusOK || w.Body.String() != `{"pane_id":"w1-8","purpose":""}` || len(g.up.Seen()) != before {
		t.Fatalf("axum matches the media type as a prefix, so parameters are accepted: %d %s hits %d", w.Code, w.Body, len(g.up.Seen())-before)
	}
}

func TestRelayFormRejectsADuplicatedFieldOnAnnounceAndSpawnBegin(t *testing.T) {
	g := newRelayRig(t, ports.ModeLive)
	for _, c := range []struct{ path, body, want string }{
		{"/relay/announce", "bot_id=b1&to_agent=bot:b2&text=a&text=b", "Failed to deserialize form body: duplicate field `text`"},
		{"/relay/spawn/begin", "bot_id=b1&bot_id=b2&purpose=pane", "Failed to deserialize form body: duplicate field `bot_id`"},
	} {
		before := len(g.up.Seen())
		w := formPost(c.path, formType, c.body, tok("tok-b1"))
		if w.Code != http.StatusUnprocessableEntity || w.Body.String() != c.want || len(g.up.Seen()) != before {
			t.Errorf("%s %q: got %d %s hits %d, want 422 %s", c.path, c.body, w.Code, w.Body, len(g.up.Seen())-before, c.want)
		}
	}
}

func TestRelayFormEmptyStringsFollowRust(t *testing.T) {
	g := newRelayRig(t, ports.ModeLive)
	for _, c := range []struct {
		name, body string
		h          http.Header
		code       int
		want       string
	}{
		{"empty bot id is an unknown bot", "bot_id=&pane_id=w1-8", tok("tok-b1"), http.StatusUnauthorized, `{"error":"unknown bot or bad token"}`},
		{"empty pane id is accepted and recorded nowhere", "bot_id=b1&pane_id=", tok("tok-b1"), http.StatusOK, `{"pane_id":"","purpose":""}`},
		{"empty purpose is kept as empty", "bot_id=b1&pane_id=w1-8&purpose=", tok("tok-b1"), http.StatusOK, `{"pane_id":"w1-8","purpose":""}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			before := len(g.up.Seen())
			w := formPost("/relay/pane", formType, c.body, c.h)
			if w.Code != c.code || w.Body.String() != c.want || len(g.up.Seen()) != before {
				t.Fatalf("got %d %s hits %d, want %d %s", w.Code, w.Body, len(g.up.Seen())-before, c.code, c.want)
			}
		})
	}
}
