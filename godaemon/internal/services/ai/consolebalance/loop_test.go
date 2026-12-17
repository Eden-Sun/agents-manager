package consolebalance

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	oldState    = `{"cookies":[{"name":"old-COOKIE"}]}`
	freshState  = `{"cookies":[{"name":"fresh-COOKIE"}]}`
	billingPage = "Credit balance\n$0.00\n$96.99 promotional credit available\nPromotional credits\n$96.99 of $100.00\n11/15/2026 10/14/2026\nPAGE-TEXT\n"
	connectErr  = "✗ Could not configure browser: Failed to connect: No such file or directory (os error 2)"
)

var errHang = errors.New("never answers")

type watchedFiles struct {
	*localfs.FS
	mode      ports.Mode
	mu        sync.Mutex
	reads     []string
	failWrite error
}

func (f *watchedFiles) PortMode() ports.Mode { return f.mode }

func (f *watchedFiles) ReadFile(ctx context.Context, path string, limit int64) ([]byte, error) {
	f.mu.Lock()
	f.reads = append(f.reads, path)
	f.mu.Unlock()
	return f.FS.ReadFile(ctx, path, limit)
}

func (f *watchedFiles) WriteFileAtomic(ctx context.Context, path string, data []byte, mode fs.FileMode) error {
	if f.failWrite != nil {
		return f.failWrite
	}
	return f.FS.WriteFileAtomic(ctx, path, data, mode)
}

type fakeBrowser struct {
	ports.HostExecPort
	mode    ports.Mode
	page    string
	saved   string
	fail    map[string][]error
	reached chan string
	mu      sync.Mutex
	steps   []string
}

func (b *fakeBrowser) taken() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.steps)
}

func (b *fakeBrowser) PortMode() ports.Mode { return b.mode }

func (b *fakeBrowser) count(step string) (n int) {
	for _, s := range b.taken() {
		if s == step {
			n++
		}
	}
	return n
}

func (b *fakeBrowser) Exec(ctx context.Context, _ ports.HostFence, script string, _ []byte) (ports.ExecResult, error) {
	if err := ctx.Err(); err != nil {
		return ports.ExecResult{}, err
	}
	_, line, _ := strings.Cut(script, "; exec ")
	words := strings.Split(strings.ReplaceAll(line, "'", ""), " ")
	step := ""
	for _, word := range words {
		if slices.Contains([]string{"close", "open", "get", "save"}, word) {
			step = word
		}
	}
	b.mu.Lock()
	b.steps = append(b.steps, step)
	b.mu.Unlock()
	if queue := b.fail[step]; len(queue) > 0 {
		if len(queue) > 1 {
			b.fail[step] = queue[1:]
		}
		switch err := queue[0]; {
		case errors.Is(err, errHang):
			if b.reached != nil {
				b.reached <- step
			}
			budget, _ := ports.ExecBudget(ctx)
			select {
			case <-ctx.Done():
				return ports.ExecResult{}, ctx.Err()
			case <-time.After(budget):
				return ports.ExecResult{}, context.DeadlineExceeded
			}
		case err != nil:
			return ports.ExecResult{ExitCode: 1, Stderr: err.Error()}, nil
		}
	}
	switch step {
	case "get":
		return ports.ExecResult{Stdout: b.page}, nil
	case "save":
		return ports.ExecResult{}, os.WriteFile(words[len(words)-1], []byte(b.saved), 0o600)
	}
	return ports.ExecResult{}, nil
}

type call struct {
	path, bearer, org, agent string
	body                     map[string]any
}

type fakeOpenAI struct {
	mode    ports.Mode
	token   func() (int, string)
	login   func() (int, string)
	hang    string
	reached chan string
	calls   []call
}

func (o *fakeOpenAI) PortMode() ports.Mode { return o.mode }

