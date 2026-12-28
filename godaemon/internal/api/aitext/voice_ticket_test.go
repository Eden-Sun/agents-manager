package aitext

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/wsticket"
)

func TestVoiceLiveAcceptsTicketBoundToTheBotAndRefusesQueryToken(t *testing.T) {
	store := wsticket.New()
	deps.Configure(deps.Deps{UIToken: auth.Fixed("tok"), WSTickets: store})
	defer deps.Reset()

	mk := func(query string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7788/api/bots/bot-1/voice/live?"+query, nil)
		r.SetPathValue("id", "bot-1")
		return r
	}
	id, err := store.Mint(wsticket.Binding{Purpose: wsticket.PurposeVoice, BotID: "bot-1"}, "user", "", "tok")
	if err != nil {
		t.Fatal(err)
	}
	if !voiceLiveTokenOK(mk("ticket="+id), nil) {
		t.Fatal("voice ticket for the bot was rejected")
	}
	if voiceLiveTokenOK(mk("ticket="+id), nil) {
		t.Fatal("voice ticket redeemed twice")
	}
	id, err = store.Mint(wsticket.Binding{Purpose: wsticket.PurposeVoice, BotID: "bot-2"}, "user", "", "tok")
	if err != nil {
		t.Fatal(err)
	}
	if voiceLiveTokenOK(mk("ticket="+id), nil) {
		t.Fatal("voice ticket for another bot was accepted")
	}
	if voiceLiveTokenOK(mk("token=tok"), nil) {
		t.Fatal("query ?token= was accepted")
	}
	if voiceLiveTokenOK(mk("token=nope"), nil) {
		t.Fatal("wrong token accepted")
	}
}
