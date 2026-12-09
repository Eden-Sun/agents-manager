package core

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"slices"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type QuoteErrorKind int

const (
	QuoteUnapproved QuoteErrorKind = iota + 1
	QuoteInvalidRequest
	QuoteUntrustedUsage
)

type QuoteError struct {
	Kind QuoteErrorKind
}

func (e *QuoteError) Error() string {
	switch e.Kind {
	case QuoteUnapproved:
		return "unapproved pricing"
	case QuoteInvalidRequest:
		return "invalid request for quote"
	case QuoteUntrustedUsage:
		return "untrusted usage"
	default:
		return "quote error"
	}
}

func (e *QuoteError) Is(target error) bool {
	o, ok := target.(*QuoteError)
	return ok && e.Kind == o.Kind
}

type QuotedRequest interface {
	Hash() string
	Speed() string
	Model() string
}

type ReservationQuote struct {
	ReservedMicrousd int64
	PricingVersion   string
}

type UsageQuote struct {
	EstimatedMicrousd int64
	ActualSpeed       *string
}

type QuoteProvider interface {
	Reserve(request QuotedRequest) (ReservationQuote, error)
	Settle(request QuotedRequest, response Response) (UsageQuote, error)
}

type EncodedRequest struct {
	wire       []byte
	hash       string
	betaHeader string
}

func (e *EncodedRequest) Wire() []byte { return slices.Clone(e.wire) }

func (e *EncodedRequest) Body() (map[string]any, error) {
	var body map[string]any
	if err := serdejson.UnmarshalString(string(e.wire), &body); err != nil {
		return nil, err
	}
	return body, nil
}

func (e *EncodedRequest) Hash() string { return e.hash }

func (e *EncodedRequest) BetaHeader() string { return e.betaHeader }

func (e EncodedRequest) String() string {
	return fmt.Sprintf("EncodedRequest { wire_len: %d, hash: %s, beta_header_len: %d }", len(e.wire), SafeLabel(e.hash), len(e.betaHeader))
}

func (e EncodedRequest) GoString() string { return "core." + e.String() }

func (e EncodedRequest) LogValue() slog.Value { return slog.StringValue(e.String()) }

type RequestEnvelope struct {
	options  Options
	encoded  *EncodedRequest
	previous *Response
}

func NewRequestEnvelope(options Options, system any, messages []Message) (*RequestEnvelope, error) {
	if err := options.Validate(); err != nil {
		return nil, &QuoteError{Kind: QuoteInvalidRequest}
	}
	if len(messages) == 0 {
		return nil, &QuoteError{Kind: QuoteInvalidRequest}
	}
	wire, err := serdejson.MarshalSorted(Request(options, system, messages))
	if err != nil {
		return nil, &QuoteError{Kind: QuoteInvalidRequest}
	}
	sum := sha256.Sum256(wire)
	return &RequestEnvelope{
		options: options,
		encoded: &EncodedRequest{
			wire:       wire,
			hash:       hex.EncodeToString(sum[:]),
			betaHeader: BetaHeader(options, messages),
		},
	}, nil
}

func (r *RequestEnvelope) WithPreviousResponse(previous *Response) *RequestEnvelope {
	clone := *r
	clone.previous = previous
	return &clone
}

func (r *RequestEnvelope) PreviousResponse() *Response { return r.previous }

func (r *RequestEnvelope) Messages() []Message {
	body, err := r.encoded.Body()
	if err != nil {
		return nil
	}
	raw, _ := body["messages"].([]any)
	out := make([]Message, 0, len(raw))
	for _, item := range raw {
		m, _ := item.(map[string]any)
		role, _ := m["role"].(string)
		out = append(out, Message{Role: role, Content: m["content"]})
	}
	return out
}

func (r *RequestEnvelope) Encoded() *EncodedRequest { return r.encoded }

func (r *RequestEnvelope) Wire() []byte { return r.encoded.Wire() }

func (r *RequestEnvelope) Body() (map[string]any, error) { return r.encoded.Body() }

func (r *RequestEnvelope) BetaHeader() string { return r.encoded.BetaHeader() }

func (r *RequestEnvelope) Hash() string { return r.encoded.Hash() }

func (r *RequestEnvelope) Options() Options { return r.options }

func (r *RequestEnvelope) Model() string { return r.options.Model }

func (r *RequestEnvelope) Speed() string {
	if r.options.Fast {
		return "fast"
	}
	return "standard"
}

func (r RequestEnvelope) String() string {
	return fmt.Sprintf("RequestEnvelope { model: %s, speed: %s, wire_len: %d, hash: %s }",
		SafeLabel(r.options.Model), r.Speed(), len(r.encoded.wire), SafeLabel(r.encoded.hash))
}

func (r RequestEnvelope) GoString() string { return "core." + r.String() }

func (r RequestEnvelope) LogValue() slog.Value { return slog.StringValue(r.String()) }

func RequestEnvelopeOf(request QuotedRequest) (*RequestEnvelope, error) {
	env, ok := request.(*RequestEnvelope)
	if !ok || env == nil {
		return nil, &QuoteError{Kind: QuoteInvalidRequest}
	}
	return env, nil
}

type FailClosed struct{}

var _ QuoteProvider = FailClosed{}

func (FailClosed) Reserve(QuotedRequest) (ReservationQuote, error) {
	return ReservationQuote{}, &QuoteError{Kind: QuoteUnapproved}
}

func (FailClosed) Settle(QuotedRequest, Response) (UsageQuote, error) {
	return UsageQuote{}, &QuoteError{Kind: QuoteUnapproved}
}
