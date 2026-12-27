package speech

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) PortMode() ports.Mode                              { return ports.ModeLive }
func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type keys string

func (k keys) ReadKey(context.Context, string) (string, error) {
	if k == "" {
		return "", errors.New("missing")
	}
	return string(k), nil
}

func reply(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}
}

type fixture struct {
	svc   *Service
	calls atomic.Int32
	sent  []request
	mu    sync.Mutex
}

func newFixture(t *testing.T, status int, body string, enabled bool) *fixture {
	t.Helper()
	f := &fixture{}
	f.svc = &Service{
		Settings: func(context.Context) Settings {
			return Settings{Enabled: enabled, KeyFile: "k", Model: "gpt-4o-mini-tts", Voice: "coral", Speed: 1}
		},
		Keys: keys("sk-test"),
		HTTP: roundTrip(func(r *http.Request) (*http.Response, error) {
			f.calls.Add(1)
			var in request
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &in)
			f.mu.Lock()
			f.sent = append(f.sent, in)
			f.mu.Unlock()
			if r.Header.Get("Authorization") != "Bearer sk-test" {
				t.Errorf("auth header %q", r.Header.Get("Authorization"))
			}
			return reply(status, body), nil
		}),
		Files: localfs.New(),
		Message: func(_ context.Context, id string) (string, string, bool, error) {
			switch id {
			case "a1":
				return "assistant", "好的，已經修好。\n```go\nfmt.Println(1)\n```\n請看 [PR](https://example.com/pr/1)。", true, nil
			case "u1":
				return "user", "hi", true, nil
			case "code":
				return "assistant", "```\nonly code\n```", true, nil
			case "long":
				return "assistant", strings.Repeat("這是一句很長的話。", 400), true, nil
			}
			return "", "", false, nil
		},
		DataDir: t.TempDir(),
		Now:     time.Now,
	}
	return f
}

func TestSpeakCachesPerMessage(t *testing.T) {
	f := newFixture(t, 200, "ID3audio", true)
	ctx := context.Background()
	first, err := f.svc.Speak(ctx, true, "a1")
	if err != nil || string(first.Bytes) != "ID3audio" || first.Cached || first.Truncated {
		t.Fatal(first, err)
	}
	second, err := f.svc.Speak(ctx, true, "a1")
	if err != nil || string(second.Bytes) != "ID3audio" || !second.Cached {
		t.Fatal(second, err)
	}
	if f.calls.Load() != 1 {
		t.Fatalf("second read must hit the cache, got %d upstream calls", f.calls.Load())
	}
	in := f.sent[0]
	if in.Input != "好的，已經修好。\n請看 PR。" || in.Voice != "coral" || in.Model != "gpt-4o-mini-tts" || in.ResponseFormat != "mp3" || in.Instructions == "" {
		t.Fatalf("%+v", in)
	}
}

func TestSpeakConcurrentRequestsBillOnce(t *testing.T) {
	f := newFixture(t, 200, "ID3audio", true)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if _, err := f.svc.Speak(context.Background(), true, "a1"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if f.calls.Load() != 1 {
		t.Fatalf("got %d upstream calls", f.calls.Load())
	}
}

func TestSpeakRefusals(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, 200, "x", true)
	cases := map[string]struct {
		user bool
		id   string
		want Error
	}{
		"bot":       {false, "a1", ErrUserOnly},
		"missing":   {true, "nope", ErrNotFound},
		"user msg":  {true, "u1", ErrNotAssistant},
		"only code": {true, "code", ErrNothingToSay},
	}
	for name, c := range cases {
		if _, err := f.svc.Speak(ctx, c.user, c.id); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := newFixture(t, 200, "x", false).svc.Speak(ctx, true, "a1"); !errors.Is(err, ErrDisabled) {
		t.Error(err)
	}
	noKey := newFixture(t, 200, "x", true)
	noKey.svc.Keys = keys("")
	if _, err := noKey.svc.Speak(ctx, true, "a1"); !errors.Is(err, ErrKey) {
		t.Error(err)
	}
	if f.calls.Load() != 0 || noKey.calls.Load() != 0 {
		t.Fatal("refusals must not reach OpenAI")
	}
}

func TestSpeakUpstreamErrors(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   Error
	}{
		{429, `{"error":{"code":"insufficient_quota","type":"insufficient_quota"}}`, ErrNoCredits},
		{429, `{"error":{"code":"rate_limit_exceeded"}}`, ErrRateLimited},
		{500, `oops`, ErrUpstream},
		{200, ``, ErrUpstream},
	}
	for _, c := range cases {
		f := newFixture(t, c.status, c.body, true)
		if _, err := f.svc.Speak(context.Background(), true, "a1"); !errors.Is(err, c.want) {
			t.Errorf("%d %s: %v", c.status, c.body, err)
		}
		if entries, _ := os.ReadDir(filepath.Join(f.svc.DataDir, CacheDir)); len(entries) != 0 {
			t.Errorf("%d: failures must not be cached", c.status)
		}
	}
}

