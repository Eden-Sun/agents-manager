package voice

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/creditwatch"
)

type spendRecorderFunc func(ctx context.Context, useCase, model string, usage *claudeapi.Usage)

func (f spendRecorderFunc) Record(ctx context.Context, useCase, model string, usage *claudeapi.Usage) {
	f(ctx, useCase, model, usage)
}

func (f spendRecorderFunc) RecordProvider(context.Context, string, string, string, *claudeapi.Usage) {
}

func (f spendRecorderFunc) RecordUncertain(context.Context, string, string, string) {}

const quotaBody = `{"error":{"code":"credit_balance_exhausted","type":"insufficient_quota","message":"You have no credits remaining."}}`
const geminiOKBody = `{"candidates":[{"content":{"parts":[{"text":"你好世界"}]},"finishReason":"STOP"}]}`

type fallbackCounter struct {
	openai atomic.Int32
	gemini atomic.Int32
	body   atomic.Value
}

func fallbackService(t *testing.T, settings Settings, openaiResolverErr error, port ports.APIHTTPPort) (*Service, *sql.DB) {
	t.Helper()
	s, rw := newService(t, port)
	s.Settings = func(context.Context) Settings { return settings }
	if openaiResolverErr != nil {
		s.Endpoint = func(context.Context) (string, string, error) { return "", "", openaiResolverErr }
	}
	s.GeminiEndpoint = func(context.Context) (string, string, error) {
		return "http://127.0.0.1:9/v1beta/models/gemini-4-hydrogen:generateContent", "k-gemini", nil
	}
	return s, rw
}

func routingPort(c *fallbackCounter, openaiFn, geminiFn func(*http.Request) (*http.Response, error)) roundTrip {
	return func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "generateContent") {
			c.gemini.Add(1)
			raw, _ := io.ReadAll(r.Body)
			c.body.Store(raw)
			return geminiFn(r)
		}
		c.openai.Add(1)
		return openaiFn(r)
	}
}

func okOpenAI(text string) func(*http.Request) (*http.Response, error) {
	return func(*http.Request) (*http.Response, error) { return reply(200, `{"text":"`+text+`"}`), nil }
}

func okGemini(*http.Request) (*http.Response, error) { return reply(200, geminiOKBody), nil }

func TestFallbackTriggersReachGemini(t *testing.T) {
	cases := []struct {
		name string
		open func(*http.Request) (*http.Response, error)
	}{
		{"no credits", func(*http.Request) (*http.Response, error) { return reply(429, quotaBody), nil }},
		{"rate limited", func(*http.Request) (*http.Response, error) { return reply(429, `{"error":{"type":"requests"}}`), nil }},
		{"server error", func(*http.Request) (*http.Response, error) { return reply(503, `{}`), nil }},
		{"connection failure", func(*http.Request) (*http.Response, error) { return nil, errors.New("dial tcp: connection refused") }},
		{"timeout", func(*http.Request) (*http.Response, error) {
			return nil, fmt.Errorf("post: %w", context.DeadlineExceeded)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &fallbackCounter{}
			st := Settings{Enabled: true, Provider: ProviderOpenAI, Backup: true}
			s, _ := fallbackService(t, st, nil, routingPort(c, tc.open, okGemini))
			r := transcribe(s, testID, fixture(t, "short.ogg"))
			if r.Err != nil || r.Transcript.Text != "你好世界" {
				t.Fatalf("result=%+v err=%v", r.Transcript, r.Err)
			}
			if c.openai.Load() != 1 || c.gemini.Load() != 1 {
				t.Fatalf("calls openai=%d gemini=%d", c.openai.Load(), c.gemini.Load())
			}
		})
	}
}

func TestFallbackOnMissingKey(t *testing.T) {
	c := &fallbackCounter{}
	st := Settings{Enabled: true, Provider: ProviderOpenAI, Backup: true}
	s, _ := fallbackService(t, st, ErrKey, routingPort(c, okOpenAI("unused"), okGemini))
	r := transcribe(s, testID, fixture(t, "short.ogg"))
	if r.Err != nil || r.Transcript.Text != "你好世界" {
		t.Fatalf("result=%+v err=%v", r.Transcript, r.Err)
	}
	if c.openai.Load() != 0 || c.gemini.Load() != 1 {
		t.Fatalf("calls openai=%d gemini=%d", c.openai.Load(), c.gemini.Load())
	}
}

