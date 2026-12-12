package upstreamupdate

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type reply struct {
	code int
	body string
	err  error
}

type scriptedHTTP struct {
	replies []reply
	seen    []*http.Request
}

func (*scriptedHTTP) PortMode() ports.Mode { return ports.ModeReplay }

func (s *scriptedHTTP) RoundTrip(req *http.Request) (*http.Response, error) {
	s.seen = append(s.seen, req)
	r := s.replies[0]
	if len(s.replies) > 1 {
		s.replies = s.replies[1:]
	}
	if r.err != nil {
		return nil, r.err
	}
	return &http.Response{StatusCode: r.code, Status: http.StatusText(r.code), Body: io.NopCloser(strings.NewReader(r.body))}, nil
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

func fetchWith(replies ...reply) (HTTPFetch, *scriptedHTTP) {
	rt := &scriptedHTTP{replies: replies}
	return HTTPFetch{RT: rt, Delays: []time.Duration{time.Millisecond, time.Millisecond}}, rt
}

func TestFetchSendsTheUserAgentAndReturnsTheBody(t *testing.T) {
	t.Parallel()
	f, rt := fetchWith(reply{code: 200, body: "1.0.47\n"})
	body, err := f.Get(context.Background(), GrokStableURL, "grok 上游版本")
	if err != nil || body != "1.0.47\n" {
		t.Fatalf("%q, %v", body, err)
	}
	req := rt.seen[0]
	if req.Method != http.MethodGet || req.URL.String() != GrokStableURL || req.Header.Get("User-Agent") != "agents-manager" {
		t.Fatalf("%s %s %v", req.Method, req.URL, req.Header)
	}
	if _, ok := req.Context().Deadline(); !ok {
		t.Fatal("every request carries the 20 second limit")
	}
}

func TestFetchRetriesServerErrorsAndTimeoutsTwiceThenGivesUp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, rt := fetchWith(reply{code: 503}, reply{err: timeoutErr{}}, reply{code: 200, body: "ok"})
	if body, err := f.Get(ctx, "https://x", "claude 上游版本"); err != nil || body != "ok" || len(rt.seen) != 3 {
		t.Fatalf("%q, %v, %d requests", body, err, len(rt.seen))
	}
	f, rt = fetchWith(reply{code: 502})
	if _, err := f.Get(ctx, "https://x", "claude 上游版本"); err == nil || err.Error() != "抓 claude 上游版本 失敗：HTTP Bad Gateway" || len(rt.seen) != 3 {
		t.Fatalf("%v, %d requests", err, len(rt.seen))
	}
	f, rt = fetchWith(reply{err: &net.OpError{Op: "dial", Err: errors.New("connection refused")}})
	if _, err := f.Get(ctx, "https://x", "herdr 上游版本"); err == nil || !strings.HasPrefix(err.Error(), "抓 herdr 上游版本 失敗：") || len(rt.seen) != 3 {
		t.Fatalf("%v, %d requests", err, len(rt.seen))
	}
}

func TestFetchDoesNotRetryClientErrorsOrOtherFailures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, rt := fetchWith(reply{code: 403})
	if _, err := f.Get(ctx, "https://x", "herdr 上游版本"); err == nil || err.Error() != "herdr 上游版本回 HTTP Forbidden" || len(rt.seen) != 1 {
		t.Fatalf("%v, %d requests", err, len(rt.seen))
	}
	f, rt = fetchWith(reply{err: errors.New("tls: bad certificate")})
	if _, err := f.Get(ctx, "https://x", "grok 上游版本"); err == nil || err.Error() != "抓 grok 上游版本 失敗：tls: bad certificate" || len(rt.seen) != 1 {
		t.Fatalf("%v, %d requests", err, len(rt.seen))
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	f, rt = fetchWith(reply{code: 503})
	f.Delays = []time.Duration{time.Hour}
	if _, err := f.Get(stopped, "https://x", "grok 上游版本"); err == nil || len(rt.seen) != 1 {
		t.Fatalf("a cancelled context ends the retry wait: %v, %d requests", err, len(rt.seen))
	}
}

func TestInstalledVersionScriptAndParsingMatchTheRustSource(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../crates/am-base/src/changelog.rs")
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	for _, want := range []string{
		`"{}; printf 'AM_VER=%s\\n' \"$([ -n \"$p\" ] && {} \"$p\" --version 2>/dev/null </dev/null | head -1 | tr -d '\\r')\""`,
		`pub const HTTP_RETRY_DELAYS: [Duration; 2] = [Duration::from_millis(500), Duration::from_millis(1000)];`,
		`anyhow!("抓 {what} 失敗：HTTP {}", resp.status())`,
		`anyhow!("抓 {what} 失敗：{e}")`,
		`const VERSION_TIMEOUT: Duration = Duration::from_secs(20);`,
		"anyhow!(\"`{kind} --version` 回了「{}」，看不出版本\", out.trim())",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("Rust changed, update the Go side: %s", want)
		}
	}
	runner, err := os.ReadFile("../../../daemon/src/runners/upstream_update.rs")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`.user_agent("agents-manager")`,
		`.timeout(Duration::from_secs(20))`,
		`anyhow!("{kind} 上游版本回 HTTP {}", response.status())`,
		`anyhow!("讀 {kind} 上游版本回應失敗：{e}")`,
	} {
		if !strings.Contains(string(runner), want) {
			t.Errorf("Rust changed, update the Go side: %s", want)
		}
	}
	if len(HTTPRetryDelays) != 2 || HTTPRetryDelays[0] != 500*time.Millisecond || HTTPRetryDelays[1] != time.Second || fetchTimeout != 20*time.Second || VersionTimeout != 20*time.Second {
		t.Fatal("a fetch constant drifted from the Rust value")
	}
	script := InstalledVersionScript("codex")
	if !strings.HasSuffix(script, `; printf 'AM_VER=%s\n' "$([ -n "$p" ] && MUSE_NO_AUTO_UPDATE=1 "$p" --version 2>/dev/null </dev/null | head -1 | tr -d '\r')"`) || !strings.Contains(script, `command -v codex`) {
		t.Fatalf("script = %s", script)
	}
	if v, err := ParseInstalledVersion("codex", "noise\nAM_VER=codex-cli 0.157.0\n"); err != nil || v != "0.157.0" {
		t.Fatalf("%q, %v", v, err)
	}
	if _, err := ParseInstalledVersion("codex", "AM_VER=\n"); err == nil || err.Error() != "`codex --version` 回了「AM_VER=」，看不出版本" {
		t.Fatalf("%v", err)
	}
	if _, err := ParseInstalledVersion("grok", ""); err == nil {
		t.Fatal("an empty output has no version")
	}
}
