package changelogtext

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/changelog"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
)

const (
	notes   = "## 2.1.5\n- Added widgets for the update window\n## 2.1.4\n- Fixed the status line\n"
	testKey = "test-key-not-live"
)

type step func(ctx context.Context, r claudeapi.Request) (claudeapi.Outcome, *claudeapi.Usage, *claudeapi.Error)

type bed struct {
	t      *testing.T
	dir    string
	svc    *Service
	stop   context.CancelFunc
	mu     sync.Mutex
	cfg    config.Config
	notes  map[string]string
	steps  []step
	sent   []claudeapi.Request
	sentAt []time.Time
	noKey  bool
}

func n(v int64) *int64 { return &v }

func goodUsage() *claudeapi.Usage {
	return &claudeapi.Usage{InputTokens: n(120), OutputTokens: n(45), CacheCreationInputTokens: n(0), CacheReadInputTokens: n(8)}
}

func versionsAsked(prompt string) []string {
	_, rest, _ := strings.Cut(prompt, "Requested versions:\n")
	block, _, _ := strings.Cut(rest, "\nCHANGELOG DATA")
	var out []string
	for line := range strings.Lines(block) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "- "); ok {
			out = append(out, v)
		}
	}
	return out
}

func translated(r claudeapi.Request) claudeapi.Outcome {
	out := modelOut{Summary: []string{"第一點", "第二點", "第三點"}}
	for _, v := range versionsAsked(r.Prompt) {
		out.Sections = append(out.Sections, outSection{Version: v, Body: "繁中 " + v})
	}
	raw, _ := json.Marshal(out)
	return claudeapi.Outcome{Text: string(raw), Model: "claude-haiku-5-5", StopReason: "end_turn", Usage: goodUsage()}
}

func good(_ context.Context, r claudeapi.Request) (claudeapi.Outcome, *claudeapi.Usage, *claudeapi.Error) {
	return translated(r), nil, nil
}

func fails(usage *claudeapi.Usage, err claudeapi.Error) step {
	return func(context.Context, claudeapi.Request) (claudeapi.Outcome, *claudeapi.Usage, *claudeapi.Error) {
		return claudeapi.Outcome{}, usage, &err
	}
}

var timesOut = fails(nil, claudeapi.Error{Kind: claudeapi.KindTimeout})

func waitsFor(release <-chan struct{}) step {
	return func(ctx context.Context, r claudeapi.Request) (claudeapi.Outcome, *claudeapi.Usage, *claudeapi.Error) {
		select {
		case <-release:
			return translated(r), nil, nil
		case <-ctx.Done():
			return claudeapi.Outcome{}, nil, &claudeapi.Error{Kind: claudeapi.KindServer}
		}
	}
}

func (b *bed) Send(ctx context.Context, r claudeapi.Request) (claudeapi.Outcome, *claudeapi.Usage, *claudeapi.Error) {
	b.mu.Lock()
	b.sent, b.sentAt = append(b.sent, r), append(b.sentAt, time.Now())
	if len(b.steps) == 0 {
		b.mu.Unlock()
		b.t.Error("a request nobody expected was sent")
		return claudeapi.Outcome{}, nil, &claudeapi.Error{Kind: claudeapi.KindServer, Status: 599}
	}
	do := b.steps[0]
	b.steps = b.steps[1:]
	b.mu.Unlock()
	return do(ctx, r)
}

func (b *bed) ReadKey(context.Context, string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.noKey {
		return "", errors.New("key file unreadable")
	}
	return testKey, nil
}

func (b *bed) lookup(_ context.Context, _, kind, from, to string) changelog.Reply {
	b.mu.Lock()
	defer b.mu.Unlock()
	var since *string
	if from != "" {
		since = &from
	}
	picked := changelog.Pick(changelog.Parse(b.notes[kind]), since, to)
	return changelog.Reply{Kind: kind, Found: len(picked) > 0, Sections: picked}
}

func (b *bed) start() {
	ctx, stop := context.WithCancel(b.t.Context())
	clock := core.NewLiveClock()
	b.stop = stop
	b.svc = &Service{
		API: &claudeapi.API{Clock: clock, Ledger: &claudeapi.Ledger{}}, Client: b, Keys: b, Files: localfs.New(), Clock: clock, DataDir: b.dir,
		Config: func() (config.Config, bool) {
			b.mu.Lock()
			defer b.mu.Unlock()
			return b.cfg, true
		},
		Lookup: b.lookup,
		Spawn:  func(run func(ctx context.Context)) { go run(ctx) },
	}
}

