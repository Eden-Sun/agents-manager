package deploy

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestDaemonUpdateRefusesOnWindows(t *testing.T) {
	old := isWindows
	isWindows = true
	defer func() { isWindows = old }()
	_, err := postNow(&Runtime{}, auth.Principal{Kind: auth.User}, httptest.NewRequest(http.MethodPost, RouteNow, nil))
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.HTTPStatus() != http.StatusUnprocessableEntity || lc.Body["reason"] != "unsupported_on_windows" {
		t.Fatalf("err = %v", err)
	}
}