func (o *fakeOpenAI) RoundTrip(r *http.Request) (*http.Response, error) {
	c := call{path: r.URL.Path, bearer: strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), org: r.Header.Get("OpenAI-Organization"), agent: r.Header.Get("User-Agent")}
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&c.body); err != nil {
			return nil, err
		}
	}
	o.calls = append(o.calls, c)
	if o.hang == c.path {
		if o.reached != nil {
			o.reached <- c.path
		}
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	code, body := http.StatusOK, ""
	switch c.path {
	case "/oauth/token":
		code, body = o.token()
	case "/dashboard/onboarding/login":
		code, body = o.login()
	case "/v1/dashboard/billing/credit_grants":
		body = `{"total_granted":120.0,"total_used":37.5,"total_available":82.5,"grants":{"data":[{"grant_amount":100.0,"used_amount":30.0,"expires_at":1798732800.0},{"grant_amount":20.0,"used_amount":7.5,"expires_at":null}]}}`
	}
	if code == 0 {
		return nil, errors.New(body)
	}
	return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func (o *fakeOpenAI) paths() (out []string) {
	for _, c := range o.calls {
		out = append(out, c.path[strings.LastIndexByte(c.path, '/')+1:])
	}
	return out
}

func token(exp time.Time) string {
	payload := fmt.Sprintf(`{"exp":%d,"client_id":"app_X"}`, exp.Unix())
	return "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + ".c2ln"
}

type rig struct {
	*Service
	path    string
	files   *watchedFiles
	browser *fakeBrowser
	openai  *fakeOpenAI
	cfgMu   sync.Mutex
	cfg     config.Config
	log     *bytes.Buffer
}

func newRig(t *testing.T) *rig {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	g := &rig{path: filepath.Join(dir, "login", "state.json"), log: &bytes.Buffer{}, cfg: config.DefaultConfig()}
	if err := os.Mkdir(filepath.Dir(g.path), 0o700); err != nil {
		t.Fatal(err)
	}
	g.files = &watchedFiles{FS: localfs.New(), mode: ports.ModeLive}
	g.browser = &fakeBrowser{mode: ports.ModeLive, page: billingPage, saved: freshState, fail: map[string][]error{}}
	g.openai = &fakeOpenAI{
		mode:  ports.ModeLive,
		token: func() (int, string) { return 400, `{"error":"invalid_grant"}` },
		login: func() (int, string) {
			return 200, `{"user":{"session":{"sensitive_id":"sess-SECRET"},"orgs":{"data":[{"id":"org-p","title":"Personal","personal":true},{"id":"org-b","title":"Biz","personal":false}]}}}`
		},
	}
	g.cfg.ClaudeAPI.ConsoleStateFile, g.cfg.OpenAIAPI.ConsoleStateFile = g.path, g.path
	g.cfg.OpenAIAPI.Enabled = true
	g.Service = &Service{Config: g.config, Files: g.files, Exec: g.browser, Fence: func(context.Context) (ports.HostFence, error) { return ports.HostFence{HostID: "local"}, nil }, HTTP: g.openai, Clock: core.NewLiveClock()}
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(g.log, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return g
}

func (g *rig) config() (config.Config, error) {
	g.cfgMu.Lock()
	defer g.cfgMu.Unlock()
	return g.cfg, nil
}

func (g *rig) set(change func(*config.Config)) {
	g.cfgMu.Lock()
	defer g.cfgMu.Unlock()
	change(&g.cfg)
}

func (g *rig) write(t *testing.T, state string, mode fs.FileMode) {
	t.Helper()
	if err := os.WriteFile(g.path, []byte(state), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(g.path, mode); err != nil {
		t.Fatal(err)
	}
}

func (g *rig) login(t *testing.T, left time.Duration, refresh string) string {
	t.Helper()
	access := token(time.Now().Add(left))
	g.write(t, fmt.Sprintf(`{"access_token":%q,"refresh_token":%q,"id_token":"eyJid.tok.en"}`, access, refresh), 0o644)
	return access
}

func (g *rig) saved(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(g.path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func (g *rig) onlyTheStateFile(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(g.path))
	if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(g.path) {
		t.Fatalf("login directory holds %v (%v), want only the state file", entries, err)
	}
}

func (g *rig) nothingPrivate(t *testing.T, bodies ...map[string]any) {
	t.Helper()
	raw, err := json.Marshal(bodies)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"eyJ", "sess-", "rt.", "COOKIE", "PAGE-TEXT"} {
		if strings.Contains(string(raw), secret) || strings.Contains(g.log.String(), secret) {
			t.Fatalf("%q leaked:\nbody %s\nlog %s", secret, raw, g.log)
		}
	}
}

func (g *rig) start(t *testing.T, run func(context.Context)) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); run(ctx) }()
	return func() { cancel(); <-done }
}

