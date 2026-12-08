package core

import (
	"fmt"
	"time"
	"unicode/utf8"
)

const (
	TailChars        = 2000
	ProgressInterval = time.Second
	MaxResponseCap   = 8 * 1024 * 1024
)

type StreamProgress struct {
	TextTail            string
	GeneratedChars      int
	OtherBytes          int
	InputTokens         uint64
	OutputTokens        uint64
	CacheReadTokens     uint64
	CacheCreationTokens uint64
	Speed               *string
}

func PushTail(tail, add string) string {
	tail += add
	for n := utf8.RuneCountInString(tail); n > TailChars; n-- {
		_, size := utf8.DecodeRuneInString(tail)
		tail = tail[size:]
	}
	return tail
}

type ErrorCode int

const (
	CodeInvalidRequest ErrorCode = iota + 1
	CodeCancelled
	CodeTimeout
	CodeTransportUnknown
	CodeRateLimited
	CodeHTTP
	CodeStreamAborted
	CodeTooLarge
	CodeInvalidResponse
	CodeInvalidResponseDetail
)

var errorCodeNames = map[ErrorCode]string{
	CodeInvalidRequest:        "InvalidRequest",
	CodeCancelled:             "Cancelled",
	CodeTimeout:               "Timeout",
	CodeTransportUnknown:      "TransportUnknown",
	CodeRateLimited:           "RateLimited",
	CodeHTTP:                  "Http",
	CodeStreamAborted:         "StreamAborted",
	CodeTooLarge:              "TooLarge",
	CodeInvalidResponse:       "InvalidResponse",
	CodeInvalidResponseDetail: "InvalidResponseDetail",
}

type APIError struct {
	Code           ErrorCode
	RetryAfterSecs *uint64
	Status         uint16
	Kind           *string
	Message        *string
	RequestID      *string
	Detail         string
}

func (e *APIError) Error() string {
	switch e.Code {
	case CodeHTTP:
		return fmt.Sprintf("Http { status: %d, kind: %s, message: %s, request_id: %s }", e.Status, optDebug(e.Kind), optDebug(e.Message), optDebug(e.RequestID))
	case CodeStreamAborted:
		return fmt.Sprintf("StreamAborted { kind: %s, message: %s }", optDebug(e.Kind), optDebug(e.Message))
	case CodeRateLimited:
		if e.RetryAfterSecs != nil {
			return fmt.Sprintf("RateLimited { retry_after_secs: Some(%d) }", *e.RetryAfterSecs)
		}
		return "RateLimited { retry_after_secs: None }"
	case CodeInvalidResponseDetail:
		return "InvalidResponseDetail(" + rustStrDebug(e.Detail) + ")"
	case CodeInvalidRequest, CodeCancelled, CodeTimeout, CodeTransportUnknown, CodeTooLarge, CodeInvalidResponse:
		return errorCodeNames[e.Code]
	default:
		return errorCodeNames[e.Code]
	}
}

func optDebug(s *string) string {
	if s == nil {
		return "None"
	}
	return "Some(" + rustStrDebug(*s) + ")"
}
