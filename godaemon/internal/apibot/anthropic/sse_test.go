package anthropic

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/rand"
	"os"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type outcome struct {
	Response string `json:"response,omitempty"`
	Progress []any  `json:"progress,omitempty"`
	Error    string `json:"error,omitempty"`
	Kind     string `json:"kind,omitempty"`
	Message  string `json:"message,omitempty"`
}

func failed(err error) outcome {
	var s *StreamError
	if errors.As(err, &s) && s.API {
		return outcome{Error: "api", Kind: s.Kind, Message: s.Message}
	}
	return outcome{Error: "invalid"}
}

func run(t *testing.T, chunks [][]byte) outcome {
	t.Helper()
	a := NewStreamAssembler()
	for _, c := range chunks {
		if err := a.Feed(c); err != nil {
			return failed(err)
		}
	}
	p := a.Progress()
	var speed any
	if p.Speed != nil {
		speed = *p.Speed
	}
	progress := []any{p.TextTail, float64(p.GeneratedChars), float64(p.OtherBytes), float64(p.InputTokens), float64(p.OutputTokens), float64(p.CacheReadTokens), float64(p.CacheCreationTokens), speed}
	r, err := a.Finish()
	if err != nil {
		return failed(err)
	}
	encoded, err := serdejson.MarshalString(r)
	if err != nil {
		t.Fatal(err)
	}
	return outcome{Response: encoded, Progress: progress}
}

func split(body []byte, size int) [][]byte {
	var out [][]byte
	for len(body) > size {
		out = append(out, body[:size])
		body = body[size:]
	}
	return append(out, body)
}

