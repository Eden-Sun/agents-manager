package auth

import (
	"net/http"
	"testing"
)

func TestNoBotTokenReachesTheClaudeInChromeSwitch(t *testing.T) {
	rv := withFleet(newResolverWith(t, exceptionSeed+sharedFleetSeed), "bot-f")
	for id, token := range map[string]string{"bot-a": botToken, "bot-f": "tok-f-0123456789abcdef0123456789"} {
		if rec := call(rv, "PUT", "/api/bots/"+id+"/claude-in-chrome", botHeaders(id, token)); rec.Code != http.StatusForbidden {
			t.Errorf("%s on itself: want 403, got %d %s", id, rec.Code, rec.Body.String())
		}
	}
}