func (g *rig) oneRound(t *testing.T, run func(context.Context)) {
	t.Helper()
	stop := g.start(t, run)
	time.Sleep(4 * time.Minute)
	stop()
}

func TestNothingIsReadOrSentWhileAnyPortIsNotLive(t *testing.T) {
	live, replay := ports.ModeLive, ports.ModeReplay
	for name, modes := range map[string][2]ports.Mode{
		"neither port is live": {replay, replay},
		"only files are live":  {live, replay},
		"files are not live":   {replay, live},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			synctest.Test(t, func(t *testing.T) {
				g.login(t, time.Hour, "rt.OLD")
				before := g.saved(t)
				g.files.mode, g.openai.mode, g.browser.mode = modes[0], modes[1], modes[1]
				g.oneRound(t, g.RunOpenAI)
				g.oneRound(t, g.RunClaude)
				openai, claude := g.OpenAIBody(t.Context(), g.cfg), g.ClaudeBody(t.Context(), g.cfg)
				if len(g.files.reads) != 0 || len(g.openai.calls) != 0 || len(g.browser.taken()) != 0 || g.saved(t) != before {
					t.Fatalf("read %v, sent %v, browser %v", g.files.reads, g.openai.paths(), g.browser.taken())
				}
				for _, body := range []map[string]any{openai, claude} {
					if body["status"] != "error" || body["error"] != shadowRefusal {
						t.Fatalf("body = %v", body)
					}
				}
				if g.OpenAILive() || g.ClaudeLive() {
					t.Fatal("the answer must be left to Rust")
				}
				g.files.mode, g.openai.mode, g.browser.mode = live, live, live
				g.oneRound(t, g.RunOpenAI)
				if got := g.openai.paths(); !slices.Contains(got, "token") {
					t.Fatalf("the refresh token was written off without ever being tried: %v", got)
				}
			})
		})
	}
}

func TestAnOpenAILoginNearExpiryIsRenewedOnceAndSavedPrivately(t *testing.T) {
	g := newRig(t)
	synctest.Test(t, func(t *testing.T) {
		g.login(t, time.Hour, "rt.OLD")
		next := token(time.Now().Add(240 * time.Hour))
		g.openai.token = func() (int, string) {
			return 200, fmt.Sprintf(`{"access_token":%q,"refresh_token":"rt.NEW","expires_in":864000}`, next)
		}
		g.oneRound(t, g.RunOpenAI)
		body := g.OpenAIBody(t.Context(), g.cfg)
		taipei := "2027-01-01"
		want := map[string]any{
			"status": "ok", "fetched_at": body["fetched_at"], "org_title": "Biz", "total_available_usd": 82.5, "total_granted_usd": 120.0, "total_used_usd": 37.5,
			"grants": []grant{{Remaining: 70, Total: 100, ExpiresOn: &taipei}, {Remaining: 12.5, Total: 20}},
		}
		if !reflect.DeepEqual(body, want) || body["fetched_at"] == nil {
			t.Fatalf("body = %v", body)
		}
		if got := g.openai.paths(); !slices.Equal(got, []string{"token", "login", "credit_grants"}) {
			t.Fatalf("calls = %v", got)
		}
		asked, login, grants := g.openai.calls[0], g.openai.calls[1], g.openai.calls[2]
		if !reflect.DeepEqual(asked.body, map[string]any{"grant_type": "refresh_token", "client_id": "app_X", "refresh_token": "rt.OLD"}) || asked.bearer != "" {
			t.Fatalf("refresh request = %+v", asked)
		}
		if login.bearer != next || grants.bearer != "sess-SECRET" || grants.org != "org-b" {
			t.Fatalf("login with %q, grants with %q for %q", login.bearer, grants.bearer, grants.org)
		}
		for _, c := range g.openai.calls {
			if version, ok := strings.CutPrefix(c.agent, "agents-manager/"); !ok || version == "" {
				t.Fatalf("%s has user agent %q", c.path, c.agent)
			}
		}
		var saved map[string]any
		if err := json.Unmarshal([]byte(g.saved(t)), &saved); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(saved, map[string]any{"access_token": next, "refresh_token": "rt.NEW", "id_token": "eyJid.tok.en"}) {
			t.Fatalf("saved = %v", saved)
		}
		if st, err := os.Stat(g.path); err != nil || st.Mode().Perm() != 0o600 {
			t.Fatalf("saved file mode = %v (%v), want 0600", st.Mode(), err)
		}
		g.onlyTheStateFile(t)
		g.nothingPrivate(t, body)
	})
}

