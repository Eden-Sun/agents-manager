package openai

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/redactguard"
)

func TestEveryExportedTypeKeepsTheSentinelOutOfEverySurface(t *testing.T) {
	redactguard.Check(t, ".", []redactguard.Entry{
		redactguard.Of[OpenAiCodec]("OpenAiCodec"),
		redactguard.Of[OpenAiRequest]("OpenAiRequest"),
		redactguard.Of[OpenAiQuote]("OpenAiQuote"),
		redactguard.Of[ProviderInitErrorKind]("ProviderInitErrorKind"),
		redactguard.Of[ProviderInitError]("ProviderInitError"),
		redactguard.Of[OpenAiProvider]("OpenAiProvider"),
		redactguard.Of[SseEvent]("SseEvent"),
		redactguard.Of[SseErrorKind]("SseErrorKind"),
		redactguard.Of[SseError]("SseError"),
		redactguard.Of[SseParser]("SseParser"),
		redactguard.Of[CodecErrorKind]("CodecErrorKind"),
		redactguard.Of[CodecError]("CodecError"),
		redactguard.Of[ReplayItem]("ReplayItem"),
		redactguard.Of[InputItemKind]("InputItemKind"),
		redactguard.Of[InputItem]("InputItem"),
		redactguard.Of[ToolSpec]("ToolSpec"),
		redactguard.Of[Request]("Request"),
		redactguard.Of[ToolCall]("ToolCall"),
		redactguard.Of[StopKind]("StopKind"),
		redactguard.Of[ModelOutput]("ModelOutput"),
		redactguard.Of[IncompleteReasonKind]("IncompleteReasonKind"),
		redactguard.Of[IncompleteReason]("IncompleteReason"),
		redactguard.Of[OutcomeKind]("OutcomeKind"),
		redactguard.Of[Outcome]("Outcome"),
		redactguard.Of[UpdateKind]("UpdateKind"),
		redactguard.Of[Update]("Update"),
		redactguard.Of[ResponseAssembler]("ResponseAssembler"),
		redactguard.Of[ErrorClassKind]("ErrorClassKind"),
		redactguard.Of[ErrorClass]("ErrorClass"),
		redactguard.Of[TransportFailure]("TransportFailure"),
		redactguard.Of[PriceTable]("PriceTable"),
		redactguard.Of[Usage]("Usage"),
		redactguard.Of[UsageErrorKind]("UsageErrorKind"),
		redactguard.Of[UsageError]("UsageError"),
		redactguard.Of[PriceErrorKind]("PriceErrorKind"),
		redactguard.Of[PriceError]("PriceError"),
	})
}
