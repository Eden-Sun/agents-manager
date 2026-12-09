package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

type State struct {
	Messages         []Message
	Responses        []Response
	APIPending       bool
	ToolPending      *string
	CompletedToolIDs map[string]struct{}
	System           *string
	V                *uint64
	Provider         *string
}

func (s State) String() string {
	toolPending, system, v, provider := "None", "None", "None", "None"
	if s.ToolPending != nil {
		toolPending = `Some("<set>")`
	}
	if s.System != nil {
		system = fmt.Sprintf(`Some("<str len=%d>")`, len(*s.System))
	}
	if s.V != nil {
		v = fmt.Sprintf("Some(%d)", *s.V)
	}
	if s.Provider != nil {
		provider = "Some(" + SafeLabel(*s.Provider) + ")"
	}
	return fmt.Sprintf("State { messages: <%d messages>, responses: <%d responses>, api_pending: %t, tool_pending: %s, completed_tool_ids: %d, system: %s, v: %s, provider: %s }",
		len(s.Messages), len(s.Responses), s.APIPending, toolPending, len(s.CompletedToolIDs), system, v, provider)
}

func (s State) GoString() string { return "core.State(" + s.String() + ")" }

func (s State) ProviderID() string {
	if s.Provider != nil {
		return *s.Provider
	}
	return "anthropic"
}

type ToolResult struct {
	CallID  string
	Output  string
	IsError bool
}

type StopKind int

const (
	StopEndTurn StopKind = iota
	StopRefusal
	StopMaxTokens
	StopOther
)

type StopReason struct {
	Kind  StopKind
	Other string
}

type TurnOutput struct {
	Calls          []ToolCall
	Stop           StopReason
	Compacted      bool
	ResumablePause bool
}

var ErrInvalidResponse = errors.New("invalid response")

const MaxToolCallsPerResponse = 32

type Codec interface {
	Accept(state *State, response Response) (TurnOutput, error)
	PutToolResults(state *State, results []ToolResult, note *string, replaceLast bool)
	AppendNote(state *State, note string)
	PruneAfterCompaction(state *State)
	VisibleText(response Response) string
	UnpairedToolCalls(state *State) ([]string, error)
	SettleUnpairedToolCalls(state *State, note string) int
}

type SessionOptions struct {
	Model           string
	Effort          string
	MaxOutputTokens uint32
	Extras          any
}

type Transport struct {
	Endpoint         string
	Key              string
	Timeout          time.Duration
	MaxResponseBytes int
}

func (t Transport) String() string {
	return fmt.Sprintf("Transport { endpoint: %s, key: <redacted>, timeout: %s, max_response_bytes: %d }",
		RustStrDebug(EndpointOrigin(t.Endpoint)), t.Timeout, t.MaxResponseBytes)
}

func (t Transport) GoString() string { return "core." + t.String() }

type Provider interface {
	ID() string
	Codec() Codec
	Model() string
	Effort() string
	LowerEffort(effort string) string
	OfficialEndpoint() string
	Encode(effort string, system any, transcript []Message, previous *Response) (QuotedRequest, error)
	Send(ctx context.Context, transport Transport, request QuotedRequest, progress func(StreamProgress)) (Response, error)
	RunningCostMicrousd(progress StreamProgress) *int64
	UsageProblem(request QuotedRequest, response Response) *string
	DefinitiveRejection(err error) bool
	InvalidContentReason(response Response, durable *State) *string
	CheckpointMatchesModel(state *State) bool
	QuoteProvider() QuoteProvider
}

func (t Transport) LogValue() slog.Value { return slog.StringValue(t.String()) }

func (s State) LogValue() slog.Value { return slog.StringValue(s.String()) }