func TestAnOpenAILoginWithDaysLeftIsUsedAsItIs(t *testing.T) {
	g := newRig(t)
	synctest.Test(t, func(t *testing.T) {
		access := g.login(t, 5*24*time.Hour, "rt.OLD")
		before := g.saved(t)
		for _, row := range []struct{ configured, org, title, reason string }{{"", "org-b", "Biz", ""}, {"org-p", "org-p", "Personal", ""}, {"org-zzz", "", "", "no_org"}} {
			g.openai.calls = nil
			g.cfg.OpenAIAPI.ConsoleOrgID = &row.configured
			g.oneRound(t, g.RunOpenAI)
			body := g.OpenAIBody(t.Context(), g.cfg)
			if row.reason != "" {
				if body["status"] != "error" || body["error"] != row.reason || len(g.openai.calls) != 1 {
					t.Fatalf("%q: body %v after %v", row.configured, body, g.openai.paths())
				}
				continue
			}
			if body["status"] != "ok" || body["org_title"] != row.title || len(g.openai.calls) != 2 || g.openai.calls[0].bearer != access || g.openai.calls[1].org != row.org {
				t.Fatalf("%q: body %v after %+v", row.configured, body, g.openai.calls)
			}
		}
		if g.saved(t) != before {
			t.Fatal("the login file was rewritten without a renewal")
		}
	})
}

func TestARenewalThatCannotBeSavedIsNotRepeated(t *testing.T) {
	for name, row := range map[string]struct {
		left   time.Duration
		status string
		calls  []string
	}{
		"already expired":       {-time.Minute, "logged_out", []string{"token"}},
		"still valid for a bit": {time.Hour, "ok", []string{"token", "login", "credit_grants"}},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			synctest.Test(t, func(t *testing.T) {
				old := g.login(t, row.left, "rt.OLD")
				before := g.saved(t)
				g.files.failWrite = errors.New("disk full")
				g.openai.token = func() (int, string) {
					return 200, fmt.Sprintf(`{"access_token":%q,"refresh_token":"rt.NEW"}`, token(time.Now().Add(240*time.Hour)))
				}
				g.oneRound(t, g.RunOpenAI)
				first := g.OpenAIBody(t.Context(), g.cfg)
				if first["status"] != "logged_out" || first["error"] != "refresh_failed" || len(g.openai.calls) != 1 {
					t.Fatalf("body %v after %v", first, g.openai.paths())
				}
				g.oneRound(t, g.RunOpenAI)
				second := g.OpenAIBody(t.Context(), g.cfg)
				if second["status"] != row.status || !slices.Equal(g.openai.paths(), row.calls) {
					t.Fatalf("second round: body %v after %v", second, g.openai.paths())
				}
				if len(g.openai.calls) > 1 && g.openai.calls[1].bearer != old {
					t.Fatalf("signed in with %q", g.openai.calls[1].bearer)
				}
				if g.saved(t) != before {
					t.Fatal("the login file changed")
				}
				g.onlyTheStateFile(t)
				g.nothingPrivate(t, first, second)
			})
		})
	}
}

func TestARefusedRenewalIsTriedAgainOnlyWithANewRefreshToken(t *testing.T) {
	g := newRig(t)
	synctest.Test(t, func(t *testing.T) {
		g.login(t, -time.Minute, "rt.OLD")
		before := g.saved(t)
		for range 2 {
			g.oneRound(t, g.RunOpenAI)
			body := g.OpenAIBody(t.Context(), g.cfg)
			if body["status"] != "logged_out" || body["error"] != "refresh_failed" {
				t.Fatalf("body = %v", body)
			}
			g.nothingPrivate(t, body)
		}
		if got := g.openai.paths(); !slices.Equal(got, []string{"token"}) || g.saved(t) != before {
			t.Fatalf("calls = %v", got)
		}
		g.login(t, -time.Minute, "rt.SECOND")
		g.oneRound(t, g.RunOpenAI)
		if got := g.openai.paths(); !slices.Equal(got, []string{"token", "token"}) {
			t.Fatalf("calls = %v, want the new token tried", got)
		}
	})
}

