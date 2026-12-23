package preview

import (
	"net/http"
	"testing"
)

func TestABotWithAWrongTokenCannotReadItsOwnPreview(t *testing.T) {
	up := setup(t, true)
	w := call(http.MethodGet, "/api/bots/b1/preview", "", "X-AM-Bot-Id", "b1", "X-AM-Bot-Token", "not-the-bot-token")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("wrong-token bot reading itself = %d %s", w.Code, w.Body)
	}
	if len(up.Seen()) != 0 {
		t.Fatalf("reached no Go handler: %v", up.Seen())
	}
}

func TestABotReadingAnotherBotsPreviewNamesTheCallerInTheScopeDenial(t *testing.T) {
	up := setup(t, true)
	w := call(http.MethodGet, "/api/bots/b2/preview", "", asBot()...)
	if w.Code != http.StatusForbidden {
		t.Fatalf("bot reading b2 = %d %s", w.Code, w.Body)
	}
	v := jsonBody(t, w)
	if v["error"] != "forbidden" || v["reason"] != "bot_resource_scope" || v["bot_id"] != "b1" {
		t.Fatalf("scope denial shape = %s", w.Body)
	}
	if len(up.Seen()) != 0 {
		t.Fatalf("reached no Go handler: %v", up.Seen())
	}
}