func TestNoFallbackOnBadAudioOrOther4xx(t *testing.T) {
	cases := []struct {
		name   string
		open   func(*http.Request) (*http.Response, error)
		reason string
	}{
		{"bad audio", func(*http.Request) (*http.Response, error) {
			return reply(400, `{"error":{"code":"invalid_audio"}}`), nil
		}, "transcription_upstream_error"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &fallbackCounter{}
			st := Settings{Enabled: true, Provider: ProviderOpenAI, Backup: true}
			s, _ := fallbackService(t, st, nil, routingPort(c, tc.open, okGemini))
			r := transcribe(s, testID, fixture(t, "short.ogg"))
			if reason(r) != tc.reason {
				t.Fatalf("reason=%q err=%v", reason(r), r.Err)
			}
			if c.gemini.Load() != 0 {
				t.Fatalf("gemini must not be called, calls=%d", c.gemini.Load())
			}
		})
	}
}

func TestBothProvidersFailNamesBothReasons(t *testing.T) {
	c := &fallbackCounter{}
	open := func(*http.Request) (*http.Response, error) { return reply(503, `{}`), nil }
	gem := func(*http.Request) (*http.Response, error) { return reply(500, `{}`), nil }
	st := Settings{Enabled: true, Provider: ProviderOpenAI, Backup: true}
	s, _ := fallbackService(t, st, nil, routingPort(c, open, gem))
	r := transcribe(s, testID, fixture(t, "short.ogg"))
	var e Error
	if !errors.As(r.Err, &e) || e.Code != ErrAllProvidersFailedCode {
		t.Fatalf("err=%v", r.Err)
	}
	if !strings.Contains(e.Detail, "transcription_upstream_error") || e.Status != http.StatusBadGateway {
		t.Fatalf("detail=%q status=%d", e.Detail, e.Status)
	}
	body := e.Body()
	if body["detail"] != e.Detail || body["reason"] != ErrAllProvidersFailedCode {
		t.Fatalf("body=%v", body)
	}
}

func TestPrimaryGeminiWithOpenAIBackup(t *testing.T) {
	c := &fallbackCounter{}
	gem := func(*http.Request) (*http.Response, error) { return reply(503, `{}`), nil }
	st := Settings{Enabled: true, Provider: ProviderGemini, Backup: true}
	s, _ := fallbackService(t, st, nil, routingPort(c, okOpenAI("來自備援"), gem))
	r := transcribe(s, testID, fixture(t, "short.ogg"))
	if r.Err != nil || r.Transcript.Text != "來自備援" {
		t.Fatalf("result=%+v err=%v", r.Transcript, r.Err)
	}
	if c.gemini.Load() != 1 || c.openai.Load() != 1 {
		t.Fatalf("calls gemini=%d openai=%d", c.gemini.Load(), c.openai.Load())
	}
}

func TestPrimaryGeminiSuccessSkipsOpenAI(t *testing.T) {
	c := &fallbackCounter{}
	st := Settings{Enabled: true, Provider: ProviderGemini, Backup: true}
	s, _ := fallbackService(t, st, nil, routingPort(c, okOpenAI("unused"), okGemini))
	r := transcribe(s, testID, fixture(t, "short.ogg"))
	if r.Err != nil || r.Transcript.Text != "你好世界" {
		t.Fatalf("result=%+v err=%v", r.Transcript, r.Err)
	}
	if c.openai.Load() != 0 {
		t.Fatalf("openai must not be called, calls=%d", c.openai.Load())
	}
}

func TestBackupDisabledNeverCallsGemini(t *testing.T) {
	c := &fallbackCounter{}
	open := func(*http.Request) (*http.Response, error) { return reply(503, `{}`), nil }
	st := Settings{Enabled: true, Provider: ProviderOpenAI, Backup: false}
	s, _ := fallbackService(t, st, nil, routingPort(c, open, okGemini))
	r := transcribe(s, testID, fixture(t, "short.ogg"))
	if reason(r) != "transcription_upstream_error" {
		t.Fatalf("reason=%q err=%v", reason(r), r.Err)
	}
	if c.gemini.Load() != 0 {
		t.Fatalf("gemini must not be called, calls=%d", c.gemini.Load())
	}
}

