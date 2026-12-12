package openai

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type pacedChunk struct {
	wait time.Duration
	data []byte
}

type pacedReader struct {
	clock  *portstest.FakeClock
	chunks []pacedChunk
	idx    int
	off    int
}

func (r *pacedReader) Read(p []byte) (int, error) {
	for r.idx < len(r.chunks) {
		cur := &r.chunks[r.idx]
		if r.off == 0 && cur.wait > 0 {
			r.clock.Advance(cur.wait)
		}
		if r.off < len(cur.data) {
			n := copy(p, cur.data[r.off:])
			r.off += n
			if r.off >= len(cur.data) {
				r.idx++
				r.off = 0
			}
			return n, nil
		}
		r.idx++
		r.off = 0
	}
	return 0, io.EOF
}

func (r *pacedReader) Close() error { return nil }

func progressScript() []pacedChunk {
	t1 := 1100 * time.Millisecond
	text := strings.Repeat("a", 3000)
	reasoning := map[string]any{"type": "reasoning", "id": "rs_1", "summary": []any{}, "encrypted_content": "ENC"}
	call := map[string]any{"type": "function_call", "id": "fc_1", "call_id": "call_1", "name": "bash", "arguments": `{"command":"true"}`, "status": "completed"}
	message := messageItem(text)
	usage := usageJSON(900, 0, 0, 3000, 0)

	first := sseEncode([]map[string]any{
		{"type": "response.created", "response": map[string]any{"id": "resp_p"}},
		{"type": "response.output_item.added", "output_index": 0, "item": map[string]any{"type": "reasoning", "id": "rs_1", "summary": []any{}}},
		{"type": "response.output_item.added", "output_index": 1, "item": map[string]any{"type": "function_call", "id": "fc_1", "call_id": "call_1", "name": "bash", "arguments": ""}},
	})
	args1 := sseEncode([]map[string]any{
		{"type": "response.function_call_arguments.delta", "output_index": 1, "delta": `{"command":"`},
	})
	args2 := sseEncode([]map[string]any{
		{"type": "response.function_call_arguments.delta", "output_index": 1, "delta": `true"}`},
	})
	last := sseEncode([]map[string]any{
		{"type": "response.function_call_arguments.done", "output_index": 1, "arguments": `{"command":"true"}`},
		{"type": "response.output_item.done", "output_index": 1, "item": call},
		{"type": "response.output_item.done", "output_index": 0, "item": reasoning},
		{"type": "response.output_item.added", "output_index": 2, "item": map[string]any{"type": "message", "id": "msg_1", "role": "assistant", "content": []any{}}},
		{"type": "response.output_text.delta", "output_index": 2, "delta": text},
		{"type": "response.output_item.done", "output_index": 2, "item": message},
		{"type": "response.completed", "response": map[string]any{"id": "resp_p", "status": "completed", "output": []any{reasoning, call, message}, "usage": usage}},
	})

	return []pacedChunk{
		{wait: 0, data: first},
		{wait: t1, data: args1},
		{wait: 0, data: args2},
		{wait: t1, data: last},
	}
}

