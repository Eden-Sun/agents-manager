package supapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

var unusableBotHeaders = []string{"", "   ", "\xffpatrol", "patrol\x01", "patrol\x7f", "patrol\u00a0", "巡檢"}

func TestABlankOrNonASCIIBotHeaderIsAPresentEmptyProofNeverAMissingOne(t *testing.T) {
	e := newEnv(t)
	for raw, want := range map[string]string{
		"":             "",
		"   ":          "   ",
		"\xffpatrol":   "",
		"patrol\x01":   "",
		"patrol\x7f":   "",
		"patrol\u00a0": "",
		"\u3000patrol": "",
		"巡檢":           "",
		"patrol~":      "patrol~",
		"\tpatrol ":    "\tpatrol ",
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("X-AM-Bot-Id", raw)
		r.Header.Set("X-AM-Bot-Token", raw)
		p := proofOf(r)
		if p.BotIDHeader == nil || p.TokenHeader == nil {
			t.Fatalf("header %q present must give a non-nil proof field", raw)
		}
		if *p.BotIDHeader != want || *p.TokenHeader != want {
			t.Fatalf("header %q: want proof %q, got id %q token %q", raw, want, *p.BotIDHeader, *p.TokenHeader)
		}
		id, err := responder.VerifiedBotID(e.ctx, e.store, p)
		if id != nil || err == nil {
			t.Fatalf("header %q must be refused, not treated as no identity (id=%v err=%v)", raw, id, err)
		}
	}
	absent := proofOf(httptest.NewRequest(http.MethodGet, "/", nil))
	if absent.BotIDHeader != nil || absent.TokenHeader != nil {
		t.Fatal("an absent header is the only nil")
	}
	if id, err := responder.VerifiedBotID(e.ctx, e.store, absent); id != nil || err != nil {
		t.Fatalf("no header is the user path: id=%v err=%v", id, err)
	}
}

func TestAnUnprovableBotHeaderCannotAckAsTheUser(t *testing.T) {
	e := newEnv(t)
	id, _, err := supervisorinbox.PushInbox(e.ctx, e.store, "k-ack", "health_changed", nil, nil, nil, map[string]any{"x": 1})
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range unusableBotHeaders {
		h := http.Header{}
		h.Set("X-AM-Bot-Id", raw)
		h.Set("X-AM-Bot-Token", "tok")
		_, err := e.call(postInboxAck, http.MethodPost, "/api/supervisor/inbox/"+id+"/ack", h, nil)
		wantLc(t, err, ports.LcForbidden, "bot_proof_mismatch")
	}
	if state := e.scalarString("SELECT state FROM supervisor_inbox WHERE id=?", id); state == "handled" {
		t.Fatal("a refused proof must not ack anything")
	}
	if e.emits.count() != 0 {
		t.Fatal("a refused proof must not emit")
	}
}

func TestAnInboxRoleThatDoesNotParseIsRefused(t *testing.T) {
	e := newEnv(t)
	for _, role := range []string{"bogus", "PATROL", "patrol%20", "manager"} {
		_, err := e.call(getInbox, http.MethodGet, "/api/supervisor/inbox?role="+role, nil, nil)
		if role == "patrol%20" {
			if err != nil {
				t.Fatalf("role %q trims to patrol: %v", role, err)
			}
			continue
		}
		wantLc(t, err, ports.LcBad, "")
	}
	if _, err := e.call(getInbox, http.MethodGet, "/api/supervisor/inbox?role=responder", nil, nil); err != nil {
		t.Fatal(err)
	}
}
