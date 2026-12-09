package openai

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func TestRustGoldenParityRequestsAndArbitraryChunking(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "responses_sse_golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := serdejson.DecodeAny(string(raw))
	if err != nil {
		t.Fatal(err)
	}

	req1RI1, err := NewReplayItem(map[string]any{
		"type":              "reasoning",
		"id":                "rs_1",
		"summary":           []any{},
		"encrypted_content": "ENC-GOLDEN-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	req1RI2, err := NewReplayItem(callItem("fc_a", "call_A", "bash", `{"command":"ls -la"}`))
	if err != nil {
		t.Fatal(err)
	}
	req1 := Request{
		Model:        "gpt-6-luna",
		Instructions: "He said \"hi\"\nline2\t\\ \u0001",
		Input: []InputItem{
			UserInput("比較 a.txt 與 b.txt"),
			ReplayInput(req1RI1),
			ReplayInput(req1RI2),
			ToolOutputInput("call_A", "ok"),
		},
		Tools: []ToolSpec{
			{
				Name:        "bash",
				Description: "Run shell",
				Parameters: map[string]any{
					"type":       "object",
					"properties": map[string]any{"command": map[string]any{"type": "string"}},
					"required":   []any{"command"},
				},
			},
		},
		Effort:          strPtr("high"),
		MaxOutputTokens: 4096,
	}
	req2 := Request{
		Model:           "gpt-6.2-astra",
		Instructions:    "sys",
		Input:           []InputItem{UserInput("hello")},
		Tools:           nil,
		Effort:          nil,
		MaxOutputTokens: 8192,
	}
	requestsByName := map[string]*Request{
		"multi_turn_escaped":            &req1,
		"astra_no_tools_default_effort": &req2,
	}

	goldenReqs, _ := memberValue(doc, "requests").([]any)
	if len(goldenReqs) != 2 {
		t.Fatalf("expected 2 golden requests, got %d", len(goldenReqs))
	}
	for _, entry := range goldenReqs {
		name, _ := memberString(entry, "name")
		wantWire, _ := memberString(entry, "wire")
		wantQuote, ok := asUint64(memberValue(entry, "quote_microusd"))
		if !ok {
			t.Fatalf("%s missing quote_microusd", name)
		}
		req := requestsByName[name]
		if req == nil {
			t.Fatalf("unknown golden request %q", name)
		}
		gotWire, err := req.Body()
		if err != nil {
			t.Fatalf("%s Body: %v", name, err)
		}
		if string(gotWire) != wantWire {
			t.Fatalf("%s wire mismatch:\ngot =%s\nwant=%s", name, string(gotWire), wantWire)
		}
		gotQuote, err := QuoteRequest(req)
		if err != nil {
			t.Fatalf("%s QuoteRequest: %v", name, err)
		}
		if gotQuote != wantQuote {
			t.Fatalf("%s quote=%d want=%d", name, gotQuote, wantQuote)
		}
	}

	goldenStreams, _ := memberValue(doc, "streams").([]any)
	if len(goldenStreams) != 4 {
		t.Fatalf("expected 4 golden streams, got %d", len(goldenStreams))
	}
	for _, entry := range goldenStreams {
		name, _ := memberString(entry, "name")
		data := memberValue(entry, "data")
		rawSSE, _ := memberString(data, "raw_sse")
		wantUpdates, _ := serdejson.MarshalSortedString(memberValue(data, "updates"))
		wantOutcome, _ := serdejson.MarshalSortedString(memberValue(data, "outcome"))

		assertMatchesGolden := func(label string, b []byte, chunk int) {
			t.Helper()
			o, u, err := runAssemble(b, chunk)
			if err != nil {
				t.Fatalf("%s (%s): %v", name, label, err)
			}
			gotUpdates, _ := serdejson.MarshalSortedString(goldenSerializeUpdates(u))
			gotOutcome, _ := serdejson.MarshalSortedString(goldenSerializeOutcome(o))
			if gotUpdates != wantUpdates {
				t.Fatalf("%s (%s) updates mismatch:\ngot =%s\nwant=%s", name, label, gotUpdates, wantUpdates)
			}
			if gotOutcome != wantOutcome {
				t.Fatalf("%s (%s) outcome mismatch:\ngot =%s\nwant=%s", name, label, gotOutcome, wantOutcome)
			}
		}

		for _, chunk := range []int{1, 2, 3, 5, 7, 13, 64, len(rawSSE)} {
			assertMatchesGolden("fixed", []byte(rawSSE), chunk)
		}
		for _, eol := range []string{"\r\n", "\r"} {
			alt := strings.ReplaceAll(rawSSE, "\n", eol)
			for _, chunk := range []int{1, 3, 7, len(alt)} {
				assertMatchesGolden("eol", []byte(alt), chunk)
			}
		}
		for seed := uint64(0); seed < 64; seed++ {
			state := seed
			asm := NewResponseAssembler()
			var updates []Update
			rest := []byte(rawSSE)
			for len(rest) > 0 {
				state = state*6364136223846793005 + 1442695040888963407
				n := 1 + int((state>>33)%97)
				if n > len(rest) {
					n = len(rest)
				}
				u, err := asm.Feed(rest[:n])
				if err != nil {
					t.Fatalf("%s seed=%d: %v", name, seed, err)
				}
				updates = append(updates, u...)
				rest = rest[n:]
			}
			out, err := asm.Finish()
			if err != nil {
				t.Fatalf("%s seed=%d Finish: %v", name, seed, err)
			}
			gotUpdates, _ := serdejson.MarshalSortedString(goldenSerializeUpdates(updates))
			gotOutcome, _ := serdejson.MarshalSortedString(goldenSerializeOutcome(out))
			if gotUpdates != wantUpdates || !reflect.DeepEqual(gotOutcome, wantOutcome) {
				t.Fatalf("%s seed=%d mismatch:\ngot =%s\nwant=%s", name, seed, gotOutcome, wantOutcome)
			}
		}
	}
}

func goldenSerializeUpdates(updates []Update) []any {
	out := make([]any, 0, len(updates))
	for _, u := range updates {
		switch u.Kind {
		case UpdateTextDelta:
			out = append(out, map[string]any{"kind": "text_delta", "delta": u.Delta})
		case UpdateActivity:
			out = append(out, map[string]any{"kind": "activity", "bytes": u.Bytes})
		}
	}
	return out
}

func goldenSerializeOutcome(o Outcome) map[string]any {
	switch o.Kind {
	case OutcomeCompleted:
		out := o.Output
		var stopStr string
		switch out.Stop {
		case StopEndTurn:
			stopStr = "end_turn"
		case StopToolUse:
			stopStr = "tool_use"
		case StopRefusal:
			stopStr = "refusal"
		}
		calls := make([]any, 0, len(out.ToolCalls))
		for _, c := range out.ToolCalls {
			calls = append(calls, map[string]any{
				"call_id":   c.CallID,
				"name":      c.Name,
				"arguments": c.Arguments,
			})
		}
		replay := make([]any, 0, len(out.Replay))
		for _, r := range out.Replay {
			replay = append(replay, r.ToCheckpointValue())
		}
		var usageVal any
		if out.UsageErr == nil {
			usageVal = map[string]any{
				"input_tokens":           out.Usage.InputTokens,
				"cached_tokens":          out.Usage.CachedTokens,
				"cache_write_tokens":     out.Usage.CacheWriteTokens,
				"cache_write_12h_tokens": out.Usage.CacheWrite12hTokens,
				"output_tokens":          out.Usage.OutputTokens,
				"reasoning_tokens":       out.Usage.ReasoningTokens,
			}
		}
		return map[string]any{
			"kind":         "completed",
			"response_id":  out.ResponseID,
			"text":         out.Text,
			"refusal":      out.Refusal,
			"stop":         stopStr,
			"tool_calls":   calls,
			"replay":       replay,
			"usage":        usageVal,
			"service_tier": out.ServiceTier,
			"model":        out.Model,
		}
	case OutcomeIncomplete:
		out := o.Output
		var reasonStr string
		switch o.Reason.Kind {
		case IncompleteMaxOutputTokens:
			reasonStr = "max_output_tokens"
		case IncompleteContentFilter:
			reasonStr = "content_filter"
		case IncompleteOther:
			reasonStr = o.Reason.Other
		}
		replay := make([]any, 0, len(out.Replay))
		for _, r := range out.Replay {
			replay = append(replay, r.ToCheckpointValue())
		}
		return map[string]any{
			"kind":              "incomplete",
			"reason":            reasonStr,
			"partial_tool_call": o.PartialToolCall,
			"text":              out.Text,
			"replay":            replay,
			"has_usage":         out.UsageErr == nil,
		}
	case OutcomeFailed:
		return map[string]any{
			"kind":    "failed",
			"code":    o.Code,
			"message": o.Message,
			"unknown": o.Class.OutcomeUnknown(),
		}
	case OutcomeTruncated:
		return map[string]any{"kind": "truncated"}
	default:
		return map[string]any{"kind": "unknown"}
	}
}
