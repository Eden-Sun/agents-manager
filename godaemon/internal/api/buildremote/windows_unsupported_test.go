package buildremote

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRemoteCargoRefusesOnWindows(t *testing.T) {
	old := isWindows
	isWindows = true
	defer func() { isWindows = old }()
	handlers := map[string]http.Handler{
		"get":     serve((*Runtime).settings),
		"test":    serve((*Runtime).test),
		"install": serve((*Runtime).install),
		"put":     http.HandlerFunc(putSettings),
	}
	for name, h := range handlers {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/build/remote", strings.NewReader(`{}`)))
			if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "unsupported_on_windows") {
				t.Fatalf("%s: %d %s", name, rec.Code, rec.Body.String())
			}
		})
	}
}