func TestGemini402IsNoCreditsBut429IsRateLimited(t *testing.T) {
	creditwatch.Clear(creditwatch.ProviderGemini)
	defer creditwatch.Clear(creditwatch.ProviderGemini)
	c := &fallbackCounter{}
	gem := func(*http.Request) (*http.Response, error) {
		return reply(402, `{"error":{"status":"FAILED_PRECONDITION"}}`), nil
	}
	st := Settings{Enabled: true, Provider: ProviderOpenAI, Backup: true}
	s, _ := fallbackService(t, st, ErrKey, routingPort(c, okOpenAI("unused"), gem))
	r := transcribe(s, testID, fixture(t, "short.ogg"))
	var e Error
	if !errors.As(r.Err, &e) || e.Code != ErrAllProvidersFailedCode || !strings.Contains(e.Detail, "transcription_no_credits") {
		t.Fatalf("err=%v", r.Err)
	}
	if creditwatch.Since(creditwatch.ProviderGemini) == nil {
		t.Fatal("gemini 402 exhaustion must be recorded")
	}
	creditwatch.Clear(creditwatch.ProviderGemini)
	c2 := &fallbackCounter{}
	gem429 := func(*http.Request) (*http.Response, error) {
		return reply(429, `{"error":{"status":"RESOURCE_EXHAUSTED","message":"quota exceeded for metric"}}`), nil
	}
	s2, _ := fallbackService(t, st, ErrKey, routingPort(c2, okOpenAI("unused"), gem429))
	r2 := transcribe(s2, nextID, fixture(t, "short.ogg"))
	var e2 Error
	if !errors.As(r2.Err, &e2) || !strings.Contains(e2.Detail, "transcription_rate_limited") {
		t.Fatalf("err=%v", r2.Err)
	}
	if creditwatch.Since(creditwatch.ProviderGemini) != nil {
		t.Fatal("a plain 429 rate limit must not record credit exhaustion")
	}
}

func TestGeminiInvalidKey400IsKeyErrorAndFallsBack(t *testing.T) {
	c := &fallbackCounter{}
	gem := func(*http.Request) (*http.Response, error) {
		return reply(400, `{"error":{"status":"INVALID_ARGUMENT","message":"API_KEY_INVALID"}}`), nil
	}
	st := Settings{Enabled: true, Provider: ProviderGemini, Backup: true}
	s, _ := fallbackService(t, st, nil, routingPort(c, okOpenAI("來自備援"), gem))
	r := transcribe(s, testID, fixture(t, "short.ogg"))
	if r.Err != nil || r.Transcript.Text != "來自備援" {
		t.Fatalf("result=%+v err=%v", r.Transcript, r.Err)
	}
	if c.gemini.Load() != 1 || c.openai.Load() != 1 {
		t.Fatalf("calls gemini=%d openai=%d", c.gemini.Load(), c.openai.Load())
	}
}

func TestMp4ToAacForGemini(t *testing.T) {
	c := &fallbackCounter{}
	st := Settings{Enabled: true, Provider: ProviderOpenAI, Backup: true}
	s, _ := fallbackService(t, st, ErrKey, routingPort(c, okOpenAI("unused"), okGemini))
	r := transcribe(s, testID, fixture(t, "fragmented.mp4"))
	if r.Err != nil || r.Transcript.Text != "你好世界" {
		t.Fatalf("result=%+v err=%v", r.Transcript, r.Err)
	}
	if c.gemini.Load() != 1 {
		t.Fatalf("gemini calls=%d, want 1", c.gemini.Load())
	}
	raw, ok := c.body.Load().([]byte)
	if !ok {
		t.Fatal("gemini body not captured")
	}
	var payload struct {
		Contents []struct {
			Parts []struct {
				InlineData *struct {
					MimeType string `json:"mimeType"`
					Data     string `json:"data"`
				} `json:"inlineData"`
			} `json:"parts"`
		} `json:"contents"`
	}
	if err := serdejson.Unmarshal(raw, &payload); err != nil || len(payload.Contents) != 1 {
		t.Fatalf("payload err=%v", err)
	}
	inline := payload.Contents[0].Parts[1].InlineData
	if inline == nil || inline.MimeType != "audio/aac" {
		t.Fatalf("inline=%+v", inline)
	}
	decoded, err := base64.StdEncoding.DecodeString(inline.Data)
	if err != nil {
		t.Fatal(err)
	}
	frames := parseADTSFrames(t, decoded)
	d, err := demuxMp4(fixture(t, "fragmented.mp4"))
	if err != nil || d.tail != nil {
		t.Fatalf("demux err=%v tail=%v", err, d.tail)
	}
	if len(frames) != len(d.packets) {
		t.Fatalf("adts frames=%d packets=%d", len(frames), len(d.packets))
	}
	track := d.tracks[0]
	for i, fr := range frames {
		if fr.profile != 1 || fr.rate != track.aacRate || fr.channels != byte(track.channels) {
			t.Fatalf("frame %d profile=%d rate=%d channels=%d, want 1/%d/%d", i, fr.profile, fr.rate, fr.channels, track.aacRate, track.channels)
		}
		if string(fr.payload) != string(d.packets[i].data) {
			t.Fatalf("frame %d payload mismatch", i)
		}
	}
}

