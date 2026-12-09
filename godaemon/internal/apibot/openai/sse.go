package openai

import (
	"fmt"
	"log/slog"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
)

const (
	MaxEventBytes = 8 * 1024 * 1024
	MaxLineBytes  = MaxEventBytes
)

type SseEvent struct {
	Event *string
	Data  string
}

func (e SseEvent) String() string {
	ev := "None"
	if e.Event != nil {
		ev = "Some(" + core.SafeLabel(*e.Event) + ")"
	}
	return fmt.Sprintf("SseEvent { event: %s, data: <str len=%d> }", ev, len(e.Data))
}

func (e SseEvent) GoString() string {
	return e.String()
}

func (e SseEvent) LogValue() slog.Value {
	return slog.StringValue(e.String())
}

type SseErrorKind int

const (
	SseTooLarge SseErrorKind = iota + 1
	SseInvalidUTF8
)

type SseError struct {
	Kind SseErrorKind
}

func (e *SseError) Error() string {
	switch e.Kind {
	case SseTooLarge:
		return "sse: event or line too large"
	case SseInvalidUTF8:
		return "sse: invalid utf-8"
	default:
		return "sse: unknown error"
	}
}

func (e *SseError) Is(target error) bool {
	o, ok := target.(*SseError)
	return ok && e.Kind == o.Kind
}

func (p SseParser) String() string {
	event := "None"
	if p.event != nil {
		event = "Some(" + core.SafeLabel(*p.event) + ")"
	}
	return fmt.Sprintf("SseParser { line_len: %d, after_cr: %t, event: %s, data_events: %d, data_bytes: %d, saw_field: %t }",
		len(p.line), p.afterCR, event, len(p.data), p.dataBytes, p.sawField)
}

func (p SseParser) GoString() string { return "openai." + p.String() }

func (p SseParser) LogValue() slog.Value { return slog.StringValue(p.String()) }

type SseParser struct {
	line      []byte
	afterCR   bool
	event     *string
	data      []string
	dataBytes int
	sawField  bool
}

func NewSseParser() *SseParser {
	return &SseParser{}
}

func (p *SseParser) Feed(chunk []byte) ([]SseEvent, error) {
	var out []SseEvent
	for _, b := range chunk {
		if p.afterCR {
			p.afterCR = false
			if b == '\n' {
				continue
			}
		}
		switch b {
		case '\n':
			if err := p.endLine(&out); err != nil {
				return nil, err
			}
		case '\r':
			p.afterCR = true
			if err := p.endLine(&out); err != nil {
				return nil, err
			}
		default:
			if len(p.line) >= MaxLineBytes {
				return nil, &SseError{Kind: SseTooLarge}
			}
			p.line = append(p.line, b)
		}
	}
	return out, nil
}

func (p *SseParser) HasPartial() bool {
	return len(p.line) > 0 || p.sawField
}

func (p *SseParser) endLine(out *[]SseEvent) error {
	raw := p.line
	p.line = nil
	if !utf8.Valid(raw) {
		return &SseError{Kind: SseInvalidUTF8}
	}
	line := string(raw)
	if line == "" {
		if p.sawField {
			*out = append(*out, SseEvent{
				Event: p.event,
				Data:  strings.Join(p.data, "\n"),
			})
		}
		p.event = nil
		p.data = nil
		p.dataBytes = 0
		p.sawField = false
		return nil
	}
	if strings.HasPrefix(line, ":") {
		return nil
	}
	name, value, hasColon := strings.Cut(line, ":")
	if hasColon {
		value = strings.TrimPrefix(value, " ")
	} else {
		name = line
		value = ""
	}
	switch name {
	case "data":
		p.dataBytes += len(value) + 1
		if p.dataBytes > MaxEventBytes {
			return &SseError{Kind: SseTooLarge}
		}
		p.data = append(p.data, value)
		p.sawField = true
	case "event":
		v := value
		p.event = &v
		p.sawField = true
	}
	return nil
}
