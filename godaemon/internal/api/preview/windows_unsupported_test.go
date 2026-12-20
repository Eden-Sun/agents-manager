package preview

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPreviewHandlersRefuseOnWindows(t *testing.T) {
	old := isWindows
	isWindows = true
	defer func() { isWindows = old }()
	for name, h := range map[string]http.HandlerFunc{
		"get":    serveGet,
		"start":  serveStart,
		"stop":   serveStop,
		"ticket": serveTicket,
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h(rec, httptest.NewRequest(http.MethodPost, "/api/bots/b1/preview", nil))
			if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "unsupported_on_windows") {
				t.Fatalf("%s: %d %s", name, rec.Code, rec.Body.String())
			}
		})
	}
}