func TestProgressReportsFollowTheClaudeCadenceAndIncludeToolArgumentStreams(t *testing.T) {
	clock := portstest.NewFakeClock(1700000000000)
	httpClient := newFakeHTTP()
	httpClient.enqueue(&http.Response{
		StatusCode: 200,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       &pacedReader{clock: clock, chunks: progressScript()},
	}, nil)

	provider, err := withStandardPricing(core.SessionOptions{
		Model:           "gpt-6-luna",
		Effort:          "medium",
		MaxOutputTokens: 4096,
	}, httpClient.Port, clock)
	if err != nil {
		t.Fatal(err)
	}
	messages := []core.Message{{Role: "user", Content: "hi"}}
	req, err := provider.Encode("medium", "sys", messages, nil)
	if err != nil {
		t.Fatal(err)
	}
	transport := core.Transport{
		Endpoint:         OfficialEndpoint,
		Key:              "sk-test-progress",
		Timeout:          10 * time.Second,
		MaxResponseBytes: 1024 * 1024,
	}

	type reportRecord struct {
		elapsed  time.Duration
		progress core.StreamProgress
	}
	var mu sync.Mutex
	var reports []reportRecord
	start := clock.MonoNow()
	_, err = provider.Send(context.Background(), transport, req, func(p core.StreamProgress) {
		mu.Lock()
		reports = append(reports, reportRecord{elapsed: clock.Since(start), progress: p})
		mu.Unlock()
	})
	if err != nil {
		t.Fatalf("scripted turn failed: %v", err)
	}

	if len(reports) != 2 {
		t.Fatalf("expected 2 reports, got %d (%+v)", len(reports), reports)
	}
	if reports[0].elapsed < time.Second {
		t.Fatalf("first report elapsed=%v < 1s", reports[0].elapsed)
	}
	gap := reports[1].elapsed - reports[0].elapsed
	if gap < time.Second {
		t.Fatalf("report gap=%v < 1s", gap)
	}
	if reports[0].progress.OtherBytes <= 0 {
		t.Fatalf("expected tool argument bytes > 0, got %d", reports[0].progress.OtherBytes)
	}
	if reports[0].progress.GeneratedChars != 0 {
		t.Fatalf("expected 0 generated chars at first report, got %d", reports[0].progress.GeneratedChars)
	}
	if reports[1].progress.GeneratedChars != 3000 {
		t.Fatalf("expected 3000 generated chars, got %d", reports[1].progress.GeneratedChars)
	}
	if got := utf8.RuneCountInString(reports[1].progress.TextTail); got != core.TailChars {
		t.Fatalf("expected TextTail rune len %d, got %d", core.TailChars, got)
	}
}

type realSleepReader struct {
	chunks [][]byte
	waits  []time.Duration
	idx    int
	off    int
}

func (r *realSleepReader) Read(p []byte) (int, error) {
	for r.idx < len(r.chunks) {
		if r.off == 0 && r.waits[r.idx] > 0 {
			time.Sleep(r.waits[r.idx])
		}
		if r.off < len(r.chunks[r.idx]) {
			n := copy(p, r.chunks[r.idx][r.off:])
			r.off += n
			if r.off >= len(r.chunks[r.idx]) {
				r.idx++
				r.off = 0
			}
			return n, nil
		}
		r.idx++
		r.off = 0
	}
	return 0, io.EOF
}

func (r *realSleepReader) Close() error { return nil }

func TestNilClockDefaultsToLiveClockAndEmitsProgress(t *testing.T) {
	chunks := progressScript()
	httpClient := newFakeHTTP()
	httpClient.enqueue(&http.Response{
		StatusCode: 200,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body: &realSleepReader{
			chunks: [][]byte{chunks[0].data, chunks[1].data, chunks[2].data, chunks[3].data},
			waits:  []time.Duration{0, 1050 * time.Millisecond, 0, 0},
		},
	}, nil)

	provider, err := withStandardPricing(core.SessionOptions{
		Model:           "gpt-6-luna",
		Effort:          "medium",
		MaxOutputTokens: 4096,
	}, httpClient.Port, nil)
	if err != nil {
		t.Fatal(err)
	}
	if provider.clock == nil || provider.clock.PortMode() != ports.ModeLive {
		t.Fatalf("expected nil clock to default to live clock, got %v", provider.clock)
	}
	req, err := provider.Encode("medium", "sys", []core.Message{{Role: "user", Content: "hi"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	transport := core.Transport{
		Endpoint:         OfficialEndpoint,
		Key:              "sk-test-progress",
		Timeout:          10 * time.Second,
		MaxResponseBytes: 1024 * 1024,
	}
	var mu sync.Mutex
	var reports []core.StreamProgress
	_, err = provider.Send(context.Background(), transport, req, func(p core.StreamProgress) {
		mu.Lock()
		reports = append(reports, p)
		mu.Unlock()
	})
	if err != nil {
		t.Fatalf("send with nil clock failed: %v", err)
	}
	if len(reports) == 0 {
		t.Fatal("expected nil clock to default to real clock and emit progress, got 0 reports")
	}
}