func TestOpenAIFailuresAreNamedWithoutTheLoginOrTheAnswer(t *testing.T) {
	g := newRig(t)
	synctest.Test(t, func(t *testing.T) {
		refusal := `{"error":{"message":"bad token eyJx sess-y"}}`
		for _, row := range []struct {
			name, state, status, reason string
			code                        int
			answer                      string
		}{
			{"signed out", "", "logged_out", "login_rejected", 401, refusal},
			{"forbidden", "", "logged_out", "login_rejected", 403, refusal},
			{"server error", "", "error", "login_http_500", 500, refusal},
			{"redirect", "", "error", "login_http_302", 302, refusal},
			{"unreachable", "", "error", "network", 0, "dial eyJx"},
			{"unreadable answer", "", "error", "login_parse", 200, "sess-y"},
			{"unreadable file", "{not json eyJ", "error", "state_parse", 200, ""},
			{"no access token", `{"refresh_token":"rt.OLD"}`, "error", "state_parse", 200, ""},
		} {
			g.login(t, 5*24*time.Hour, "rt.OLD")
			if row.state != "" {
				g.write(t, row.state, 0o600)
			}
			g.openai.login = func() (int, string) { return row.code, row.answer }
			g.oneRound(t, g.RunOpenAI)
			body := g.OpenAIBody(t.Context(), g.cfg)
			if body["status"] != row.status || body["error"] != row.reason {
				t.Fatalf("%s: body = %v", row.name, body)
			}
			g.nothingPrivate(t, body)
		}
	})
}

func TestAnOpenAIReadGivesUpAfterThirtySecondsAndKeepsTheRefreshToken(t *testing.T) {
	for _, stage := range []string{"/oauth/token", "/dashboard/onboarding/login", "/v1/dashboard/billing/credit_grants"} {
		t.Run(filepath.Base(stage), func(t *testing.T) {
			g := newRig(t)
			synctest.Test(t, func(t *testing.T) {
				left := time.Hour
				if stage != "/oauth/token" {
					left = 5 * 24 * time.Hour
				}
				g.login(t, left, "rt.OLD")
				g.openai.hang = stage
				stop := g.start(t, g.RunOpenAI)
				time.Sleep(30*time.Second - time.Millisecond)
				synctest.Wait()
				if body := g.OpenAIBody(t.Context(), g.cfg); body["error"] != "pending" {
					t.Fatalf("gave up early: %v", body)
				}
				time.Sleep(2 * time.Millisecond)
				synctest.Wait()
				if body := g.OpenAIBody(t.Context(), g.cfg); body["status"] != "error" || body["error"] != "timeout" {
					t.Fatalf("body = %v", body)
				}
				stop()
				g.openai.calls = nil
				g.oneRound(t, g.RunOpenAI)
				if got := "/" + g.openai.paths()[0]; !strings.HasSuffix(stage, got) && stage == "/oauth/token" {
					t.Fatalf("the next round started with %s, want the renewal tried again", got)
				}
			})
		})
	}
}

func TestStoppingDuringAnOpenAIReadRecordsNothing(t *testing.T) {
	g := newRig(t)
	synctest.Test(t, func(t *testing.T) {
		g.login(t, time.Hour, "rt.OLD")
		g.openai.hang, g.openai.reached = "/oauth/token", make(chan string)
		stop := g.start(t, g.RunOpenAI)
		<-g.openai.reached
		stop()
		if body := g.OpenAIBody(t.Context(), g.cfg); body["error"] != "pending" {
			t.Fatalf("body = %v", body)
		}
		g.openai.hang = ""
		g.oneRound(t, g.RunOpenAI)
		if got := g.openai.paths(); !slices.Equal(got, []string{"token", "token"}) {
			t.Fatalf("calls = %v, want the renewal tried again after a restart", got)
		}
	})
}

func TestARenewalAnsweredDuringShutdownIsStillSaved(t *testing.T) {
	g := newRig(t)
	synctest.Test(t, func(t *testing.T) {
		g.login(t, time.Hour, "rt.OLD")
		ctx, cancel := context.WithCancel(t.Context())
		g.openai.token = func() (int, string) {
			cancel()
			return 200, fmt.Sprintf(`{"access_token":%q,"refresh_token":"rt.NEW"}`, token(time.Now().Add(240*time.Hour)))
		}
		g.RunOpenAI(ctx)
		if !strings.Contains(g.saved(t), "rt.NEW") {
			t.Fatal("the renewed login was lost: the old refresh token is already spent")
		}
	})
}