func (b *bed) set(edit func(c *config.ChangelogTranslateCfg)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	edit(&b.cfg.ChangelogTranslate)
}

func (b *bed) seed(kind, text string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.notes[kind] = text
}

func (b *bed) script(steps ...step) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.steps = append(b.steps, steps...)
}

func (b *bed) requests() []claudeapi.Request {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]claudeapi.Request(nil), b.sent...)
}

func (b *bed) wantSent(want int, why string) {
	b.t.Helper()
	synctest.Wait()
	if got := len(b.requests()); got != want {
		b.t.Fatalf("%s: %d requests sent, want %d", why, got, want)
	}
}

func onBed(t *testing.T, run func(t *testing.T, b *bed)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		b := &bed{t: t, dir: t.TempDir(), notes: map[string]string{"claude": notes}, cfg: config.DefaultConfig()}
		b.cfg.ChangelogTranslate.Enabled = true
		b.start()
		run(t, b)
		b.stop()
		synctest.Wait()
	})
}

type answer struct {
	Enabled          bool         `json:"enabled"`
	Auto             bool         `json:"auto"`
	Status           string       `json:"status"`
	Fingerprint      string       `json:"fingerprint"`
	Reused           bool         `json:"reused"`
	Summary          []string     `json:"summary"`
	Sections         []outSection `json:"sections"`
	Coverage         string       `json:"coverage"`
	TruncatedInput   bool         `json:"truncated_input"`
	IncludedVersions []string     `json:"included_versions"`
	OmittedVersions  []string     `json:"omitted_versions"`
	ErrorKind        string       `json:"error_kind"`
	Error            string       `json:"error"`
	RetryAfter       string       `json:"retry_after"`
	Model            string       `json:"model"`
	RequestedModel   string       `json:"requested_model"`
	Lang             string       `json:"lang"`
	Attempts         []attempt    `json:"attempts"`
	raw              string
}

func (a answer) failure() string { return a.Status + "/" + a.ErrorKind + "/" + a.Error }

func (b *bed) read(v map[string]any, ok bool) answer {
	b.t.Helper()
	raw, err := json.Marshal(v)
	if err != nil || !ok {
		b.t.Fatalf("no answer: %v", err)
	}
	var out answer
	if err := json.Unmarshal(raw, &out); err != nil {
		b.t.Fatal(err)
	}
	out.raw = string(raw)
	if strings.Contains(out.raw, testKey) {
		b.t.Error("the key is in the answer")
	}
	return out
}

func upTo(from, to string) Query { return Query{Kind: "claude", Host: "local", From: from, To: to} }

var whole = upTo("2.1.3", "2.1.5")

func (b *bed) get(q Query) answer {
	b.t.Helper()
	synctest.Wait()
	return b.read(b.svc.Get(b.t.Context(), q))
}

func (b *bed) post(q Query) answer {
	b.t.Helper()
	synctest.Wait()
	return b.read(b.svc.Post(b.t.Context(), q))
}

func (b *bed) files(dir string) []string {
	b.t.Helper()
	entries, err := os.ReadDir(filepath.Join(b.dir, dir))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		b.t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func (b *bed) onDisk(fp string) *job {
	b.t.Helper()
	synctest.Wait()
	raw, err := os.ReadFile(b.svc.store().path(fp))
	if err != nil {
		b.t.Fatal(err)
	}
	var j job
	if err := json.Unmarshal(raw, &j); err != nil {
		b.t.Fatal(err)
	}
	return &j
}

func in(d time.Duration) string { return time.Now().UTC().Add(d).Format("2006-01-02T15:04:05.000Z") }

func list(v []string) string { return fmt.Sprint(v) }

func TestABadEndpointIsAConfigurationFailureNotAStoredAttempt(t *testing.T) {
	onBed(t, func(t *testing.T, b *bed) {
		b.script(good)
		b.set(func(c *config.ChangelogTranslateCfg) { c.Endpoint = "http://gateway.example.test/v1/messages" })
		got := b.post(whole)
		if !strings.HasPrefix(got.failure(), "failed/bad_config/") || len(got.Attempts) != 0 {
			t.Fatalf("want a bad_config refusal with no stored attempt: %s", got.raw)
		}
		if n := len(b.requests()); n != 0 {
			t.Fatalf("sent %d requests with a refused endpoint", n)
		}
		b.set(func(c *config.ChangelogTranslateCfg) { c.Endpoint = "https://gateway.example.test/v1/messages" })
		if got := b.post(whole); got.Status != "in_flight" {
			t.Fatalf("after fixing the endpoint the job must start: %s", got.raw)
		}
	})
}
