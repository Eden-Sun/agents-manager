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
	opts.Fast = true
	env, err := NewRequestEnvelope(opts, "system", quoteMessages())
	if err != nil {
		t.Fatal(err)
	}
	if env.Speed() != "fast" || env.Model() != opts.Model {
		t.Fatalf("speed=%s model=%s", env.Speed(), env.Model())
	}
}

func TestWithPreviousResponseDoesNotMutateTheOriginal(t *testing.T) {
	env, err := NewRequestEnvelope(DefaultOptions(), "system", quoteMessages())
	if err != nil {
		t.Fatal(err)
	}
	prev := Response{ID: "msg_1"}
	next := env.WithPreviousResponse(&prev)
	if env.PreviousResponse() != nil || next.PreviousResponse() == nil {
		t.Fatal("WithPreviousResponse must return a new envelope and leave the original alone")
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