func TestRustGoldenUnderArbitraryChunking(t *testing.T) {
	raw, err := os.ReadFile("testdata/sse_fixtures.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name    string  `json:"name"`
		BodyHex string  `json:"body_hex"`
		Want    outcome `json:"want"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 20 {
		t.Fatalf("only %d fixtures", len(cases))
	}
	rng := rand.New(rand.NewSource(2456))
	for _, c := range cases {
		body, err := hex.DecodeString(c.BodyHex)
		if err != nil {
			t.Fatal(err)
		}
		check := func(label string, chunks [][]byte) {
			t.Helper()
			if got := run(t, chunks); !reflect.DeepEqual(got, c.Want) {
				t.Fatalf("%s %s:\n got %+v\nwant %+v", c.Name, label, got, c.Want)
			}
		}
		check("whole", [][]byte{body})
		for size := 1; size <= 17; size++ {
			check("fixed", split(body, size))
		}
		for i := 0; i <= len(body); i++ {
			check("two parts", [][]byte{body[:i], body[i:]})
		}
		for range 200 {
			var chunks [][]byte
			for rest := body; len(rest) > 0; {
				n := min(len(rest), rng.Intn(40))
				chunks, rest = append(chunks, rest[:n]), rest[n:]
			}
			check("random", chunks)
		}
	}
}

type event struct {
	name string
	data string
}

func sse(events ...event) []byte {
	var out strings.Builder
	for _, e := range events {
		out.WriteString("event: " + e.name + "\ndata: " + e.data + "\n\n")
	}
	return []byte(out.String())
}

func start() event {
	return event{"message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"stop_reason":null,"usage":{"input_tokens":25,"output_tokens":1,"speed":"standard","service_tier":"standard"}}}`}
}
func stop() event { return event{"message_stop", `{"type":"message_stop"}`} }
func messageDelta(reason, out string) event {
	return event{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"` + reason + `","stop_sequence":null},"usage":{"output_tokens":` + out + `}}`}
}
func blockStart(index, block string) event {
	return event{"content_block_start", `{"type":"content_block_start","index":` + index + `,"content_block":` + block + `}`}
}
func blockDelta(index, delta string) event {
	return event{"content_block_delta", `{"type":"content_block_delta","index":` + index + `,"delta":` + delta + `}`}
}
func blockStop(index string) event {
	return event{"content_block_stop", `{"type":"content_block_stop","index":` + index + `}`}
}

const emptyText = `{"type":"text","text":""}`

func assemble(chunks ...[]byte) (core.Response, error) {
	a := NewStreamAssembler()
	for _, c := range chunks {
		if err := a.Feed(c); err != nil {
			return core.Response{}, err
		}
	}
	return a.Finish()
}

func mustAssemble(t *testing.T, chunks ...[]byte) core.Response {
	t.Helper()
	r, err := assemble(chunks...)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func wantJSON(t *testing.T, got any, want string) {
	t.Helper()
	g, err := serdejson.MarshalString(got)
	if err != nil {
		t.Fatal(err)
	}
	w, err := serdejson.Normalize([]byte(want))
	if err != nil {
		t.Fatal(err)
	}
	if g != string(w) {
		t.Fatalf("got %s want %s", g, w)
	}
}

func TestTextStreamMatchesNonstreamingMessage(t *testing.T) {
	r := mustAssemble(t, sse(start(), blockStart("0", emptyText), event{"ping", `{"type":"ping"}`},
		blockDelta("0", `{"type":"text_delta","text":"Hello"}`), blockDelta("0", `{"type":"text_delta","text":" 世界"}`),
		blockStop("0"), messageDelta("end_turn", "15"), stop()))
	if r.ID != "msg_1" || r.Model != "claude-opus-5-5" || r.StopReason != "end_turn" {
		t.Fatalf("%v", r)
	}
	wantJSON(t, r.Content, `[{"type":"text","text":"Hello 世界"}]`)
	wantJSON(t, r.Usage, `{"input_tokens":25,"output_tokens":15,"speed":"standard","service_tier":"standard"}`)
}

func TestArbitraryChunkSplitsGiveSameResult(t *testing.T) {
	body := sse(start(), blockStart("0", emptyText), blockDelta("0", `{"type":"text_delta","text":"héllo 世界"}`),
		blockStop("0"), messageDelta("end_turn", "3"), stop())
	whole := mustAssemble(t, body)
	for _, size := range []int{1, 2, 3, 7, 13} {
		if r := mustAssemble(t, split(body, size)...); !reflect.DeepEqual(r, whole) {
			t.Fatalf("chunk size %d", size)
		}
	}
}

func TestCRLFCommentsAndMissingFinalBlankLineAreAccepted(t *testing.T) {
	body := ": keepalive\r\n"
	for _, e := range []event{start(), blockStart("0", `{"type":"text","text":"x"}`), messageDelta("end_turn", "2")} {
		body += "event: " + e.name + "\r\ndata: " + e.data + "\r\n\r\n"
	}
	body += "event: message_stop\ndata: " + stop().data
	wantJSON(t, mustAssemble(t, []byte(body)).Content, `[{"type":"text","text":"x"}]`)
}

const toolBlock = `{"type":"tool_use","id":"toolu_1","name":"bash","input":{}}`

func TestToolUseInputJSONIsAssembledAcrossDeltas(t *testing.T) {
	r := mustAssemble(t, sse(start(), blockStart("0", emptyText), blockDelta("0", `{"type":"text_delta","text":"Running."}`), blockStop("0"),
		blockStart("1", toolBlock),
		blockDelta("1", `{"type":"input_json_delta","partial_json":""}`),
		blockDelta("1", `{"type":"input_json_delta","partial_json":"{\"command\": \"ls "}`),
		blockDelta("1", `{"type":"input_json_delta","partial_json":"-la\"}"}`),
		blockStop("1"), messageDelta("tool_use", "40"), stop()))
	wantJSON(t, r.Content[1], `{"type":"tool_use","id":"toolu_1","name":"bash","input":{"command":"ls -la"}}`)
	calls, err := r.Tools()
	if err != nil || len(calls) != 1 || r.StopReason != "tool_use" {
		t.Fatalf("%v %v", calls, err)
	}
}

func TestToolUseWithoutArgumentsGetsEmptyObject(t *testing.T) {
	r := mustAssemble(t, sse(start(), blockStart("0", toolBlock), blockStop("0"), messageDelta("tool_use", "5"), stop()))
	wantJSON(t, r.Content[0].(map[string]any)["input"], `{}`)
}

func TestThinkingWithSignatureAndCompactionBlocks(t *testing.T) {
	r := mustAssemble(t, sse(start(),
		blockStart("0", `{"type":"thinking","thinking":""}`),
		blockDelta("0", `{"type":"thinking_delta","thinking":"step 1. "}`),
		blockDelta("0", `{"type":"thinking_delta","thinking":"step 2."}`),
		blockDelta("0", `{"type":"signature_delta","signature":"EqQB"}`), blockStop("0"),
		blockStart("1", `{"type":"redacted_thinking","data":"abc"}`), blockStop("1"),
		blockStart("2", `{"type":"compaction","content":null}`), blockDelta("2", `{"type":"compaction_delta","content":"Summary."}`), blockStop("2"),
		blockStart("3", emptyText), blockDelta("3", `{"type":"text_delta","text":"done"}`), blockStop("3"),
		event{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":9,"iterations":[{"type":"compaction","input_tokens":100,"output_tokens":20},{"type":"message","input_tokens":30,"output_tokens":9}]}}`},
		stop()))
	wantJSON(t, r.Content, `[{"type":"thinking","thinking":"step 1. step 2.","signature":"EqQB"},{"type":"redacted_thinking","data":"abc"},{"type":"compaction","content":"Summary."},{"type":"text","text":"done"}]`)
	usage := r.Usage.(map[string]any)
	if usage["speed"] != "standard" || blockType(usage["iterations"].([]any)[0]) != "compaction" {
		t.Fatalf("usage %v", usage)
	}
}

