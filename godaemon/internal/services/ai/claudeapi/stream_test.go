package claudeapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const (
	streamStart = "event: ignored\r\ndata: {\"type\":\"message_start\",\"message\":{\"model\":\"claude-sonnet-5-5\",\"usage\":{\"input_tokens\":123,\"output_tokens\":0,\"cache_read_input_tokens\":4}}}\r\n\r\n"
	streamText  = "event: ignored\r\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"完整繁中\"}}\r\n\r\n"
	streamStop  = "event: ignored\r\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"max_tokens\"},\"usage\":{\"output_tokens\":9000}}\r\n\r\n" +
		"event: ignored\r\ndata: {\"type\":\"message_stop\"}\r\n\r\n"
	streamHalf = "data: {\"type\":\"message_delta\",\"delta\":{},\"usage\":{\"output_tokens\":77}}\n\n"
	streamPing = "data: {\"type\":\"ping\"}\n\n"
)

func streamRequest() Request {
	r := request()
	r.MaxTokens, r.Timeout = 128_000, time.Minute
	return r
}

func TestAStreamSplitAnywhereKeepsItsTextUsageAndStopReason(t *testing.T) {
	whole := streamStart + streamText + streamStop
	bytes := make([]string, len(whole))
	for i := range bytes {
		bytes[i] = whole[i : i+1]
	}
	n := ptr[int64]
	want := Outcome{Text: "完整繁中", Model: "claude-sonnet-5-5", StopReason: "max_tokens", Usage: &Usage{InputTokens: n(123), OutputTokens: n(9000), CacheReadInputTokens: n(4)}}
	for name, chunks := range map[string][]string{"whole": {whole}, "byte by byte": bytes} {
		fake := wired(200, nil, 0, errors.New("read after the end"), chunks...)
		got, failed, err := StreamingClient{HTTP: fake}.Send(t.Context(), streamRequest())
		if err != nil || failed != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: got %+v, %v, %+v", name, got, failed, err)
		}
		seen := fake.Seen()
		var body map[string]any
		if len(seen) != 1 || json.Unmarshal(seen[0].Body, &body) != nil || seen[0].Header.Get("X-Api-Key") != testKey || seen[0].Header.Get("Anthropic-Version") != "2023-06-01" {
			t.Fatalf("%s: requests = %+v", name, seen)
		}
		if _, tools := body["tools"]; body["stream"] != true || body["max_tokens"] != 128_000.0 || tools {
			t.Fatalf("%s: body = %s", name, seen[0].Body)
		}
	}
}

func TestAStreamCutMidwayBooksWhatItAlreadyCostAndIsNotSentAgain(t *testing.T) {
	n := ptr[int64]
	known := &Usage{InputTokens: n(123), OutputTokens: n(77), CacheReadInputTokens: n(4)}
	for name, row := range map[string]struct {
		fake  *portstest.FakeAPIHTTP
		kind  Kind
		usage *Usage
	}{
		"closed before the end":       {wired(200, nil, 0, io.EOF, streamStart+streamHalf), KindServer, known},
		"connection lost":             {wired(200, nil, 0, errors.New("reset"), streamStart+streamHalf), KindServer, known},
		"error event":                 {wired(200, nil, 0, io.EOF, streamStart+streamHalf+"data: {\"type\":\"error\"}\n"), KindServer, known},
		"unreadable event":            {wired(200, nil, 0, io.EOF, streamStart+streamHalf+"data: {bad}\n"), KindServer, known},
		"broken text":                 {wired(200, nil, 0, io.EOF, streamStart+streamHalf+": \xff\n"+streamStop), KindServer, known},
		"before any answer was begun": {wired(200, nil, 0, io.EOF, streamPing), KindServer, nil},
		"stalled":                     {wired(200, nil, 0, errStall, streamStart+streamHalf), KindTimeout, known},
		"output not known yet":        {wired(200, nil, 0, io.EOF, streamStart), KindServer, &Usage{InputTokens: n(123), CacheReadInputTokens: n(4)}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				dir := t.TempDir()
				api := &API{Clock: newAPIClock(), Ledger: &Ledger{}}
				api.Spend = &SpendLog{Files: localfs.New(), Clock: api.Clock, Path: SpendPath(dir)}
				out, failed, err := api.Recorded(t.Context(), StreamingClient{HTTP: row.fake}, streamRequest(), "changelog_translate", func(Outcome) Kind { return "" })
				if kindOf(err) != row.kind || out.Text != "" || !reflect.DeepEqual(failed, row.usage) {
					t.Fatalf("got %+v, %+v, %+v", out, failed, err)
				}
				if row.kind == KindServer && err.Status != 502 {
					t.Fatalf("status = %d, want 502", err.Status)
				}
				rows := api.Ledger.Snapshot(10)["rows"].([]any)
				if len(rows) != 1 || len(row.fake.Seen()) != 1 {
					t.Fatalf("%d rows after %d requests, want one of each", len(rows), len(row.fake.Seen()))
				}
				var input, output uint64
				if row.usage != nil {
					input = uint64(*row.usage.InputTokens)
					if row.usage.OutputTokens != nil {
						output = uint64(*row.usage.OutputTokens)
					}
				}
				if r := rows[0].(map[string]any); r["input_tokens"] != input || r["output_tokens"] != output || r["ok"] != false {
					t.Fatalf("ledger = %v, want %d in and %d out", r, input, output)
				}
				since, _ := rstime.ParseRFC3339("2000-01-01T00:00:00Z")
				if spent := ReadSpendSince(t.Context(), localfs.New(), dir, since); len(spent) != 0 {
					t.Fatalf("a failed call was written down as finished spend: %v", spent)
				}
			})
		})
	}
}