type adtsFrame struct {
	profile  byte
	rate     uint32
	channels byte
	payload  []byte
}

func parseADTSFrames(t *testing.T, b []byte) []adtsFrame {
	t.Helper()
	var out []adtsFrame
	for len(b) > 0 {
		if len(b) < 7 || b[0] != 0xFF || b[1]&0xF0 != 0xF0 {
			t.Fatalf("bad ADTS sync")
		}
		profile := (b[2] >> 6) & 3
		rateIdx := (b[2] >> 2) & 0xF
		channels := ((b[2] & 1) << 2) | (b[3] >> 6)
		frameLen := int(b[3]&1)<<11 | int(b[4])<<3 | int(b[5]>>5)
		if frameLen < 7 || frameLen > len(b) {
			t.Fatalf("bad ADTS frame length %d", frameLen)
		}
		if int(rateIdx) >= len(aacRates) {
			t.Fatalf("bad rate index %d", rateIdx)
		}
		out = append(out, adtsFrame{profile: profile, rate: aacRates[rateIdx], channels: channels, payload: b[7:frameLen]})
		b = b[frameLen:]
	}
	return out
}

func TestAacToADTSRefusesWhatItCannotCarry(t *testing.T) {
	track := demuxTrack{id: 1, audio: true, codec: codecAAC, aacRate: 48000, channels: 2}
	if _, err := aacToADTS(track, []demuxPacket{{track: 1, data: make([]byte, 9000)}}); err == nil {
		t.Fatal("oversize frame must be refused")
	}
	track.channels = 0
	if _, err := aacToADTS(track, []demuxPacket{{track: 1, data: []byte{1, 2, 3}}}); err == nil {
		t.Fatal("PCE channel config must be refused")
	}
	track.channels = 8
	if _, err := aacToADTS(track, []demuxPacket{{track: 1, data: []byte{1, 2, 3}}}); err == nil {
		t.Fatal("more than 7 channels must be refused")
	}
	track.channels = 2
	track.aacRate = 12345
	if _, err := aacToADTS(track, []demuxPacket{{track: 1, data: []byte{1, 2, 3}}}); err == nil {
		t.Fatal("non-ADTS sample rate must be refused")
	}
}

func TestWebmRemuxedToOggForGemini(t *testing.T) {
	ogg, err := remuxWebmToOgg(fixture(t, "short.webm"))
	if err != nil {
		t.Fatal(err)
	}
	format, err := ValidateAudio(ogg)
	if err != nil || format != FormatOgg {
		t.Fatalf("remuxed validate format=%v err=%v", format, err)
	}
	c := &fallbackCounter{}
	open := func(*http.Request) (*http.Response, error) { return reply(503, `{}`), nil }
	st := Settings{Enabled: true, Provider: ProviderOpenAI, Backup: true}
	s, _ := fallbackService(t, st, nil, routingPort(c, open, okGemini))
	r := transcribe(s, testID, fixture(t, "short.webm"))
	if r.Err != nil || r.Transcript.Text != "你好世界" {
		t.Fatalf("result=%+v err=%v", r.Transcript, r.Err)
	}
	raw, ok := c.body.Load().([]byte)
	if !ok {
		t.Fatal("gemini body not captured")
	}
	var payload struct {
		Contents []struct {
			Parts []struct {
				InlineData *struct {
					MimeType string `json:"mimeType"`
					Data     string `json:"data"`
				} `json:"inlineData"`
			} `json:"parts"`
		} `json:"contents"`
	}
	if err := serdejson.Unmarshal(raw, &payload); err != nil || len(payload.Contents) != 1 || len(payload.Contents[0].Parts) != 2 {
		t.Fatalf("payload err=%v parts=%v", err, payload.Contents)
	}
	inline := payload.Contents[0].Parts[1].InlineData
	if inline == nil || inline.MimeType != "audio/ogg" {
		t.Fatalf("inline=%+v", inline)
	}
	decoded, err := base64.StdEncoding.DecodeString(inline.Data)
	if err != nil {
		t.Fatal(err)
	}
	if f, err := ValidateAudio(decoded); err != nil || f != FormatOgg {
		t.Fatalf("sent audio validate format=%v err=%v", f, err)
	}
}

