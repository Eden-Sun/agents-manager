package hostherdr

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestHerdrUpdateRefusesOnWindows(t *testing.T) {
	old := isWindows
	isWindows = true
	defer func() { isWindows = old }()
	var gotErr error
	h := auth.Middleware(auth.Resolver{UIToken: auth.Fixed("test-token")})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _, gotErr = postHerdrUpdate(&Runtime{}, r)
	}))
	req := httptest.NewRequest(http.MethodPost, "/api/hosts/local/herdr-update", strings.NewReader(`{}`))
	req.Header.Set("X-AM-Token", "test-token")
	req.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(httptest.NewRecorder(), req)
	var lc *ports.LcError
	if !errors.As(gotErr, &lc) || lc.HTTPStatus() != http.StatusUnprocessableEntity || lc.Body["reason"] != "unsupported_on_windows" {
		t.Fatalf("err = %v", gotErr)
	}
}
