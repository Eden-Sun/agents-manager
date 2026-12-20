package share

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestShareEnableAndRotateRefuseOnWindows(t *testing.T) {
	old := isWindows
	isWindows = true
	defer func() { isWindows = old }()
	rt := &Runtime{}
	req := httptest.NewRequest(http.MethodPost, "/api/bots/b1/share", strings.NewReader(`{"enabled":true}`))
	req.Header.Set("Content-Type", "application/json")
	_, err := postShare(rt, req, "b1")
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.HTTPStatus() != http.StatusUnprocessableEntity || lc.Body["reason"] != "unsupported_on_windows" {
		t.Fatalf("postShare err = %v", err)
	}
	_, err = postRotate(rt, httptest.NewRequest(http.MethodPost, "/api/bots/b1/share/rotate", nil), "b1")
	if !errors.As(err, &lc) || lc.Body["reason"] != "unsupported_on_windows" {
		t.Fatalf("postRotate err = %v", err)
	}
}