func TestTheBrowserIsClosedAndTheLoginFileSettledWhateverThePageDoes(t *testing.T) {
	boom := errors.New("boom")
	connect := errors.New(connectErr)
	for name, row := range map[string]struct {
		page, saved       string
		fail              map[string][]error
		status, reason    string
		open, get, save   int
		state             string
		warned            string
		purchased, promos any
	}{
		"read and saved":                {billingPage, freshState, nil, "ok", "", 1, 1, 1, freshState, "", 0.0, 96.99},
		"signed out":                    {"Continue with Google PAGE-TEXT", freshState, nil, "logged_out", "", 1, 1, 0, oldState, "", nil, nil},
		"open fails":                    {billingPage, freshState, map[string][]error{"open": {boom}}, "error", "agent-browser exited 1", 1, 0, 0, oldState, "", nil, nil},
		"one failed connection":         {billingPage, freshState, map[string][]error{"open": {connect, nil}}, "ok", "", 2, 1, 1, freshState, "", 0.0, 96.99},
		"never connects":                {billingPage, freshState, map[string][]error{"open": {connect}}, "error", "agent-browser connection failed (exit 1)", 3, 0, 0, oldState, "", nil, nil},
		"reading fails":                 {billingPage, freshState, map[string][]error{"get": {boom}}, "error", "agent-browser exited 1", 1, 1, 0, oldState, "", nil, nil},
		"page never makes sense":        {"nothing useful PAGE-TEXT", freshState, nil, "parse_failed", "", 1, 8, 0, oldState, "", nil, nil},
		"saved login has no cookies":    {billingPage, `{"cookies":[]}`, nil, "ok", "", 1, 1, 1, oldState, "saved state has no cookies", 0.0, 96.99},
		"saved login is not JSON":       {billingPage, "COOKIE", nil, "ok", "", 1, 1, 1, oldState, "saved state is not JSON", 0.0, 96.99},
		"saving fails":                  {billingPage, freshState, map[string][]error{"save": {boom}}, "ok", "", 1, 1, 1, oldState, "agent-browser exited 1", 0.0, 96.99},
		"closing fails after a reading": {billingPage, freshState, map[string][]error{"close": {nil, boom}}, "ok", "", 1, 1, 1, freshState, "close failed", 0.0, 96.99},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t)
			synctest.Test(t, func(t *testing.T) {
				g.write(t, oldState, 0o644)
				g.browser.page, g.browser.saved = row.page, row.saved
				if row.fail != nil {
					g.browser.fail = row.fail
				}
				g.oneRound(t, g.RunClaude)
				body := g.ClaudeBody(t.Context(), g.cfg)
				reason, _ := body["error"].(string)
				if body["status"] != row.status || reason != row.reason || body["purchased_usd"] != row.purchased || body["total_usd"] != row.promos {
					t.Fatalf("body = %v", body)
				}
				b := g.browser
				if b.count("open") != row.open || b.count("get") != row.get || b.count("save") != row.save {
					t.Fatalf("steps = %v", b.steps)
				}
				if b.count("close") != 2 || b.steps[0] != "close" || b.steps[len(b.steps)-1] != "close" {
					t.Fatalf("steps = %v, want a close before and after", b.steps)
				}
				if g.saved(t) != row.state {
					t.Fatal("the login file does not hold the expected login")
				}
				if st, err := os.Stat(g.path); err != nil || row.state == freshState && st.Mode().Perm() != 0o600 {
					t.Fatalf("login file mode = %v (%v), want 0600", st.Mode(), err)
				}
				if !strings.Contains(g.log.String(), row.warned) {
					t.Fatalf("log = %s, want %q", g.log, row.warned)
				}
				g.onlyTheStateFile(t)
				g.nothingPrivate(t, body)
			})
		})
	}
}

