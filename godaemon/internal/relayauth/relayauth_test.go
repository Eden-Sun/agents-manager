package relayauth

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p', '/tmp/p', 'p', 'local', 't');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES
  ('alfa', 'p', 'alfa', 'claude', 'tok-alfa', 't'), ('bravo', 'p', 'bravo', 'claude', 'tok-bravo', 't'),
  ('target', 'p', 'target', 'grok', 'tok-target', 't');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at, deleted_at) VALUES ('gone', 'p', 'gone', 'claude', 'tok-gone', 't', 't');
`

func store(t *testing.T) *db.CoreStore {
	s, _ := testdb.ShadowStore(t, seed)
	return s
}

func send(t *testing.T, s *db.CoreStore, from string, h http.Header) (*Relay, *ports.LcError) {
	t.Helper()
	r, err := Authenticate(context.Background(), s, h, &from, "target")
	if err == nil {
		return r, nil
	}
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		t.Fatal(err)
	}
	return nil, lc
}

func token(v string) http.Header { return http.Header{"X-Am-Bot-Token": {v}} }

func reason(lc *ports.LcError) string {
	if lc == nil || lc.Body == nil {
		return ""
	}
	r, _ := lc.Body["reason"].(string)
	return r
}

func TestAnotherBotsTokenCannotSpeakAsAlfa(t *testing.T) {
	_, lc := send(t, store(t), "alfa", token("tok-bravo"))
	if lc == nil || lc.Kind != ports.LcForbidden || reason(lc) != "relay_from_mismatch" || lc.Body["message"] != mismatchMessage || lc.Body["error"] != "forbidden" {
		t.Fatalf("%+v", lc)
	}
}

func TestNobodyCanClaimToBeTheDaemonOverHTTP(t *testing.T) {
	s := store(t)
	for _, h := range []http.Header{{}, token("tok-alfa")} {
		_, lc := send(t, s, "daemon", h)
		if lc == nil || lc.Kind != ports.LcForbidden || reason(lc) != "relay_from_reserved" || lc.Body["message"] != reservedMessage {
			t.Fatalf("%v: %+v", h, lc)
		}
	}
}

func TestABotWithItsOwnTokenIsAVerifiedRelay(t *testing.T) {
	s := store(t)
	r, lc := send(t, s, "alfa", token("tok-alfa"))
	if lc != nil || r == nil || r.From != "alfa" {
		t.Fatalf("%+v %+v", r, lc)
	}
	h := token(" tok-alfa ")
	h.Set("X-AM-Bot-Id", " alfa ")
	if r, lc := send(t, s, "  alfa\t", h); lc != nil || r.From != "alfa" {
		t.Fatalf("%+v %+v", r, lc)
	}
}

func TestAnUnsignedRelayIsRefused(t *testing.T) {
	_, lc := send(t, store(t), "alfa", http.Header{})
	if lc == nil || lc.Kind != ports.LcForbidden || reason(lc) != "relay_from_token_required" || lc.Body["message"] != requiredMessage {
		t.Fatalf("%+v", lc)
	}
}

func TestAPresentButUnusableTokenIsAMismatchNotAMissingOne(t *testing.T) {
	s := store(t)
	for _, raw := range []string{"", "   ", "\xff\xfe", "tok-alfa\x01", "tok-alfa\xc3\xa9"} {
		_, lc := send(t, s, "alfa", token(raw))
		if reason(lc) != "relay_from_mismatch" {
			t.Fatalf("%q: %+v", raw, lc)
		}
	}
}

func TestAnIDHeaderThatIsNotTheClaimIsAMismatch(t *testing.T) {
	s := store(t)
	for _, id := range []string{"bravo", "", "alf\xffa"} {
		h := token("tok-alfa")
		h["X-Am-Bot-Id"] = []string{id}
		if _, lc := send(t, s, "alfa", h); reason(lc) != "relay_from_mismatch" {
			t.Fatalf("%q: %+v", id, lc)
		}
	}
	h := http.Header{"X-Am-Bot-Id": {"alfa", "bravo"}, "X-Am-Bot-Token": {"tok-alfa", "tok-bravo"}}
	if r, lc := send(t, s, "alfa", h); lc != nil || r.From != "alfa" {
		t.Fatalf("first value wins like HeaderMap::get: %+v %+v", r, lc)
	}
}

func TestAPaddedIDHeaderForTheClaimedBotPasses(t *testing.T) {
	h := token("tok-alfa")
	h["X-Am-Bot-Id"] = []string{" alfa "}
	if r, lc := send(t, store(t), "alfa", h); lc != nil || r.From != "alfa" {
		t.Fatalf("%+v %+v", r, lc)
	}
}

func TestALookupFailureIsUpstreamAndNeverVerified(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	from := "alfa"
	r, err := Authenticate(ctx, store(t), token("tok-alfa"), &from, "target")
	var lc *ports.LcError
	if r != nil || !errors.As(err, &lc) || lc.Kind != ports.LcUpstream {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestAWrongTokenNeverRevealsWhetherTheBotExists(t *testing.T) {
	s := store(t)
	for _, from := range []string{"alfa", "01MNOSUCHBOTIDATALL0000000", "gone"} {
		if _, lc := send(t, s, from, token("tok-bravo")); lc == nil || lc.Kind != ports.LcForbidden || reason(lc) != "relay_from_mismatch" {
			t.Fatalf("%s: %+v", from, lc)
		}
	}
	if _, lc := send(t, s, "gone", token("tok-gone")); reason(lc) != "relay_from_mismatch" {
		t.Fatalf("a deleted bot's own token: %+v", lc)
	}
	_, lc := send(t, s, "01MNOSUCHBOTIDATALL0000000", http.Header{})
	if lc == nil || lc.Kind != ports.LcBad || lc.Message != "relay_from must be a live bot id or `daemon`" {
		t.Fatalf("%+v", lc)
	}
}

func TestABotCannotRelayAMessageToItself(t *testing.T) {
	s := store(t)
	for _, h := range []http.Header{{}, token("tok-target")} {
		_, lc := send(t, s, "target", h)
		if lc == nil || lc.Kind != ports.LcBadValue || reason(lc) != "relay_self" || lc.Body["message"] != selfMessage || lc.Body["relay_from"] != "target" || lc.Body["error"] != "bad_request" {
			t.Fatalf("%+v", lc)
		}
	}
	if r, lc := send(t, s, "bravo", token("tok-bravo")); lc != nil || r.From != "bravo" {
		t.Fatalf("%+v", lc)
	}
}

func TestAnOmittedOrBlankClaimIsTheUserThemself(t *testing.T) {
	s := store(t)
	if r, err := Authenticate(context.Background(), s, token("tok-alfa"), nil, "target"); r != nil || err != nil {
		t.Fatal(r, err)
	}
	if r, lc := send(t, s, " \t ", token("x")); r != nil || lc != nil {
		t.Fatal(r, lc)
	}
}

func TestMessagesAreRustsWordForWord(t *testing.T) {
	src, err := os.ReadFile("../../../crates/am-supervisor/src/relay_auth.rs")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{reservedMessage, selfMessage, requiredMessage, mismatchMessage, "relay_from must be a live bot id or `{}`"} {
		if !strings.Contains(string(src), m) {
			t.Fatalf("relay_auth.rs no longer has %q", m)
		}
	}
}