func TestSpeakTruncatesLongReplies(t *testing.T) {
	f := newFixture(t, 200, "ID3", true)
	out, err := f.svc.Speak(context.Background(), true, "long")
	if err != nil || !out.Truncated {
		t.Fatal(out, err)
	}
	got := []rune(f.sent[0].Input)
	if len(got) > MaxChars || got[len(got)-1] != '。' {
		t.Fatalf("cut %d runes ending %q", len(got), string(got[len(got)-1]))
	}
}

func TestSpeakPrunesOldCache(t *testing.T) {
	f := newFixture(t, 200, "ID3", true)
	dir := filepath.Join(f.svc.DataDir, CacheDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(dir, "old.mp3")
	if err := os.WriteFile(stale, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-CacheTTL - time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Speak(context.Background(), true, "a1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatal("stale cache file kept", err)
	}
}

func TestPrepareStripsMarkdown(t *testing.T) {
	in := "# 標題\n- **重點**：`go test` 過了\n| a | b |\n|---|---|\n| 1 | 2 |\n> 引用\n~~~\nskip\n~~~\n![圖](x.png)看 https://x.y/z 完"
	got, cut := Prepare(in)
	want := "標題\n重點：go test 過了\na，b\n1，2\n引用\n看 完"
	if got != want || cut {
		t.Fatalf("%q", got)
	}
}

type spendCapture struct {
	uncertain []string
}

func (c *spendCapture) RecordUncertain(_ context.Context, useCase, provider, model string) {
	c.uncertain = append(c.uncertain, useCase+"|"+provider+"|"+model)
}

func TestSpeakRecordsUncertainSpendOncePerUpstreamCall(t *testing.T) {
	f := newFixture(t, 200, "ID3-mp3", true)
	cap := &spendCapture{}
	f.svc.Spend = cap

	if out, err := f.svc.Speak(context.Background(), true, "a1"); err != nil || out.Cached {
		t.Fatalf("first speak: out=%+v err=%v", out, err)
	}
	if out, err := f.svc.Speak(context.Background(), true, "a1"); err != nil || !out.Cached {
		t.Fatalf("cached speak: out=%+v err=%v", out, err)
	}
	if len(cap.uncertain) != 1 || cap.uncertain[0] != "voice_output|openai|gpt-4o-mini-tts" {
		t.Fatalf("uncertain = %v, want single voice_output|openai|gpt-4o-mini-tts", cap.uncertain)
	}

	errFix := newFixture(t, 500, "oops", true)
	errCap := &spendCapture{}
	errFix.svc.Spend = errCap
	if _, err := errFix.svc.Speak(context.Background(), true, "a1"); !errors.Is(err, ErrUpstream) {
		t.Fatalf("500 err = %v", err)
	}
	if len(errCap.uncertain) != 0 {
		t.Fatalf("500 must not record spend, got %v", errCap.uncertain)
	}

	toFix := newFixture(t, 200, "x", true)
	toCap := &spendCapture{}
	toFix.svc.Spend = toCap
	toFix.svc.HTTP = roundTrip(func(*http.Request) (*http.Response, error) { return nil, context.DeadlineExceeded })
	if _, err := toFix.svc.Speak(context.Background(), true, "a1"); !errors.Is(err, ErrTimeout) {
		t.Fatalf("timeout err = %v", err)
	}
	if len(toCap.uncertain) != 1 || toCap.uncertain[0] != "voice_output|openai|gpt-4o-mini-tts" {
		t.Fatalf("timeout uncertain = %v, want single voice_output|openai|gpt-4o-mini-tts", toCap.uncertain)
	}
}
