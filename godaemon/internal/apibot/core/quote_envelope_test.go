package core

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type foreignRequest struct{}

func (foreignRequest) Hash() string  { return "h" }
func (foreignRequest) Speed() string { return "standard" }
func (foreignRequest) Model() string { return config.APIBotModel }

func quoteMessages() []Message {
	return []Message{{Role: "user", Content: "hi"}}
}

func TestRequestEnvelopeWireIsTheCanonicalBodyAndHashIsItsSHA256(t *testing.T) {
	opts := DefaultOptions()
	env, err := NewRequestEnvelope(opts, "system", quoteMessages())
	if err != nil {
		t.Fatal(err)
	}
	want, err := serdejson.MarshalSorted(Request(opts, "system", quoteMessages()))
	if err != nil {
		t.Fatal(err)
	}
	if string(env.Wire()) != string(want) {
		t.Fatalf("wire differs from the canonical body:\n%s\n%s", env.Wire(), want)
	}
	sum := sha256.Sum256(want)
	if env.Hash() != hex.EncodeToString(sum[:]) {
		t.Fatalf("hash = %s, want sha256 of the wire", env.Hash())
	}
	if env.Encoded().Hash() != env.Hash() || env.BetaHeader() != BetaHeader(opts, quoteMessages()) {
		t.Fatal("encoded view disagrees with the envelope accessors")
	}
}

func TestTheSameInputsGiveTheSameHashAndAnotherModelDoesNot(t *testing.T) {
	a, err := NewRequestEnvelope(DefaultOptions(), "system", quoteMessages())
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewRequestEnvelope(DefaultOptions(), "system", quoteMessages())
	if err != nil {
		t.Fatal(err)
	}
	if a.Hash() != b.Hash() {
		t.Fatal("identical inputs must hash the same")
	}
	other := DefaultOptions()
	other.Model = config.APIBotFableModel
	c, err := NewRequestEnvelope(other, "system", quoteMessages())
	if err != nil {
		t.Fatal(err)
	}
	if a.Hash() == c.Hash() {
		t.Fatal("a different model must change the hash")
	}
}

func TestEmptyMessagesAndUnsupportedModelAreInvalidRequests(t *testing.T) {
	if _, err := NewRequestEnvelope(DefaultOptions(), "system", nil); !errors.Is(err, &QuoteError{Kind: QuoteInvalidRequest}) {
		t.Fatalf("empty messages: %v", err)
	}
	bad := DefaultOptions()
	bad.Model = "not-a-model"
	if _, err := NewRequestEnvelope(bad, "system", quoteMessages()); !errors.Is(err, &QuoteError{Kind: QuoteInvalidRequest}) {
		t.Fatalf("unsupported model: %v", err)
	}
}

func TestSpeedFollowsTheFastFlagAndModelIsTheOptionsModel(t *testing.T) {
	opts := DefaultOptions()
	opts.Model = config.APIBotOpus55Model
	opts.Fast = true
	env, err := NewRequestEnvelope(opts, "system", quoteMessages())
	if err != nil {
		t.Fatal(err)
	}
	if env.Speed() != "fast" || env.Model() != opts.Model {
		t.Fatalf("speed=%s model=%s", env.Speed(), env.Model())
	}
}

func TestCallerInputChangesDoNotReachTheEnvelope(t *testing.T) {
	content := map[string]any{"type": "text", "text": "hi"}
	system := map[string]any{"type": "text", "text": "sys"}
	messages := []Message{{Role: "user", Content: []any{content}}}
	env, err := NewRequestEnvelope(DefaultOptions(), system, messages)
	if err != nil {
		t.Fatal(err)
	}
	wire0 := env.Wire()
	hash0 := env.Hash()

	content["text"] = "changed"
	system["text"] = "changed"
	messages[0].Role = "assistant"
	messages[0].Content.([]any)[0] = "replaced"

	if string(env.Wire()) != string(wire0) {
		t.Fatal("wire changed after the caller mutated its inputs")
	}
	if env.Hash() != hash0 {
		t.Fatal("hash changed after the caller mutated its inputs")
	}
}

func TestBodyIsAFreshCopyAndCannotReachTheEnvelope(t *testing.T) {
	env, err := NewRequestEnvelope(DefaultOptions(), "system", quoteMessages())
	if err != nil {
		t.Fatal(err)
	}
	wire0 := env.Wire()
	hash0 := env.Hash()

	first, err := env.Body()
	if err != nil {
		t.Fatal(err)
	}
	first["model"] = "tampered"
	first["messages"] = nil
	first["tools"].([]any)[0] = "tampered"
	first["injected"] = true

	second, err := env.Body()
	if err != nil {
		t.Fatal(err)
	}
	if second["model"] != DefaultOptions().Model {
		t.Fatalf("model = %v, want the original", second["model"])
	}
	if _, ok := second["injected"]; ok {
		t.Fatal("a mutation of Body() leaked into a later Body()")
	}
	if string(env.Wire()) != string(wire0) || env.Hash() != hash0 {
		t.Fatal("mutating Body() changed the wire or hash")
	}

	w := env.Wire()
	w[0] = 'X'
	if string(env.Wire()) != string(wire0) {
		t.Fatal("mutating the Wire() slice changed the envelope")
	}
}

func TestRequestEnvelopeOfRejectsForeignRequests(t *testing.T) {
	if _, err := RequestEnvelopeOf(foreignRequest{}); !errors.Is(err, &QuoteError{Kind: QuoteInvalidRequest}) {
		t.Fatalf("foreign request: %v", err)
	}
	env, err := NewRequestEnvelope(DefaultOptions(), "system", quoteMessages())
	if err != nil {
		t.Fatal(err)
	}
	if got, err := RequestEnvelopeOf(env); err != nil || got != env {
		t.Fatalf("own request: %v", err)
	}
}

func TestFailClosedRefusesReservationAndSettlementWithoutTouchingTheRequest(t *testing.T) {
	var p QuoteProvider = FailClosed{}
	env, err := NewRequestEnvelope(DefaultOptions(), "system", quoteMessages())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Reserve(env); !errors.Is(err, &QuoteError{Kind: QuoteUnapproved}) {
		t.Fatalf("reserve: %v", err)
	}
	if _, err := p.Settle(env, Response{}); !errors.Is(err, &QuoteError{Kind: QuoteUnapproved}) {
		t.Fatalf("settle: %v", err)
	}
}

func TestEnvelopeLogsCarryNoPromptText(t *testing.T) {
	const secret = "SECRET-ENVELOPE-PROMPT-940"
	env, err := NewRequestEnvelope(DefaultOptions(), "system", []Message{{Role: "user", Content: secret}})
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{env.String(), env.Encoded().String()} {
		if strings.Contains(text, secret) {
			t.Fatalf("envelope text leaked the prompt: %s", text)
		}
	}
}
