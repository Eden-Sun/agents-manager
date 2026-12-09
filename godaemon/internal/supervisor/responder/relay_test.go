package responder

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type fakeBots struct {
	bots map[string]BotRecord
	err  error
}

func (f fakeBots) BotByID(_ context.Context, id string) (BotRecord, bool, error) {
	if f.err != nil {
		return BotRecord{}, false, f.err
	}
	b, ok := f.bots[id]
	return b, ok, nil
}

var relayBots = fakeBots{bots: map[string]BotRecord{
	"alfa":   {ID: "alfa", HookToken: "tok-alfa"},
	"bravo":  {ID: "bravo", HookToken: "tok-bravo"},
	"target": {ID: "target", HookToken: "tok-target"},
	"gone":   {ID: "gone", HookToken: "tok-gone", Deleted: true},
}}

func ptr(s string) *string { return &s }

func claims(from string, token *string) RelayClaims {
	return RelayClaims{Claimed: ptr(from), Target: "target", TokenHeader: token}
}

func reasonOf(t *testing.T, err error) (ports.LcErrorKind, string) {
	t.Helper()
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		t.Fatalf("want *ports.LcError, got %T %v", err, err)
	}
	r, _ := lc.Body["reason"].(string)
	return lc.Kind, r
}

func TestAnotherBotsTokenCannotSpeakAsAlfa(t *testing.T) {
	_, err := Authenticate(context.Background(), relayBots, claims("alfa", ptr("tok-bravo")))
	kind, reason := reasonOf(t, err)
	if kind != ports.LcForbidden || reason != "relay_from_mismatch" {
		t.Fatalf("got %v %q", kind, reason)
	}
}

func TestNobodyCanClaimToBeTheDaemonOverHTTP(t *testing.T) {
	for _, tok := range []*string{nil, ptr("tok-alfa")} {
		_, err := Authenticate(context.Background(), relayBots, claims(DaemonSender, tok))
		if _, reason := reasonOf(t, err); reason != "relay_from_reserved" {
			t.Fatalf("token %v: reason %q", tok, reason)
		}
	}
}

func TestABotWithItsOwnTokenIsAVerifiedRelay(t *testing.T) {
	from, err := Authenticate(context.Background(), relayBots, claims("alfa", ptr("tok-alfa")))
	if err != nil {
		t.Fatal(err)
	}
	if from == nil || *from != "alfa" {
		t.Fatalf("from = %v", from)
	}
}

func TestAnUnsignedRelayIsRefused(t *testing.T) {
	_, err := Authenticate(context.Background(), relayBots, claims("alfa", nil))
	if kind, reason := reasonOf(t, err); kind != ports.LcForbidden || reason != "relay_from_token_required" {
		t.Fatalf("got %v %q", kind, reason)
	}
}

func TestAPresentButUnusableTokenIsAMismatchNotAMissingOne(t *testing.T) {
	for _, raw := range []string{"", "   "} {
		_, err := Authenticate(context.Background(), relayBots, claims("alfa", ptr(raw)))
		if _, reason := reasonOf(t, err); reason != "relay_from_mismatch" {
			t.Fatalf("token %q: reason %q", raw, reason)
		}
	}
}

func TestAWrongTokenNeverRevealsWhetherTheBotExists(t *testing.T) {
	for _, from := range []string{"alfa", "01MNOSUCHBOTIDATALL0000000", "gone"} {
		_, err := Authenticate(context.Background(), relayBots, claims(from, ptr("tok-bravo")))
		if kind, reason := reasonOf(t, err); kind != ports.LcForbidden || reason != "relay_from_mismatch" {
			t.Fatalf("%s: got %v %q", from, kind, reason)
		}
	}
	_, err := Authenticate(context.Background(), relayBots, claims("01MNOSUCHBOTIDATALL0000000", nil))
	if kind, _ := reasonOf(t, err); kind != ports.LcBad {
		t.Fatalf("absent bot without a token: kind %v", kind)
	}
}

func TestADeletedBotCannotRelayEvenWithItsOwnToken(t *testing.T) {
	_, err := Authenticate(context.Background(), relayBots, claims("gone", ptr("tok-gone")))
	if _, reason := reasonOf(t, err); reason != "relay_from_mismatch" {
		t.Fatalf("reason %q", reason)
	}
}

func TestABotCannotRelayAMessageToItself(t *testing.T) {
	for _, tok := range []*string{nil, ptr("tok-target")} {
		c := RelayClaims{Claimed: ptr("target"), Target: "target", TokenHeader: tok}
		_, err := Authenticate(context.Background(), relayBots, c)
		if kind, reason := reasonOf(t, err); kind != ports.LcBadValue || reason != "relay_self" {
			t.Fatalf("token %v: got %v %q", tok, kind, reason)
		}
	}
	from, err := Authenticate(context.Background(), relayBots, claims("bravo", ptr("tok-bravo")))
	if err != nil || from == nil || *from != "bravo" {
		t.Fatalf("other bot: %v %v", from, err)
	}
}

func TestTheBotIDHeaderMustBeTheClaimedBot(t *testing.T) {
	c := claims("alfa", ptr("tok-alfa"))
	c.BotIDHeader = ptr("bravo")
	_, err := Authenticate(context.Background(), relayBots, c)
	if _, reason := reasonOf(t, err); reason != "relay_from_mismatch" {
		t.Fatalf("reason %q", reason)
	}
	c.BotIDHeader = ptr(" alfa ")
	if _, err := Authenticate(context.Background(), relayBots, c); err != nil {
		t.Fatalf("trimmed matching id: %v", err)
	}
	c.BotIDHeader = ptr("")
	if _, err := Authenticate(context.Background(), relayBots, c); err == nil {
		t.Fatal("an unusable bot id header must not pass")
	}
}

func TestNoClaimMeansTheUserPrincipal(t *testing.T) {
	for _, c := range []RelayClaims{{Target: "target"}, {Claimed: ptr(" \t "), Target: "target"}} {
		from, err := Authenticate(context.Background(), relayBots, c)
		if err != nil || from != nil {
			t.Fatalf("got %v %v", from, err)
		}
	}
}

func TestALookupFailureIsUpstreamAndNeverVerified(t *testing.T) {
	boom := errors.New("db down")
	_, err := Authenticate(context.Background(), fakeBots{err: boom}, claims("alfa", ptr("tok-alfa")))
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcUpstream || !errors.Is(lc.Cause, boom) {
		t.Fatalf("got %v", err)
	}
}
