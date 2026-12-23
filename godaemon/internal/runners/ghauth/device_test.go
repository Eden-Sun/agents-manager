package ghauth

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type noHosts struct{}

func (noHosts) CurrentFence(context.Context, ports.HostID) (*ports.HostFence, error) {
	return nil, nil
}

func (noHosts) Resolve(ports.HostID) (hostexec.HostEntry, bool) { return hostexec.HostEntry{}, false }

type sleepingClock struct{ *portstest.FakeClock }

func (c sleepingClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.Advance(d)
	return nil
}

type countingHTTP struct {
	calls int
	reply func(*http.Request) (*http.Response, error)
}

func (c *countingHTTP) PortMode() ports.Mode { return ports.ModeReplay }

func (c *countingHTTP) RoundTrip(req *http.Request) (*http.Response, error) {
	c.calls++
	return c.reply(req)
}

type pollRig struct {
	svc   Service
	http  *countingHTTP
	clock sleepingClock
}

func newPollRig(t *testing.T, handle func(*http.Request) (*http.Response, error)) pollRig {
	t.Helper()
	clock := sleepingClock{portstest.NewFakeClock(1_700_000_000_000)}
	api := &countingHTTP{reply: handle}
	svc, err := New(Deps{
		Hosts: noHosts{},
		Exec:  portstest.NewFakeHostExecPort(portstest.NewCallLog()),
		HTTP:  api,
		Clock: clock,
		Tasks: &portstest.FakeBgTasks{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return pollRig{svc: svc, http: api, clock: clock}
}

func tokenReply(status int, body string) func(*http.Request) (*http.Response, error) {
	return func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
}

func transientFailure(*http.Request) (*http.Response, error) {
	return nil, errors.New("connection reset by peer")
}

func (r pollRig) session(host, code string, expiresAt ports.MonoTime) {
	r.svc.devices.mu.Lock()
	defer r.svc.devices.mu.Unlock()
	r.svc.devices.byHost[host] = &session{
		userCode:        "ABCD-EFGH",
		verificationURI: verifyURL,
		expiresAt:       expiresAt,
		deviceCode:      secret{value: code},
	}
}

func (r pollRig) current(host string) *session {
	r.svc.devices.mu.Lock()
	defer r.svc.devices.mu.Unlock()
	return r.svc.devices.byHost[host]
}

func (r pollRig) exchanges() int { return r.http.calls }

func TestMalformedAndServerResponsesAreTransientButOAuthErrorsAreExplicit(t *testing.T) {
	transient := []struct {
		status int
		body   string
	}{
		{http.StatusBadGateway, "<html>bad gateway</html>"},
		{http.StatusOK, "<html>not json</html>"},
		{http.StatusServiceUnavailable, "{}"},
	}
	for _, c := range transient {
		if _, err := parseTokenResponse(c.status, c.body); err == nil {
			t.Errorf("HTTP %d %q: want a transient error", c.status, c.body)
		}
	}
	cases := []struct {
		status int
		body   string
		want   pollKind
		msg    string
	}{
		{http.StatusOK, `{"error":"access_denied"}`, pollDenied, ""},
		{http.StatusOK, `{"error":"expired_token"}`, pollExpired, ""},
		{http.StatusOK, `{"error":"unsupported_grant_type"}`, pollOAuthError, "unsupported_grant_type"},
		{http.StatusOK, `{"error":"server_error"}`, pollOAuthError, "server_error"},
		{http.StatusBadGateway, `{"error":"server_error"}`, pollOAuthError, "server_error"},
	}
	for _, c := range cases {
		got, err := parseTokenResponse(c.status, c.body)
		if err != nil {
			t.Fatalf("HTTP %d %s: unexpected error %v", c.status, c.body, err)
		}
		if got.kind != c.want || got.message != c.msg {
			t.Errorf("HTTP %d %s: got kind %v message %q, want kind %v message %q", c.status, c.body, got.kind, got.message, c.want, c.msg)
		}
	}
}

func TestTransientDevicePollErrorsBackOffUntilTheCodeExpires(t *testing.T) {
	r := newPollRig(t, transientFailure)
	expiresAt := r.clock.MonoNow() + ports.MonoTime(20*time.Second)
	const host, code = "mac_builder", "test-device-code"
	r.session(host, code, expiresAt)

	r.svc.pollDevice(context.Background(), host, secret{value: code}, expiresAt, time.Second)

	if n := r.exchanges(); n != 4 {
		t.Fatalf("token exchanges = %d, want 4 (retries back off 1s, 2s, 4s, 8s, then the code expires at 20s)", n)
	}
	if s := r.current(host); s == nil || s.errorText == nil || *s.errorText != deviceExpired {
		t.Fatalf("session error = %v, want %q", s, deviceExpired)
	}
}

func TestAnExplicitOAuthErrorStopsDevicePolling(t *testing.T) {
	r := newPollRig(t, tokenReply(http.StatusOK, `{"error":"unsupported_grant_type"}`))
	expiresAt := r.clock.MonoNow() + ports.MonoTime(time.Minute)
	const host, code = "mac_builder", "test-device-code"
	r.session(host, code, expiresAt)

	r.svc.pollDevice(context.Background(), host, secret{value: code}, expiresAt, time.Second)

	if n := r.exchanges(); n != 1 {
		t.Fatalf("token exchanges = %d, want 1", n)
	}
	if s := r.current(host); s == nil || s.errorText == nil || *s.errorText != "unsupported_grant_type" {
		t.Fatalf("session error = %v, want unsupported_grant_type", s)
	}
}

func TestADeviceErrorMessageIsRedactedBeforeItIsStored(t *testing.T) {
	r := newPollRig(t, tokenReply(http.StatusOK, `{"error":"server_error","error_description":"bad token ghp_SECRET123 here"}`))
	expiresAt := r.clock.MonoNow() + ports.MonoTime(time.Minute)
	const host, code = "mac_builder", "test-device-code"
	r.session(host, code, expiresAt)

	r.svc.pollDevice(context.Background(), host, secret{value: code}, expiresAt, time.Second)

	s := r.current(host)
	if s == nil || s.errorText == nil || *s.errorText != "bad token ghp_*** here" {
		t.Fatalf("session error = %v, want the token masked", s)
	}
}

func TestACanceledLoginNeverPollsAgain(t *testing.T) {
	r := newPollRig(t, tokenReply(http.StatusOK, `{"error":"authorization_pending"}`))
	expiresAt := r.clock.MonoNow() + ports.MonoTime(time.Minute)
	const host, code = "mac_builder", "test-device-code"
	r.session(host, code, expiresAt)
	ctx, stop := context.WithCancel(context.Background())
	stop()

	r.svc.pollDevice(ctx, host, secret{value: code}, expiresAt, time.Second)

	if n := r.exchanges(); n != 0 {
		t.Fatalf("token exchanges after cancel = %d, want 0", n)
	}
}

func TestAnOldPollNeverExchangesForACodeThatIsNoLongerCurrent(t *testing.T) {
	r := newPollRig(t, transientFailure)
	const host = "mac_builder"
	r.session(host, "newer-code", r.clock.MonoNow()+ports.MonoTime(time.Minute))

	r.svc.pollDevice(context.Background(), host, secret{value: "older-code"}, r.clock.MonoNow()+ports.MonoTime(time.Minute), time.Second)

	if n := r.exchanges(); n != 0 {
		t.Fatalf("the old poll exchanged %d times for a code that is no longer current", n)
	}
	if s := r.current(host); s == nil || s.deviceCode.value != "newer-code" || s.errorText != nil {
		t.Fatalf("newer session was changed: %+v", s)
	}
}

func TestAnOldPollThatExpiresNeverMarksANewerLoginAsExpired(t *testing.T) {
	r := newPollRig(t, transientFailure)
	const host = "mac_builder"
	r.session(host, "newer-code", r.clock.MonoNow()+ports.MonoTime(time.Minute))

	r.svc.pollDevice(context.Background(), host, secret{value: "older-code"}, r.clock.MonoNow()+ports.MonoTime(time.Second), time.Second)

	if s := r.current(host); s == nil || s.deviceCode.value != "newer-code" || s.errorText != nil {
		t.Fatalf("an expired old code changed the newer session: %+v", s)
	}
}

type endlessBody struct{ produced *int }

func (e endlessBody) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = ' '
	}
	*e.produced += len(p)
	return len(p), nil
}

func (endlessBody) Close() error { return nil }

func TestAnEndlessGitHubReplyIsCutOffAndReportedAsUnreadable(t *testing.T) {
	produced := 0
	r := newPollRig(t, func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: endlessBody{&produced}}, nil
	})
	reply, err := r.svc.postForm(context.Background(), "https://github.com/login/oauth/access_token", "a=b")
	if err != nil || reply.readErr == nil || reply.body != "" || reply.status != 200 {
		t.Fatalf("reply=%+v err=%v", reply, err)
	}
	if produced > 2*httpMaxBody {
		t.Fatalf("read %d bytes of an endless reply", produced)
	}
}
