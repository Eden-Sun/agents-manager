package hostupdate

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCLIUpdateRefusesOnWindows(t *testing.T) {
	old := isWindows
	isWindows = true
	defer func() { isWindows = old }()
	rec := httptest.NewRecorder()
	postCLIUpdate(rec, httptest.NewRequest(http.MethodPost, "/api/hosts/local/cli-update", strings.NewReader(`{"kind":"claude"}`)))
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "unsupported_on_windows") {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}