func TestFallbackSharesOneAdmissionRow(t *testing.T) {
	c := &fallbackCounter{}
	open := func(*http.Request) (*http.Response, error) { return reply(503, `{}`), nil }
	st := Settings{Enabled: true, Provider: ProviderOpenAI, Backup: true}
	s, rw := fallbackService(t, st, nil, routingPort(c, open, okGemini))
	r := transcribe(s, testID, fixture(t, "short.ogg"))
	if r.Err != nil {
		t.Fatalf("err=%v", r.Err)
	}
	if n := rows(t, rw); n != 1 {
		t.Fatalf("admission rows=%d, want 1", n)
	}
}

type oggPageInfo struct {
	flags   byte
	granule int64
	packets [][]byte
}

func parseOggPages(t *testing.T, b []byte) []oggPageInfo {
	t.Helper()
	var pages []oggPageInfo
	for len(b) > 0 {
		if len(b) < 27 || string(b[:5]) != "OggS\x00" {
			t.Fatal("bad ogg page header")
		}
		n := int(b[26])
		table := b[27 : 27+n]
		body := b[27+n:]
		var packets [][]byte
		var cur []byte
		off := 0
		for _, segLen := range table {
			cur = append(cur, body[off:off+int(segLen)]...)
			off += int(segLen)
			if segLen < 255 {
				packets = append(packets, cur)
				cur = nil
			}
		}
		granule := int64(uint64(binaryLEUint64(b[6:14])))
		pages = append(pages, oggPageInfo{flags: b[5], granule: granule, packets: packets})
		b = body[off:]
	}
	return pages
}

func binaryLEUint64(b []byte) uint64 {
	var v uint64
	for i := len(b) - 1; i >= 0; i-- {
		v = v<<8 | uint64(b[i])
	}
	return v
}

