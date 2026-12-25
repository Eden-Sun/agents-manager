package ws

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coder/websocket"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/wsticket"
)

func TestTicketOpensTheSocketAndIsSingleUse(t *testing.T) {
	store := wsticket.New()
	r := newRig(t, Options{Tickets: store})
	id, err := store.Mint(wsticket.Binding{Purpose: wsticket.PurposeWS}, "user", "", "test-token")
	if err != nil {
		t.Fatal(err)
	}
	conn, _, err := websocket.Dial(ctxT(t), r.url+"/ws?ticket="+id, nil)
	if err != nil {
		t.Fatalf("dial with ticket: %v", err)
	}
	conn.SetReadLimit(-1)
	t.Cleanup(func() { _ = conn.CloseNow() })
	eventually(t, "subscribed", func() bool { return r.bus.Listeners() == 1 })
	r.emit(t, "ticket-ok")
	if f := read(t, conn); f.Data.Mark != "ticket-ok" {
		t.Fatalf("frame = %+v", f)
	}
	if _, _, err := websocket.Dial(ctxT(t), r.url+"/ws?ticket="+id, nil); err == nil {
		t.Fatal("second dial with the same ticket succeeded")
	}
}

func TestTicketsArePurposeBoundAtTheSocket(t *testing.T) {
	store := wsticket.New()
	r := newRig(t, Options{Tickets: store})
	id, err := store.Mint(wsticket.Binding{Purpose: wsticket.PurposeVoice, BotID: "bot-1"}, "user", "", "test-token")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := websocket.Dial(ctxT(t), r.url+"/ws?ticket="+id, nil); err == nil {
		t.Fatal("voice ticket opened /ws")
	}
	id, err = store.Mint(wsticket.Binding{Purpose: wsticket.PurposeWS}, "user", "", "wrong-token")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := websocket.Dial(ctxT(t), r.url+"/ws?ticket="+id, nil); err == nil {
		t.Fatal("ticket minted against a rotated-out token opened /ws")
	}
}

func TestShellTicketOpensOnlyItsPaneStream(t *testing.T) {
	store := wsticket.New()
	r := newStreamRig(t, Options{Tickets: store})
	id, err := store.Mint(wsticket.Binding{Purpose: wsticket.PurposeShell, Host: "local", PaneID: "w1:p1"}, "user", "", "test-token")
	if err != nil {
		t.Fatal(err)
	}
	conn, _, err := websocket.Dial(ctxT(t), r.url+"/api/hosts/local/shells/w1:p1/stream?ticket="+id, nil)
	if err != nil {
		t.Fatalf("dial shell stream with ticket: %v", err)
	}
	conn.SetReadLimit(-1)
	t.Cleanup(func() { _ = conn.CloseNow() })
	_ = readText(t, conn)

	id, err = store.Mint(wsticket.Binding{Purpose: wsticket.PurposeShell, Host: "local", PaneID: "w1:p1"}, "user", "", "test-token")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := websocket.Dial(ctxT(t), r.url+"/api/hosts/local/shells/w1:other/stream?ticket="+id, nil); err == nil {
		t.Fatal("shell ticket opened another pane's stream")
	}
}

func TestMintTicketHandler(t *testing.T) {
	store := wsticket.New()
	r := newRig(t, Options{Tickets: store})
	handler := auth.Middleware(auth.Resolver{UIToken: auth.Fixed("test-token")})(
		http.HandlerFunc(r.h.ServeMintTicket))

	call := func(body string, header bool) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/ws-tickets", strings.NewReader(body))
		if header {
			req.Header.Set("X-AM-Token", "test-token")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	rec := call(`{"purpose":"ws"}`, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("mint ws: status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Ticket        string `json:"ticket"`
		ExpiresInSecs int    `json:"expires_in_secs"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Ticket == "" || out.ExpiresInSecs != 30 {
		t.Fatalf("mint response = %+v", out)
	}
	if _, ok := store.Redeem(out.Ticket, wsticket.Binding{Purpose: wsticket.PurposeWS}); !ok {
		t.Fatal("minted ticket does not redeem")
	}

	if rec := call(`{"purpose":"bogus"}`, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad purpose: status = %d, want 400", rec.Code)
	}
	if rec := call(`{"purpose":"shell","host":"local"}`, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("shell without pane: status = %d, want 400", rec.Code)
	}
	if rec := call(`{"purpose":"ws"}`, false); rec.Code == http.StatusOK {
		t.Fatal("mint without credentials succeeded")
	}
}