func TestAStuckBrowserIsGivenUpAndClosed(t *testing.T) {
	for stage, want := range map[string]string{"open": "error", "get": "error", "save": "ok"} {
		t.Run(stage, func(t *testing.T) {
			g := newRig(t)
			synctest.Test(t, func(t *testing.T) {
				g.write(t, oldState, 0o600)
				g.browser.fail[stage] = []error{errHang}
				stop := g.start(t, g.RunClaude)
				time.Sleep(59 * time.Second)
				synctest.Wait()
				if body := g.ClaudeBody(t.Context(), g.cfg); body["error"] != "pending" || g.browser.count("close") != 1 {
					t.Fatalf("gave up early: %v after %v", body, g.browser.taken())
				}
				time.Sleep(2 * time.Second)
				synctest.Wait()
				body := g.ClaudeBody(t.Context(), g.cfg)
				if body["status"] != want || g.browser.count("close") != 2 || g.saved(t) != oldState {
					t.Fatalf("body %v after %v", body, g.browser.taken())
				}
				if want == "error" && body["error"] != "agent-browser timed out" {
					t.Fatalf("body = %v", body)
				}
				stop()
				g.onlyTheStateFile(t)
			})
		})
	}
}

func TestStoppingMidwayStillClosesTheBrowserAndRemovesTheTemporaryLogin(t *testing.T) {
	for _, stage := range []string{"open", "get", "save"} {
		t.Run(stage, func(t *testing.T) {
			g := newRig(t)
			synctest.Test(t, func(t *testing.T) {
				g.write(t, oldState, 0o600)
				g.browser.fail[stage], g.browser.reached = []error{errHang}, make(chan string)
				stop := g.start(t, g.RunClaude)
				<-g.browser.reached
				if stage == "save" {
					if entries, err := os.ReadDir(filepath.Dir(g.path)); err != nil || len(entries) != 2 {
						t.Fatalf("login directory holds %v (%v), want the temporary login too", entries, err)
					}
				}
				stop()
				if steps := g.browser.taken(); steps[len(steps)-1] != "close" || g.browser.count("close") != 2 {
					t.Fatalf("steps = %v", steps)
				}
				if g.saved(t) != oldState {
					t.Fatal("the login file changed")
				}
				g.onlyTheStateFile(t)
				if body := g.ClaudeBody(t.Context(), g.cfg); body["error"] != "pending" {
					t.Fatalf("body = %v", body)
				}
			})
		})
	}
}

func TestTheLoopFollowsItsIntervalAndForgetsAnUnconfiguredBalance(t *testing.T) {
	g := newRig(t)
	synctest.Test(t, func(t *testing.T) {
		if body := g.ClaudeBody(t.Context(), g.cfg); !reflect.DeepEqual(body, map[string]any{"status": "not_configured"}) {
			t.Fatalf("without a login file: %v", body)
		}
		stop := g.start(t, g.RunClaude)
		defer func() { stop() }()
		time.Sleep(time.Minute)
		synctest.Wait()
		g.write(t, oldState, 0o600)
		g.set(func(c *config.Config) { c.ClaudeAPI.ConsoleBalanceIntervalMinutes = 1 })
		time.Sleep(4*time.Minute - time.Second)
		synctest.Wait()
		if len(g.browser.taken()) != 0 {
			t.Fatalf("steps = %v before the idle wait ended", g.browser.taken())
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if g.browser.count("get") != 1 || g.ClaudeBody(t.Context(), g.cfg)["status"] != "ok" {
			t.Fatalf("steps = %v", g.browser.taken())
		}
		time.Sleep(4 * time.Minute)
		synctest.Wait()
		if g.browser.count("get") != 1 {
			t.Fatalf("read %d times within five minutes", g.browser.count("get"))
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if g.browser.count("get") != 2 {
			t.Fatalf("read %d times, want a second reading", g.browser.count("get"))
		}
		g.set(func(c *config.Config) { c.ClaudeAPI.ConsoleBalanceEnabled = false })
		time.Sleep(6 * time.Minute)
		synctest.Wait()
		if body := g.ClaudeBody(t.Context(), g.cfg); body["status"] != "not_configured" || g.browser.count("get") != 2 {
			t.Fatalf("switched off: %v", body)
		}
		g.set(func(c *config.Config) { c.ClaudeAPI.ConsoleBalanceEnabled = true })
		if body := g.ClaudeBody(t.Context(), g.cfg); body["error"] != "pending" {
			t.Fatalf("switched on again: %v, want the old reading forgotten", body)
		}
	})
}
