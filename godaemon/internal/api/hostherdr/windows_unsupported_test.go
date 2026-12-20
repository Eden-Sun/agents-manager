package hostherdr

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestHerdrUpdateRefusesOnWindows(t *testing.T) {
	old := isWindows
	isWindows = true
	defer func() { isWindows = old }()
	_, _, err := postHerdrUpdate(&Runtime{}, httptest.NewRequest(http.MethodPost, "/api/hosts/local/herdr-update", nil))
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.HTTPStatus() != http.StatusUnprocessableEntity || lc.Body["reason"] != "unsupported_on_windows" {
		t.Fatalf("err = %v", err)
	}
}