func TestRemuxOggPagesFollowRFC7845(t *testing.T) {
	ogg, err := remuxWebmToOgg(fixture(t, "short.webm"))
	if err != nil {
		t.Fatal(err)
	}
	pages := parseOggPages(t, ogg)
	if len(pages) < 3 {
		t.Fatalf("pages=%d, want at least head/tags/audio", len(pages))
	}
	if pages[0].flags&2 == 0 || pages[0].granule != 0 || len(pages[0].packets) != 1 || !strings.HasPrefix(string(pages[0].packets[0]), "OpusHead") {
		t.Fatalf("first page must be OpusHead alone: %+v", pages[0])
	}
	if len(pages[1].packets) != 1 || !strings.HasPrefix(string(pages[1].packets[0]), "OpusTags") {
		t.Fatalf("second page must be OpusTags alone: %d packets", len(pages[1].packets))
	}
	for i, p := range pages {
		if i > 0 && p.flags&2 != 0 {
			t.Fatalf("page %d must not be BOS", i)
		}
		isLast := i == len(pages)-1
		if isLast && p.flags&4 == 0 {
			t.Fatal("last page must be EOS")
		}
		if !isLast && p.flags&4 != 0 {
			t.Fatalf("page %d must not be EOS early", i)
		}
	}
	_, patched, err := Sniff(fixture(t, "short.webm"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := demuxWebm(patched)
	if err != nil {
		t.Fatal(err)
	}
	var total uint64
	for _, p := range d.packets {
		samples, ok := OpusSamples(p.data)
		if !ok {
			t.Fatal("fixture packet has no opus samples")
		}
		total += samples
	}
	last := pages[len(pages)-1]
	if last.granule != int64(total) {
		t.Fatalf("last granule=%d, want total samples %d", last.granule, total)
	}
	prev := int64(0)
	for i, p := range pages {
		if p.granule == -1 {
			continue
		}
		if p.granule < prev {
			t.Fatalf("page %d granule %d goes backwards from %d", i, p.granule, prev)
		}
		prev = p.granule
	}
}

func TestOggMuxPacketSpanningPages(t *testing.T) {
	head := []byte("OpusHead-test")
	tags := []byte("OpusTags-test")
	big := make([]byte, 600)
	for i := range big {
		big[i] = byte(i)
	}
	packets := []oggPacket{{data: head, flushAfter: true}, {data: tags, flushAfter: true}}
	for i := 0; i < 254; i++ {
		packets = append(packets, oggPacket{data: []byte{byte(i), 1, 2}, samples: 480})
	}
	packets = append(packets, oggPacket{data: big, samples: 960})
	out := oggMux(packets)
	if err := ValidateOggPages(out); err != nil {
		t.Fatalf("ValidateOggPages err=%v", err)
	}
	got := oggPackets(out)
	if len(got) != len(packets) {
		t.Fatalf("packets=%d want %d", len(got), len(packets))
	}
	for i, p := range packets {
		if string(got[i]) != string(p.data) {
			t.Fatalf("packet %d mismatch", i)
		}
	}
	pages := parseOggPages(t, out)
	if len(pages[0].packets) != 1 || string(pages[0].packets[0]) != string(head) {
		t.Fatal("head must be alone on first page")
	}
	foundSpan := false
	for i, p := range pages {
		if p.granule == -1 {
			foundSpan = true
			if i+1 >= len(pages) || pages[i+1].flags&1 == 0 {
				t.Fatalf("page %d granule -1 but next page not continued", i)
			}
		}
	}
	if !foundSpan {
		t.Fatal("expected a page ending mid-packet with granule -1")
	}
}

func TestGeminiThoughtPartsAndFinishReasons(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"thought skipped", `{"candidates":[{"content":{"parts":[{"text":"思考內容","thought":true},{"text":"真正的轉錄"}]},"finishReason":"STOP"}]}`, "真正的轉錄"},
		{"max tokens falls back", `{"candidates":[{"content":{"parts":[{"text":"切一半"}]},"finishReason":"MAX_TOKENS"}]}`, "來自備援"},
		{"safety empty falls back", `{"candidates":[{"content":{"parts":[]},"finishReason":"SAFETY"}]}`, "來自備援"},
		{"only thought falls back", `{"candidates":[{"content":{"parts":[{"text":"只有思考","thought":true}]},"finishReason":"STOP"}]}`, "來自備援"},
		{"blocked prompt falls back", `{"promptFeedback":{"blockReason":"SAFETY"}}`, "來自備援"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &fallbackCounter{}
			gem := func(*http.Request) (*http.Response, error) { return reply(200, tc.body), nil }
			st := Settings{Enabled: true, Provider: ProviderGemini, Backup: true}
			s, _ := fallbackService(t, st, nil, routingPort(c, okOpenAI("來自備援"), gem))
			r := transcribe(s, testID, fixture(t, "short.ogg"))
			if r.Err != nil || r.Transcript.Text != tc.want {
				t.Fatalf("result=%+v err=%v, want %q", r.Transcript, r.Err, tc.want)
			}
		})
	}
}

func TestGeminiCutOffReplyIsNotSuccess(t *testing.T) {
	c := &fallbackCounter{}
	gem := func(*http.Request) (*http.Response, error) {
		return reply(200, `{"candidates":[{"content":{"parts":[{"text":"切一半"}]},"finishReason":"MAX_TOKENS"}]}`), nil
	}
	st := Settings{Enabled: true, Provider: ProviderGemini, Backup: false}
	s, _ := fallbackService(t, st, nil, routingPort(c, okOpenAI("unused"), gem))
	r := transcribe(s, testID, fixture(t, "short.ogg"))
	if reason(r) != "transcription_upstream_error" {
		t.Fatalf("reason=%q err=%v, want upstream error not partial text", reason(r), r.Err)
	}
	if r.Transcript.Text != "" {
		t.Fatalf("text=%q must be empty", r.Transcript.Text)
	}
}

func TestOpenAIAuthErrorsFallBack(t *testing.T) {
	for _, status := range []int{401, 403} {
		c := &fallbackCounter{}
		open := func(*http.Request) (*http.Response, error) { return reply(status, `{}`), nil }
		st := Settings{Enabled: true, Provider: ProviderOpenAI, Backup: true}
		s, _ := fallbackService(t, st, nil, routingPort(c, open, okGemini))
		r := transcribe(s, testID, fixture(t, "short.ogg"))
		if r.Err != nil || r.Transcript.Text != "你好世界" {
			t.Fatalf("status %d: result=%+v err=%v", status, r.Transcript, r.Err)
		}
		if c.gemini.Load() != 1 {
			t.Fatalf("status %d: gemini calls=%d, want 1", status, c.gemini.Load())
		}
	}
}

