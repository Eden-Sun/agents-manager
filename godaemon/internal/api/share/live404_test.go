package share

import (
	"errors"
	"net/http"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

type brokenBody struct{}

func (brokenBody) Read([]byte) (int, error) { return 0, errors.New("connection reset") }

func (brokenBody) Close() error { return nil }

func TestAnUnreadableShareBodyIsRefusedLikeAxumInsteadOfAnsweringNotFound(t *testing.T) {
	base := "https://box.tail.ts.net"
	newShareEnv(t, &base)
	deps.Configure(deps.Deps{Live: true, Standalone: true, Upstream: http.NotFoundHandler()})
	t.Cleanup(deps.Reset)
	r := shareRequest(http.MethodPost, "pub", "", "application/json")
	r.Body = brokenBody{}
	code, out := serveJSON(t, serve(postShare), r)
	if code != http.StatusBadRequest || out["message"] != "Failed to buffer the request body: error reading a body from connection" {
		t.Fatalf("code %d body %v", code, out)
	}
}
