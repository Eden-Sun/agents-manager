package hostcrud

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHostCreateAndReconnectRefuseOnWindows(t *testing.T) {
	old := isWindows
	isWindows = true
	defer func() { isWindows = old }()
	h := &Handlers{}
	rec := httptest.NewRecorder()
	h.create(rec, httptest.NewRequest(http.MethodPost, "/api/hosts", strings.NewReader(`{"name":"far","ssh":"user@example.invalid"}`)))
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "unsupported_on_windows") {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/hosts/far/reconnect", nil)
	req.SetPathValue("name", "far")
	h.reconnect(rec, req)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "unsupported_on_windows") {
		t.Fatalf("reconnect: %d %s", rec.Code, rec.Body.String())
	}
}
