package openai

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func strPtr(s string) *string { return &s }

func TestSseParserHandlesCRLFCommentsMultilineDataAndAnySplit(t *testing.T) {
	raw := []byte(": keep-alive\r\nevent: a\r\ndata: line1\r\ndata: line2\r\n\r\nid: 7\nevent: b\ndata: {\"x\":1}\n\ndata: tail\r\r")
	expect := []SseEvent{
		{Event: strPtr("a"), Data: "line1\nline2"},
		{Event: strPtr("b"), Data: `{"x":1}`},
		{Event: nil, Data: "tail"},
	}
	for chunk := 1; chunk <= len(raw); chunk++ {
		p := NewSseParser()
		var got []SseEvent
		for i := 0; i < len(raw); i += chunk {
			end := i + chunk
			if end > len(raw) {
				end = len(raw)
			}
			evs, err := p.Feed(raw[i:end])
			if err != nil {
				t.Fatalf("chunk=%d: Feed error: %v", chunk, err)
			}
			got = append(got, evs...)
		}
		if !reflect.DeepEqual(got, expect) {
			t.Fatalf("chunk=%d: got=%+v want=%+v", chunk, got, expect)
		}
		if p.HasPartial() {
			t.Fatalf("chunk=%d: expected no partial event", chunk)
		}
	}

	p := NewSseParser()
	evs, err := p.Feed([]byte("event: x\ndata: partial"))
	if err != nil {
		t.Fatalf("Feed partial: %v", err)
	}
	if len(evs) != 0 {
		t.Fatalf("expected empty events for partial, got %+v", evs)
	}
	if !p.HasPartial() {
		t.Fatal("expected HasPartial() == true")
	}
}

func TestSseParserBoundsMemoryAndRejectsInvalidUTF8(t *testing.T) {
	p := NewSseParser()
	big := append([]byte("data: "), bytes.Repeat([]byte{'a'}, MaxLineBytes+1)...)
	if _, err := p.Feed(big); !errors.Is(err, &SseError{Kind: SseTooLarge}) {
		t.Fatalf("expected SseTooLarge, got %v", err)
	}

	p = NewSseParser()
	if _, err := p.Feed([]byte("data: \xff\xfe\n\n")); !errors.Is(err, &SseError{Kind: SseInvalidUTF8}) {
		t.Fatalf("expected SseInvalidUTF8, got %v", err)
	}

	p = NewSseParser()
	line := []byte("data: " + strings.Repeat("b", 1024*1024) + "\n")
	var lastErr error
	for i := 0; i < 9; i++ {
		if _, err := p.Feed(line); err != nil {
			lastErr = err
			break
		}
	}
	if !errors.Is(lastErr, &SseError{Kind: SseTooLarge}) {
		t.Fatalf("expected SseTooLarge after >8MiB multiline data, got %v", lastErr)
	}
}