func TestWholeCompactionBlockWithoutDeltaIsKept(t *testing.T) {
	const block = `{"type":"compaction","content":"Whole.","signature":"s"}`
	r := mustAssemble(t, sse(start(), blockStart("0", block), blockStop("0"), messageDelta("end_turn", "4"), stop()))
	wantJSON(t, r.Content[0], block)
}

func TestErrorEventMidStreamIsReportedWithKind(t *testing.T) {
	_, err := assemble(sse(start(), blockStart("0", emptyText), event{"error", `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`}))
	if got := failed(err); !reflect.DeepEqual(got, outcome{Error: "api", Kind: "overloaded_error", Message: "Overloaded"}) {
		t.Fatalf("%+v", got)
	}
}

func TestTruncatedOrMalformedStreamsAreInvalid(t *testing.T) {
	for name, body := range map[string][]byte{
		"truncated":   sse(start(), messageDelta("end_turn", "1")),
		"not started": sse(blockStart("0", emptyText)),
		"bad json":    []byte("data: {not json}\n\n"),
		"bad index":   sse(start(), blockStart("2", emptyText)),
		"bad tool":    sse(start(), blockStart("0", toolBlock), blockDelta("0", `{"type":"input_json_delta","partial_json":"{\"a\":"}`), blockStop("0")),
		"after stop":  sse(start(), messageDelta("end_turn", "1"), stop(), event{"ping", `{"type":"ping"}`}),
	} {
		_, err := assemble(body)
		if err == nil || failed(err).Error != "invalid" {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestUnknownEventsAndDeltasAreIgnored(t *testing.T) {
	r := mustAssemble(t, sse(start(), event{"future_event", `{"type":"future_event","x":1}`}, blockStart("0", emptyText),
		blockDelta("0", `{"type":"future_delta","y":2}`), blockStop("0"), messageDelta("end_turn", "1"), stop()))
	wantJSON(t, r.Content, `[`+emptyText+`]`)
}

func TestProgressTracksTailCharsAndReportedUsage(t *testing.T) {
	a := NewStreamAssembler()
	long := strings.Repeat("a", core.TailChars+50)
	if err := a.Feed(sse(start(), blockStart("0", emptyText), blockDelta("0", `{"type":"text_delta","text":"`+long+`"}`), blockDelta("0", `{"type":"text_delta","text":"END"}`))); err != nil {
		t.Fatal(err)
	}
	p := a.Progress()
	if p.InputTokens != 25 || p.GeneratedChars != core.TailChars+53 || utf8.RuneCountInString(p.TextTail) != core.TailChars || !strings.HasSuffix(p.TextTail, "aEND") {
		t.Fatalf("%d %d", p.InputTokens, p.GeneratedChars)
	}
}

func longTextStream(deltas int) []byte {
	events := []event{start(), blockStart("0", emptyText)}
	for i := 0; i < deltas; i++ {
		events = append(events, blockDelta("0", `{"type":"text_delta","text":"abcdefghijklmnopqrst"}`))
	}
	events = append(events, blockStop("0"), messageDelta("end_turn", "1"), stop())
	return sse(events...)
}

func TestLongTextDeltasAccumulateWithoutQuadraticCopies(t *testing.T) {
	body := longTextStream(10_000)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	r := mustAssemble(t, body)
	runtime.ReadMemStats(&after)
	if got := r.Content[0].(map[string]any)["text"]; got != strings.Repeat("abcdefghijklmnopqrst", 10_000) {
		t.Fatalf("accumulated text differs: %d bytes", len(got.(string)))
	}
	if alloc := after.TotalAlloc - before.TotalAlloc; alloc > 256<<20 {
		t.Fatalf("assembling a 200 KB text block allocated %d bytes", alloc)
	}
}

func BenchmarkLongTextDeltas(b *testing.B) {
	body := longTextStream(10_000)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := assemble(body); err != nil {
			b.Fatal(err)
		}
	}
}
