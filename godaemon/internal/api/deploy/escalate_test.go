package deploy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
)

func escalateRequest(body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/api/deploy/wait/escalate", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	return r
}

func TestACallIsOnlyInterruptedWhenTheBodySaysSo(t *testing.T) {
	for body, want := range map[string]bool{
		`{"id":"w"}`:                        false,
		`{"id":"w","interrupt_call":false}`: false,
		`{"id":"w","interrupt_call":true}`:  true,
	} {
		var in escalateIn
		if err := decoded(axumjson.Read(escalateRequest(body), &in)); err != nil {
			t.Fatal(body, err)
		}
		if in.ID != "w" || in.InterruptCall != want {
			t.Fatalf("%s = %+v", body, in)
		}
	}
	if _, err := postEscalate(&Runtime{}, auth.Principal{Kind: auth.Bot}, escalateRequest(`{"id":"w","interrupt_call":true}`)); err == nil {
		t.Fatal("a bot must not be able to interrupt a call")
	}
}
