package anthropic

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type StreamError struct {
	API     bool
	Kind    string
	Message string
}

func (e *StreamError) Error() string {
	if e.API {
		return "stream error event"
	}
	return "invalid stream"
}

func invalidStream() error { return &StreamError{} }

type StreamAssembler struct {
	buf         []byte
	scanned     int
	data        []string
	id          *string
	model       *string
	usage       map[string]any
	stopReason  *string
	blocks      []any
	partialJSON map[uint64]*strings.Builder
	fields      map[textField]*strings.Builder
	stopped     bool
	progress    core.StreamProgress
}

type textField struct {
	index uint64
	key   string
}

func NewStreamAssembler() *StreamAssembler {
	return &StreamAssembler{usage: map[string]any{}, blocks: []any{}, partialJSON: map[uint64]*strings.Builder{}, fields: map[textField]*strings.Builder{}}
}

func (a *StreamAssembler) Progress() core.StreamProgress { return a.progress }

func (a *StreamAssembler) Feed(chunk []byte) error {
	a.buf = append(a.buf, chunk...)
	start := 0
	for {
		pos := bytes.IndexByte(a.buf[a.scanned:], '\n')
		if pos < 0 {
			break
		}
		end := a.scanned + pos
		a.scanned = end + 1
		line := bytes.TrimSuffix(a.buf[start:end], []byte("\r"))
		start = end + 1
		if err := a.line(line); err != nil {
			a.consume(start)
			return err
		}
	}
	a.consume(start)
	a.scanned = len(a.buf)
	return nil
}

func (a *StreamAssembler) consume(n int) {
	a.buf = a.buf[:copy(a.buf, a.buf[n:])]
	a.scanned = 0
}

func (a *StreamAssembler) line(line []byte) error {
	if len(line) == 0 {
		return a.dispatch()
	}
	if line[0] == ':' {
		return nil
	}
	field, value, _ := bytes.Cut(line, []byte(":"))
	value = bytes.TrimPrefix(value, []byte(" "))
	if string(field) == "data" {
		if !utf8.Valid(value) {
			return invalidStream()
		}
		a.data = append(a.data, string(value))
	}
	return nil
}

func (a *StreamAssembler) dispatch() error {
	if len(a.data) == 0 {
		return nil
	}
	raw := strings.Join(a.data, "\n")
	a.data = a.data[:0]
	ev, err := serdejson.DecodeAny(raw)
	if err != nil {
		return invalidStream()
	}
	return a.event(ev)
}

