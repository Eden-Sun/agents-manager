package core

import (
	"net/http"
	"testing"
)

func TestBP6InvalidBotCredentialsCannotBecomeUserPrompts(t *testing.T) {
	e := promptEnv(t)
	for _, tc := range []struct {
		name    string
		headers []string
	}{
		{"wrong_token", []string{"X-AM-Bot-Id", "alfa", "X-AM-Bot-Token", bravoToken}},
		{"id_only", []string{"X-AM-Bot-Id", "alfa"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, ui := range [][]string{nil, asUser} {
				h := append(append([]string(nil), tc.headers...), ui...)
				r := e.do(http.MethodPost, "/api/bots/b/prompt", `{"text":"consult","client_request_id":"bad-credentials"}`, h)
				if r.Code != http.StatusUnauthorized {
					t.Fatalf("with UI=%t: %d %s", len(ui) != 0, r.Code, r.Body)
				}
			}
			e.calls(t, "")
			e.nothingWritten(t)
		})
	}
}
