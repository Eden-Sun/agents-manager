package c1

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/routes"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

func TestLiveDBErrorsAnswerRustsUpstreamErrorInsteadOfForwarding(t *testing.T) {
	dir, ro := testdb.Fresh(t, seed(""))
	sp := &spy{}
	t.Cleanup(deps.Reset)
	deps.Configure(deps.Deps{DB: ro, DataDir: dir, UIToken: auth.Fixed(uiTok), Upstream: sp, Standalone: true, Live: true})
	h := routes.Handler(sp)
	if err := ro.Close(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/release-triage", "/api/messages/m1/translate-record"} {
		rec := get(h, path, user)
		if rec.Code != http.StatusBadGateway || !strings.HasPrefix(rec.Body.String(), `{"error":"upstream","message":`) {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
	}
	if sp.hits != 0 {
		t.Fatalf("live forwarded %d requests", sp.hits)
	}
}