func TestSharedAttemptBudgetLeavesBackupTime(t *testing.T) {
	oldAttempt, oldBudget := attemptTimeout, totalAttemptsBudget
	attemptTimeout, totalAttemptsBudget = 60*time.Millisecond, 120*time.Millisecond
	defer func() { attemptTimeout, totalAttemptsBudget = oldAttempt, oldBudget }()
	var geminiSawDeadline atomic.Bool
	c := &fallbackCounter{}
	open := func(r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	gem := func(r *http.Request) (*http.Response, error) {
		if _, ok := r.Context().Deadline(); ok {
			geminiSawDeadline.Store(true)
		}
		return reply(200, geminiOKBody), nil
	}
	st := Settings{Enabled: true, Provider: ProviderOpenAI, Backup: true}
	s, _ := fallbackService(t, st, nil, routingPort(c, open, gem))
	r := transcribe(s, testID, fixture(t, "short.ogg"))
	if r.Err != nil || r.Transcript.Text != "你好世界" {
		t.Fatalf("result=%+v err=%v", r.Transcript, r.Err)
	}
	if !geminiSawDeadline.Load() {
		t.Fatal("backup attempt must run under the shared budget deadline")
	}
}

func TestGeminiVoiceRecordsSpendWithUsage(t *testing.T) {
	type spent struct {
		useCase, model string
		in, out        int64
	}
	var got []spent
	capture := func(svc *Service) {
		svc.Spend = spendRecorderFunc(func(_ context.Context, useCase, model string, usage *claudeapi.Usage) {
			got = append(got, spent{useCase, model, *usage.InputTokens, *usage.OutputTokens})
		})
	}
	c := &fallbackCounter{}
	gem := func(*http.Request) (*http.Response, error) {
		return reply(200, `{"candidates":[{"content":{"parts":[{"text":"你好"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1000,"candidatesTokenCount":20,"thoughtsTokenCount":5}}`), nil
	}
	st := Settings{Enabled: true, Provider: ProviderGemini, Backup: false}
	s, _ := fallbackService(t, st, nil, routingPort(c, okOpenAI("unused"), gem))
	capture(s)
	r := transcribe(s, testID, fixture(t, "short.ogg"))
	if r.Err != nil || r.Transcript.Text != "你好" {
		t.Fatalf("result=%+v err=%v", r.Transcript, r.Err)
	}
	if len(got) != 1 || got[0] != (spent{"voice_input", GeminiVoiceModel, 1000, 25}) {
		t.Fatalf("spent=%v", got)
	}
	got = nil
	c2 := &fallbackCounter{}
	gemCut := func(*http.Request) (*http.Response, error) {
		return reply(200, `{"candidates":[{"content":{"parts":[{"text":"切一半"}]},"finishReason":"MAX_TOKENS"}],"usageMetadata":{"promptTokenCount":700,"candidatesTokenCount":9,"thoughtsTokenCount":0}}`), nil
	}
	s2, _ := fallbackService(t, st, nil, routingPort(c2, okOpenAI("unused"), gemCut))
	capture(s2)
	r2 := transcribe(s2, nextID, fixture(t, "short.ogg"))
	if r2.Err == nil {
		t.Fatal("cut-off reply must not succeed")
	}
	if len(got) != 1 || got[0].in != 700 || got[0].out != 9 {
		t.Fatalf("failed call with usage must still be recorded, spent=%v", got)
	}
	got = nil
	c3 := &fallbackCounter{}
	st3 := Settings{Enabled: true, Provider: ProviderOpenAI, Backup: true}
	s3, _ := fallbackService(t, st3, nil, routingPort(c3, okOpenAI("來自OpenAI"), okGemini))
	capture(s3)
	r3 := transcribe(s3, testID, fixture(t, "short.ogg"))
	if r3.Err != nil || r3.Transcript.Text != "來自OpenAI" {
		t.Fatalf("result=%+v err=%v", r3.Transcript, r3.Err)
	}
	if len(got) != 0 {
		t.Fatalf("openai voice path must not record gemini spend, spent=%v", got)
	}
}