func TestAStreamRefusedUpFrontIsClassified(t *testing.T) {
	for name, row := range map[string]struct {
		fake   *portstest.FakeAPIHTTP
		kind   Kind
		status uint16
		retry  *uint64
	}{
		"rate limited": {wired(429, http.Header{"Retry-After": {"7"}}, 0, io.EOF, streamStart), KindRateLimited, 0, ptr(uint64(7))},
		"bad key":      {wired(401, nil, 0, io.EOF, testKey), KindAuth, 401, nil},
		"redirected":   {wired(307, nil, 0, io.EOF), KindRejected, 307, nil},
		"overloaded":   {wired(529, nil, 0, io.EOF), KindServer, 529, nil},
		"unreachable":  {&portstest.FakeAPIHTTP{}, KindNetwork, 0, nil},
	} {
		_, failed, err := StreamingClient{HTTP: row.fake}.Send(t.Context(), streamRequest())
		if err == nil || err.Kind != row.kind || err.Status != row.status || !reflect.DeepEqual(err.RetryAfterSecs, row.retry) || failed != nil || len(row.fake.Seen()) != 1 || strings.Contains(err.Error(), testKey) {
			t.Errorf("%s: got %v, %+v after %d requests", name, failed, err, len(row.fake.Seen()))
		}
	}
}

func TestAStreamEndsWhenItGoesQuietOrRunsForTenMinutesNotBefore(t *testing.T) {
	pings := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = streamPing
		}
		return out
	}
	waiting := &portstest.FakeAPIHTTP{Handle: func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}}
	n := ptr[int64]
	for name, row := range map[string]struct {
		fake  *portstest.FakeAPIHTTP
		after time.Duration
		kind  Kind
		usage *Usage
	}{
		"no answer at all":                    {waiting, time.Minute, KindTimeout, nil},
		"quiet after a while":                 {wired(200, nil, 40*time.Second, errStall, streamStart, streamPing), 80*time.Second + time.Minute, KindTimeout, &Usage{InputTokens: n(123), CacheReadInputTokens: n(4)}},
		"alive beyond the quiet limit":        {wired(200, nil, 50*time.Second, io.EOF, append(pings(8), streamStart+streamText+streamStop)...), 450 * time.Second, "", nil},
		"pings for ever":                      {wired(200, nil, 20*time.Second, io.EOF, pings(1000)...), 10 * time.Minute, KindTimeout, nil},
		"answering for ever, with known cost": {wired(200, nil, 20*time.Second, io.EOF, append([]string{streamStart}, pings(1000)...)...), 10 * time.Minute, KindTimeout, &Usage{InputTokens: n(123), CacheReadInputTokens: n(4)}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				out, failed, err := StreamingClient{HTTP: row.fake}.Send(t.Context(), streamRequest())
				if took := time.Since(start); kindOf(err) != row.kind || took != row.after || !reflect.DeepEqual(failed, row.usage) || len(row.fake.Seen()) != 1 {
					t.Fatalf("got %+v, %+v after %s and %d requests", failed, err, took, len(row.fake.Seen()))
				}
				if row.kind == "" && out.Text != "完整繁中" {
					t.Fatalf("text = %q", out.Text)
				}
			})
		})
	}
}

