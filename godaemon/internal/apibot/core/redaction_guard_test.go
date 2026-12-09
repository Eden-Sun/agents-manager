package core

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/redactguard"
)

func TestEveryExportedTypeKeepsTheSentinelOutOfEverySurface(t *testing.T) {
	redactguard.Check(t, ".", []redactguard.Entry{
		redactguard.Of[AdapterIdentity]("AdapterIdentity"),
		redactguard.Of[APIError]("APIError"),
		redactguard.Of[Codec]("Codec"),
		redactguard.Exempt[Disposition]("Disposition", "closed enum of package constants; no code builds it from input"),
		redactguard.Of[ErrorCode]("ErrorCode"),
		redactguard.Exempt[JoinOutcome]("JoinOutcome", "closed enum of package constants; no code builds it from input"),
		redactguard.Of[Message]("Message"),
		redactguard.Of[Options]("Options"),
		redactguard.Of[Payload]("Payload"),
		redactguard.Of[Pending]("Pending"),
		redactguard.Of[Provider]("Provider"),
		redactguard.Of[QuotedRequest]("QuotedRequest"),
		redactguard.Of[QuoteError]("QuoteError"),
		redactguard.Of[QuoteErrorKind]("QuoteErrorKind"),
		redactguard.Of[QuoteProvider]("QuoteProvider"),
		redactguard.Exempt[ReceiptError]("ReceiptError", "closed enum of package constants; no code builds it from input"),
		redactguard.Exempt[ReceiptState]("ReceiptState", "closed enum of package constants; no code builds it from input"),
		redactguard.Of[ReservationQuote]("ReservationQuote"),
		redactguard.Of[Response]("Response"),
		redactguard.Exempt[Saved]("Saved", "closed enum of package constants; no code builds it from input"),
		redactguard.Of[SessionOptions]("SessionOptions"),
		redactguard.Of[StartupCursor]("StartupCursor"),
		redactguard.Of[StartupPage]("StartupPage"),
		redactguard.Of[State]("State"),
		redactguard.Of[StopKind]("StopKind"),
		redactguard.Of[StopReason]("StopReason"),
		redactguard.Of[Stored]("Stored"),
		redactguard.Of[StreamProgress]("StreamProgress"),
		redactguard.Of[ToolCall]("ToolCall"),
		redactguard.Of[EncodedRequest]("EncodedRequest"),
		redactguard.Of[RequestEnvelope]("RequestEnvelope"),
		redactguard.Of[FailClosed]("FailClosed"),
		redactguard.Of[ToolResult]("ToolResult"),
		redactguard.Of[Transport]("Transport"),
		redactguard.Of[TurnOutput]("TurnOutput"),
		redactguard.Of[UsageQuote]("UsageQuote"),
		redactguard.Of[APIBotRegistry]("APIBotRegistry"),
		redactguard.Of[RegistryError]("RegistryError"),
		redactguard.Of[RunStopJoin]("RunStopJoin"),
		redactguard.Of[RunTicket]("RunTicket"),
		redactguard.Of[RunTurnKey]("RunTurnKey"),
		redactguard.Of[TurnOutcome]("TurnOutcome"),
	})
}