func objectOf(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

func stringOf(m map[string]any, key string) (string, bool) {
	s, ok := m[key].(string)
	return s, ok
}

func uintOf(v any) (uint64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	u, err := strconv.ParseUint(n.String(), 10, 64)
	return u, err == nil
}

func (a *StreamAssembler) event(value any) error {
	if a.stopped {
		return invalidStream()
	}
	ev, _ := objectOf(value)
	kind, ok := stringOf(ev, "type")
	if !ok {
		return invalidStream()
	}
	switch kind {
	case "ping":
	case "error":
		detail, _ := objectOf(ev["error"])
		errKind, _ := stringOf(detail, "type")
		message, _ := stringOf(detail, "message")
		return &StreamError{API: true, Kind: errKind, Message: message}
	case "message_start":
		return a.messageStart(ev)
	case "content_block_start":
		if a.id == nil {
			return invalidStream()
		}
		index, ok := uintOf(ev["index"])
		if !ok || index != uint64(len(a.blocks)) {
			return invalidStream()
		}
		block, ok := objectOf(ev["content_block"])
		if !ok {
			return invalidStream()
		}
		if _, ok := stringOf(block, "type"); !ok {
			return invalidStream()
		}
		a.blocks = append(a.blocks, block)
	case "content_block_delta":
		if a.id == nil {
			return invalidStream()
		}
		index, ok := uintOf(ev["index"])
		if !ok {
			return invalidStream()
		}
		delta, ok := objectOf(ev["delta"])
		if !ok {
			return invalidStream()
		}
		return a.applyDelta(index, delta)
	case "content_block_stop":
		return a.blockStop(ev)
	case "message_delta":
		if a.id == nil {
			return invalidStream()
		}
		if delta, ok := objectOf(ev["delta"]); ok {
			if r, ok := stringOf(delta, "stop_reason"); ok {
				a.stopReason = &r
			}
		}
		if usage, ok := objectOf(ev["usage"]); ok {
			a.mergeUsage(usage)
		}
	case "message_stop":
		if a.id == nil {
			return invalidStream()
		}
		a.stopped = true
	}
	return nil
}

func (a *StreamAssembler) messageStart(ev map[string]any) error {
	if a.id != nil {
		return invalidStream()
	}
	m, ok := objectOf(ev["message"])
	if !ok {
		return invalidStream()
	}
	id, ok := stringOf(m, "id")
	if !ok {
		return invalidStream()
	}
	a.id = &id
	model, ok := stringOf(m, "model")
	if !ok {
		return invalidStream()
	}
	a.model = &model
	if usage, ok := objectOf(m["usage"]); ok {
		a.mergeUsage(usage)
	}
	if r, ok := stringOf(m, "stop_reason"); ok {
		a.stopReason = &r
	}
	return nil
}

func (a *StreamAssembler) blockStop(ev map[string]any) error {
	if a.id == nil {
		return invalidStream()
	}
	index, ok := uintOf(ev["index"])
	if !ok || index >= uint64(len(a.blocks)) {
		return invalidStream()
	}
	partial, ok := a.partialJSON[index]
	if !ok {
		return nil
	}
	delete(a.partialJSON, index)
	var input any = map[string]any{}
	if raw := partial.String(); strings.TrimSpace(raw) != "" {
		parsed, err := serdejson.DecodeAny(raw)
		if err != nil {
			return invalidStream()
		}
		input = parsed
	}
	a.blocks[index].(map[string]any)["input"] = input
	return nil
}

func (a *StreamAssembler) mergeUsage(usage map[string]any) {
	for k, v := range usage {
		if _, seen := a.usage[k]; v == nil && seen {
			continue
		}
		a.usage[k] = v
	}
	n := func(k string) uint64 {
		u, _ := uintOf(a.usage[k])
		return u
	}
	a.progress.InputTokens = n("input_tokens")
	a.progress.OutputTokens = n("output_tokens")
	a.progress.CacheReadTokens = n("cache_read_input_tokens")
	a.progress.CacheCreationTokens = n("cache_creation_input_tokens")
	a.progress.Speed = nil
	if speed, ok := stringOf(a.usage, "speed"); ok {
		a.progress.Speed = &speed
	}
}

func (a *StreamAssembler) applyDelta(index uint64, delta map[string]any) error {
	if index >= uint64(len(a.blocks)) {
		return invalidStream()
	}
	block := a.blocks[index].(map[string]any)
	kind, ok := stringOf(delta, "type")
	if !ok {
		return invalidStream()
	}
	switch kind {
	case "text_delta":
		text, ok := stringOf(delta, "text")
		if !ok {
			return invalidStream()
		}
		if err := a.appendField(index, "text", text); err != nil {
			return err
		}
		a.progress.GeneratedChars += utf8.RuneCountInString(text)
		a.progress.TextTail = core.PushTail(a.progress.TextTail, text)
	case "thinking_delta":
		text, ok := stringOf(delta, "thinking")
		if !ok {
			return invalidStream()
		}
		if err := a.appendField(index, "thinking", text); err != nil {
			return err
		}
		a.progress.GeneratedChars += utf8.RuneCountInString(text)
	case "signature_delta":
		signature, ok := stringOf(delta, "signature")
		if !ok {
			return invalidStream()
		}
		block["signature"] = signature
	case "input_json_delta":
		partial, ok := stringOf(delta, "partial_json")
		if !ok {
			return invalidStream()
		}
		b := a.partialJSON[index]
		if b == nil {
			b = &strings.Builder{}
			a.partialJSON[index] = b
		}
		b.WriteString(partial)
		a.progress.OtherBytes += len(partial)
	case "compaction_delta":
		switch content := delta["content"].(type) {
		case string:
			current, _ := stringOf(block, "content")
			block["content"] = current + content
			a.progress.OtherBytes += len(content)
		case nil:
		default:
			return invalidStream()
		}
	case "citations_delta":
		citation, ok := delta["citation"]
		if !ok {
			return invalidStream()
		}
		list, _ := block["citations"].([]any)
		block["citations"] = append(list, citation)
	}
	return nil
}

func (a *StreamAssembler) appendField(index uint64, key, add string) error {
	f := textField{index: index, key: key}
	b, ok := a.fields[f]
	if !ok {
		b = &strings.Builder{}
		switch current := a.blocks[index].(map[string]any)[key].(type) {
		case string:
			b.WriteString(current)
		case nil:
		default:
			return invalidStream()
		}
		a.fields[f] = b
	}
	b.WriteString(add)
	return nil
}

func (a *StreamAssembler) Finish() (core.Response, error) {
	if len(a.buf) > 0 {
		rest := a.buf
		a.buf, a.scanned = nil, 0
		if err := a.line(rest); err != nil {
			return core.Response{}, err
		}
	}
	if err := a.dispatch(); err != nil {
		return core.Response{}, err
	}
	for f, b := range a.fields {
		a.blocks[f.index].(map[string]any)[f.key] = b.String()
	}
	if !a.stopped || len(a.partialJSON) > 0 || a.id == nil || a.model == nil || a.stopReason == nil {
		return core.Response{}, invalidStream()
	}
	return core.Response{ID: *a.id, Model: *a.model, Content: a.blocks, StopReason: *a.stopReason, Usage: a.usage}, nil
}