func TestAStreamStoppedByItsCallerSaysSo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, failed, err := StreamingClient{HTTP: wired(200, nil, 0, errStall, streamStart+streamHalf)}.Send(ctx, streamRequest())
		if kindOf(err) != KindCancelled || failed == nil || *failed.OutputTokens != 77 {
			t.Fatalf("got %+v, %+v", failed, err)
		}
	})
}

func TestEachModelMayWriteItsOwnMaximum(t *testing.T) {
	for model, want := range map[string]uint32{
		"claude-sonnet-5-5": 128_000, "claude-haiku-5-5": 128_000, "claude-sonnet-4-5-20250929": 64_000, "claude-opus-4-1-20250805": 32_000,
		"claude-3-5-sonnet-20241022": 8192, "custom-future-model": 64_000, "claude-sonnet-50": 64_000, "claude-sonnet-4-6": 128_000,
		"claude-opus-4-1-latest": 32_000, "claude-opus-4-1-2025080": 64_000,
	} {
		if got := ModelOutputTokens(model); got != want {
			t.Errorf("%s: got %d, want %d", model, got, want)
		}
	}
}

func TestAStreamLineThatIsValidJSONButNotAnObjectIsSkippedAndBrokenJSONFails(t *testing.T) {
	t.Parallel()
	for _, line := range []string{"null", "1", "[]", `"text"`, "true"} {
		e := &streamEvents{}
		if err := e.feed([]byte("data: " + line + "\ndata: {\"type\":\"message_stop\"}\n")); err != nil {
			t.Errorf("%s: %v", line, err)
		}
		if !e.done {
			t.Errorf("%s: the events after it were not read", line)
		}
	}
	for _, line := range []string{"", "{bad}", "1 2", "[", "nul"} {
		if err := (&streamEvents{}).feed([]byte("data: " + line + "\n")); err == nil {
			t.Errorf("%q must fail the stream", line)
		}
	}
}

type endlessBody struct {
	unit  []byte
	limit int
	read  int
	tail  string
}

func (b *endlessBody) Read(p []byte) (int, error) {
	if b.read >= b.limit {
		if b.tail == "" {
			return 0, io.EOF
		}
		n := copy(p, b.tail)
		b.tail = b.tail[n:]
		return n, nil
	}
	n := 0
	for n < len(p) && b.read < b.limit {
		k := copy(p[n:], b.unit[b.read%len(b.unit):])
		n += k
		b.read += k
	}
	return n, nil
}

func (b *endlessBody) Close() error { return nil }

func TestAnOversizedStreamFailsOnceItPassesTheResponseCap(t *testing.T) {
	t.Parallel()
	text := "data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"" + strings.Repeat("x", 4000) + "\"}}\n\n"
	for name, unit := range map[string]string{
		"one line that never ends": "x",
		"text that never stops":    text,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body := &endlessBody{unit: []byte(unit), limit: 3 * core.MaxResponseCap, tail: "data: {\"type\":\"message_stop\"}\n"}
			fake := &portstest.FakeAPIHTTP{Handle: func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: body}, nil
			}}
			_, _, err := StreamingClient{HTTP: fake}.Send(t.Context(), streamRequest())
			if err == nil || err.Kind != KindBadResponse {
				t.Fatalf("an oversized stream = %+v, want %s", err, KindBadResponse)
			}
			if body.read >= 2*core.MaxResponseCap {
				t.Fatalf("read %d bytes for a %d byte cap", body.read, core.MaxResponseCap)
			}
		})
	}
}
