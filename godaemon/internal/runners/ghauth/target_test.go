package ghauth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

type targetHosts struct {
	mu    sync.Mutex
	entry hostexec.HostEntry
}

func (h *targetHosts) CurrentFence(_ context.Context, name string) (*ports.HostFence, error) {
	if name == hosts.LocalHost {
		return &ports.HostFence{HostID: name}, nil
	}
	e, _ := h.Resolve(name)
	return &ports.HostFence{HostID: name, Generation: e.Generation}, nil
}
func (h *targetHosts) Resolve(string) (hostexec.HostEntry, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.entry, true
}
func (h *targetHosts) change(target string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.entry.Cfg.SSH = target
	h.entry.Generation++
}

type targetExec struct {
	ports.HostExecPort
	hosts      *targetHosts
	mu         sync.Mutex
	writes     [][]byte
	scripts    []string
	onToken    func()
	beforeExec func()
	stderr     string
	afterWrite error
}

func (*targetExec) PortMode() ports.Mode { return ports.ModeReplay }
func (e *targetExec) Exec(ctx context.Context, fence ports.HostFence, script string, stdin []byte) (ports.ExecResult, error) {
	if err := ctx.Err(); err != nil {
		return ports.ExecResult{}, err
	}
	if e.beforeExec != nil && stdin != nil {
		e.beforeExec()
		e.beforeExec = nil
	}
	if fence.HostID != hosts.LocalHost {
		current, _ := e.hosts.Resolve(fence.HostID)
		if fence.Generation != current.Generation {
			return ports.ExecResult{}, ports.NewPortError(ports.PortConflict, "stale host fence for fake")
		}
	}
	e.mu.Lock()
	e.scripts = append(e.scripts, script)
	if stdin != nil {
		e.writes = append(e.writes, append([]byte(nil), stdin...))
	}
	e.mu.Unlock()
	if strings.Contains(script, "gh auth token") {
		if e.onToken != nil {
			e.onToken()
		}
		return ports.ExecResult{Stdout: "fake-test-token\n"}, nil
	}
	if stdin != nil && e.afterWrite != nil {
		return ports.ExecResult{}, e.afterWrite
	}
	if stdin != nil && e.stderr != "" {
		return ports.ExecResult{ExitCode: 1, Stderr: e.stderr}, nil
	}
	return ports.ExecResult{Stdout: "AM_PATH /fake/gh\nAM_API_LOGIN fake-user\n"}, nil
}
func (e *targetExec) writeCount() int { e.mu.Lock(); defer e.mu.Unlock(); return len(e.writes) }

type targetRig struct {
	svc   Service
	host  *targetHosts
	exec  *targetExec
	clock *portstest.FakeClock
	tasks *portstest.FakeBgTasks
	http  *portstest.FakeAPIHTTP
}

func newTargetRig(t *testing.T) *targetRig {
	t.Helper()
	h := &targetHosts{entry: hostexec.HostEntry{Cfg: hosts.HostCfg{SSH: "fake-first", SSHPort: 22, SSHOpts: []string{"-4"}}, Generation: 1}}
	x := &targetExec{hosts: h}
	clk := portstest.NewFakeClock(0)
	tasks := &portstest.FakeBgTasks{}
	httpFake := &portstest.FakeAPIHTTP{Handle: func(req *http.Request) (*http.Response, error) {
		body := `{"device_code":"fake-device","user_code":"FAKE-CODE","expires_in":120,"interval":5}`
		if strings.Contains(req.URL.Path, "access_token") {
			body = `{"access_token":"fake-test-token"}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	}}
	svc, err := New(Deps{Hosts: h, Exec: x, HTTP: httpFake, Clock: clk, Tasks: tasks})
	if err != nil {
		t.Fatal(err)
	}
	return &targetRig{svc, h, x, clk, tasks, httpFake}
}
func (r *targetRig) start(t *testing.T) {
	t.Helper()
	mode := "device"
	if _, err := r.svc.Login(context.Background(), "remote", &mode, nil); err != nil {
		t.Fatal(err)
	}
	r.clock.BlockUntilWaiters(1)
}

func TestDeviceLoginRejectsAChangedTarget(t *testing.T) {
	r := newTargetRig(t)
	r.start(t)
	r.host.change("fake-second")
	r.clock.Advance(5 * time.Second)
	r.tasks.Wait()
	if r.exec.writeCount() != 0 {
		t.Fatal("sent to changed target")
	}
	d := r.svc.devices.byHost["remote"]
	if d == nil || d.errorText == nil || !strings.Contains(*d.errorText, "主機已更換") {
		t.Fatalf("session=%v", d)
	}
}
func TestDeviceLoginSurvivesReconnectToSameTarget(t *testing.T) {
	r := newTargetRig(t)
	r.start(t)
	r.host.change("fake-first")
	r.clock.Advance(5 * time.Second)
	r.tasks.Wait()
	if r.exec.writeCount() != 1 {
		t.Fatalf("writes=%d", r.exec.writeCount())
	}
	if r.svc.devices.byHost["remote"] != nil {
		t.Fatal("session remains")
	}
}
func TestCopyRejectsTargetChangedDuringLocalTokenRead(t *testing.T) {
	r := newTargetRig(t)
	r.exec.onToken = func() { r.host.change("fake-second") }
	mode := "copy"
	_, err := r.svc.Login(context.Background(), "remote", &mode, nil)
	if err == nil || !strings.Contains(err.Error(), "主機已更換") || r.exec.writeCount() != 0 {
		t.Fatalf("error=%v writes=%d", err, r.exec.writeCount())
	}
}
func TestGenerationFenceRefusesAChangeImmediatelyBeforeWrite(t *testing.T) {
	r := newTargetRig(t)
	scope, err := r.svc.captureLogin("remote")
	if err != nil {
		t.Fatal(err)
	}
	r.exec.beforeExec = func() { r.host.change("fake-second") }
	ctx := context.WithValue(context.Background(), loginScopeKey{}, scope)
	if err = r.svc.applyToken(ctx, "remote", secret{value: "fake-test-token"}); err == nil || r.exec.writeCount() != 0 {
		t.Fatalf("error=%v writes=%d", err, r.exec.writeCount())
	}
}
func TestGenerationFenceRetriesOnceAfterSameTargetReconnect(t *testing.T) {
	r := newTargetRig(t)
	scope, err := r.svc.captureLogin("remote")
	if err != nil {
		t.Fatal(err)
	}
	r.exec.beforeExec = func() { r.host.change("fake-first") }
	ctx := context.WithValue(context.Background(), loginScopeKey{}, scope)
	if err = r.svc.applyToken(ctx, "remote", secret{value: "fake-test-token"}); err != nil || r.exec.writeCount() != 1 {
		t.Fatalf("error=%v writes=%d", err, r.exec.writeCount())
	}
}
func TestForgetHostCancelsLoginEvenIfTheTargetIsRecreated(t *testing.T) {
	r := newTargetRig(t)
	r.start(t)
	r.svc.ForgetHost("remote")
	r.host.change("fake-first")
	r.clock.Advance(time.Minute)
	r.tasks.Wait()
	if r.exec.writeCount() != 0 || r.svc.devices.byHost["remote"] != nil || len(r.http.Seen()) != 1 {
		t.Fatal("forgotten login survived")
	}
}
func TestTokenIsOnlyStdinAndErrorEchoIsRedacted(t *testing.T) {
	r := newTargetRig(t)
	scope, err := r.svc.captureLogin("remote")
	if err != nil {
		t.Fatal(err)
	}
	r.exec.stderr = "failure fake-test-token"
	ctx := context.WithValue(context.Background(), loginScopeKey{}, scope)
	err = r.svc.applyToken(ctx, "remote", secret{value: "fake-test-token"})
	if err == nil || strings.Contains(err.Error(), "fake-test-token") {
		t.Fatalf("error=%v", err)
	}
	if len(r.exec.writes) != 1 || string(r.exec.writes[0]) != "fake-test-token\n" {
		t.Fatal("stdin mismatch")
	}
	for _, s := range r.exec.scripts {
		if strings.Contains(s, "fake-test-token") {
			t.Fatal("token in script")
		}
	}
}
func TestCancelStopsTheDeviceLoginAndDeletesTheSession(t *testing.T) {
	r := newTargetRig(t)
	r.start(t)
	if _, err := r.svc.Cancel(context.Background(), "remote"); err != nil {
		t.Fatal(err)
	}
	r.clock.Advance(time.Minute)
	r.tasks.Wait()
	if r.exec.writeCount() != 0 || r.svc.devices.byHost["remote"] != nil || len(r.http.Seen()) != 1 {
		t.Fatal("canceled login survived")
	}
}

func TestCancelPreventsALateDeviceCodeFromStartingAPoll(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newTargetRig(t)
		defer func() {
			r.svc.abortDevice("remote")
			r.tasks.Wait()
		}()
		entered, release := make(chan struct{}), make(chan struct{})
		r.http.Handle = func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.Path, "access_token") {
				return tokenReply(200, `{"access_token":"fake-test-token"}`)(req)
			}
			close(entered)
			<-release
			return tokenReply(200, `{"device_code":"fake-device","user_code":"FAKE-CODE","expires_in":120,"interval":5}`)(req)
		}
		mode := "device"
		done := make(chan error, 1)
		go func() {
			_, err := r.svc.Login(context.Background(), "remote", &mode, nil)
			done <- err
		}()
		<-entered
		if _, err := r.svc.Cancel(context.Background(), "remote"); err != nil {
			close(release)
			t.Fatal(err)
		}
		close(release)
		if err := <-done; err == nil {
			t.Error("canceled login succeeded")
		}
		synctest.Wait()
		r.clock.Advance(time.Minute)
		r.tasks.Wait()
		r.svc.devices.mu.Lock()
		remaining := r.svc.devices.byHost["remote"] != nil
		r.svc.devices.mu.Unlock()
		if remaining || len(r.http.Seen()) != 1 || r.exec.writeCount() != 0 {
			t.Fatalf("remaining=%v requests=%d writes=%d", remaining, len(r.http.Seen()), r.exec.writeCount())
		}
	})
}
func TestOldLoginFinishingDoesNotRemoveTheNewSession(t *testing.T) {
	r := newTargetRig(t)
	r.svc.devices.byHost["remote"] = &session{deviceCode: secret{value: "fake-new"}}
	r.svc.finishDevice(context.Background(), "remote", secret{value: "fake-old"}, secret{value: "fake-test-token"})
	if d := r.svc.devices.byHost["remote"]; d == nil || d.deviceCode.value != "fake-new" {
		t.Fatal("new session deleted")
	}
}
func TestUnknownLoginStateSerializesAsNull(t *testing.T) {
	st := ParseProbe("AM_PATH /fake/gh\n")
	b, err := json.Marshal(st.toJSON("remote", nil, nil, nil))
	if err != nil || !strings.Contains(string(b), `"logged_in":null`) {
		t.Fatalf("json=%s err=%v", b, err)
	}
}

type recordingClock struct {
	*portstest.FakeClock
	waits []time.Duration
}

func (c *recordingClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.waits = append(c.waits, d)
	c.Advance(d)
	return nil
}
func TestSlowDownAddsFiveSecondsToThePollingInterval(t *testing.T) {
	calls := 0
	r := newPollRig(t, func(*http.Request) (*http.Response, error) {
		calls++
		body := `{"error":"slow_down"}`
		if calls == 2 {
			body = `{"error":"access_denied"}`
		}
		return tokenReply(200, body)(nil)
	})
	clock := &recordingClock{FakeClock: portstest.NewFakeClock(0)}
	r.svc.d.Clock = clock
	expiry := clock.MonoNow() + ports.MonoTime(time.Minute)
	r.session("remote", "fake-device", expiry)
	r.svc.pollDevice(context.Background(), "remote", secret{value: "fake-device"}, expiry, time.Second)
	if len(clock.waits) != 2 || clock.waits[0] != time.Second || clock.waits[1] != 6*time.Second {
		t.Fatalf("waits=%v", clock.waits)
	}
}
func TestTransientBackoffNeverExceedsThirtySeconds(t *testing.T) {
	calls := 0
	r := newPollRig(t, func(*http.Request) (*http.Response, error) {
		calls++
		if calls < 7 {
			return nil, errors.New("fake failure")
		}
		return tokenReply(200, `{"error":"access_denied"}`)(nil)
	})
	clock := &recordingClock{FakeClock: portstest.NewFakeClock(0)}
	r.svc.d.Clock = clock
	expiry := clock.MonoNow() + ports.MonoTime(3*time.Minute)
	r.session("remote", "fake-device", expiry)
	r.svc.pollDevice(context.Background(), "remote", secret{value: "fake-device"}, expiry, time.Second)
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second}
	if !slices.Equal(clock.waits, want) {
		t.Fatalf("waits=%v", clock.waits)
	}
}
func TestNewDeviceCodeReplacesTheOldPollOnlyAfterSuccess(t *testing.T) {
	for _, success := range []bool{false, true} {
		t.Run(map[bool]string{false: "failed", true: "succeeded"}[success], func(t *testing.T) {
			r := newTargetRig(t)
			defer func() {
				r.svc.abortDevice("remote")
				r.tasks.Wait()
			}()
			r.start(t)
			old := r.svc.devices.byHost["remote"]
			var activeDuringRequest bool
			r.http.Handle = func(req *http.Request) (*http.Response, error) {
				if req.URL.Path == "/login/oauth/access_token" {
					return tokenReply(200, `{"access_token":"fake-test-token"}`)(req)
				}
				activeDuringRequest = r.svc.stillPolling("remote", old.deviceCode)
				if !success {
					return tokenReply(503, `{}`)(req)
				}
				return tokenReply(200, `{"device_code":"fake-new-device","user_code":"FAKE-NEW"}`)(req)
			}
			mode := "device"
			reply, err := r.svc.Login(context.Background(), "remote", &mode, nil)
			if success {
				if err != nil {
					t.Fatal(err)
				}
				pending, _ := reply["pending"].(map[string]any)
				if pending["user_code"] != "FAKE-NEW" ||
					r.svc.stillPolling("remote", old.deviceCode) {
					t.Fatal("new device code did not replace the old one")
				}
			} else {
				if err == nil {
					t.Fatal("replacement succeeded despite the upstream failure")
				}
				r.clock.Advance(5 * time.Second)
				r.tasks.Wait()
				if r.exec.writeCount() != 1 {
					t.Fatal("previous authorization did not complete")
				}
			}
			if !activeDuringRequest {
				t.Fatal("previous poll stopped before the new request returned")
			}
		})
	}
}

func TestLateDeviceCodeCannotReplaceNewerDeviceCode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newTargetRig(t)
		defer func() {
			r.svc.abortDevice("remote")
			r.tasks.Wait()
		}()
		entered := make(chan struct{})
		release := make(chan struct{})
		r.http.Handle = func(req *http.Request) (*http.Response, error) {
			if len(r.http.Seen()) == 1 {
				close(entered)
				<-release
				return tokenReply(200, `{"device_code":"fake-older-device","user_code":"FAKE-OLDER"}`)(req)
			}
			return tokenReply(200, `{"device_code":"fake-newer-device","user_code":"FAKE-NEWER"}`)(req)
		}
		mode := "device"
		done := make(chan error, 1)
		go func() {
			_, err := r.svc.Login(context.Background(), "remote", &mode, nil)
			done <- err
		}()
		<-entered
		_, newerErr := r.svc.Login(context.Background(), "remote", &mode, nil)
		close(release)
		olderErr := <-done
		if newerErr != nil || olderErr == nil || !r.svc.stillPolling("remote", secret{value: "fake-newer-device"}) {
			t.Fatalf("newer error=%v, older error=%v, newer session must stay active", newerErr, olderErr)
		}
	})
}

func TestPossibleSentFailureIsNotRetried(t *testing.T) {
	r := newTargetRig(t)
	scope, err := r.svc.captureLogin("remote")
	if err != nil {
		t.Fatal(err)
	}
	r.exec.afterWrite = ports.NewPortError(ports.PortUnavailable, "fake transport failure")
	ctx := context.WithValue(context.Background(), loginScopeKey{}, scope)
	if err = r.svc.applyToken(ctx, "remote", secret{value: "fake-test-token"}); err == nil || r.exec.writeCount() != 1 {
		t.Fatalf("err=%v writes=%d", err, r.exec.writeCount())
	}
}
func TestLoginTargetComparesConnectionFields(t *testing.T) {
	base := hosts.HostCfg{SSH: "fake-first", SSHPort: 22, SSHOpts: []string{"-4"}, RemotePath: "/fake/a"}
	cases := []struct {
		name   string
		change func(*hosts.HostCfg)
		same   bool
	}{
		{"address", func(c *hosts.HostCfg) { c.SSH = "fake-second" }, false},
		{"port", func(c *hosts.HostCfg) { c.SSHPort = 23 }, false},
		{"options", func(c *hosts.HostCfg) { c.SSHOpts = []string{"-6"} }, false},
		{"remote path", func(c *hosts.HostCfg) { c.RemotePath = "/fake/b" }, true},
	}
	for _, v := range cases {
		t.Run(v.name, func(t *testing.T) {
			c := base
			v.change(&c)
			if sameLoginTarget(base, c) != v.same {
				t.Fatalf("same target differs")
			}
		})
	}
}

func TestForgottenCopyCannotWriteToRecreatedSameTarget(t *testing.T) {
	r := newTargetRig(t)
	r.exec.onToken = func() { r.svc.ForgetHost("remote"); r.host.change("fake-first") }
	mode := "copy"
	_, err := r.svc.Login(context.Background(), "remote", &mode, nil)
	if err == nil || r.exec.writeCount() != 0 {
		t.Fatalf("err=%v writes=%d", err, r.exec.writeCount())
	}
}

func TestChangedTargetRejectsEveryRemoteLoginStep(t *testing.T) {
	r := newTargetRig(t)
	scope, err := r.svc.captureLogin("remote")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(context.Background(), loginScopeKey{}, scope)
	r.host.change("fake-second")
	_, statusErr := r.svc.readStatus(ctx, "remote")
	switchErr := r.svc.switchUser(ctx, "remote", "fake-user")
	logoutErr := r.svc.logoutUser(ctx, "remote", "fake-user")
	tokenErr := r.svc.applyToken(ctx, "remote", secret{value: "fake-test-token"})
	for _, e := range []error{statusErr, switchErr, logoutErr, tokenErr} {
		if e == nil || !strings.Contains(e.Error(), "主機已更換") {
			t.Fatalf("err=%v", e)
		}
	}
	if len(r.exec.scripts) != 0 {
		t.Fatal("command sent to changed target")
	}
}

func TestCancellationEndsThePollWithoutAdvancingTime(t *testing.T) {
	for _, forget := range []bool{false, true} {
		t.Run(map[bool]string{false: "cancel", true: "forget"}[forget], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newTargetRig(t)
				r.start(t)
				r.svc.devices.mu.Lock()
				old := r.svc.devices.byHost["remote"]
				r.svc.devices.mu.Unlock()
				defer old.stopPoll()
				if forget {
					r.svc.ForgetHost("remote")
				} else if _, err := r.svc.Cancel(context.Background(), "remote"); err != nil {
					t.Fatal(err)
				}
				done := make(chan struct{})
				go func() { r.tasks.Wait(); close(done) }()
				synctest.Wait()
				select {
				case <-done:
				default:
					t.Fatal("poll still running")
				}
			})
		})
	}
}

func TestForgetDuringDeviceSetupPreventsRegistration(t *testing.T) {
	r := newTargetRig(t)
	r.http.Handle = func(*http.Request) (*http.Response, error) {
		r.svc.ForgetHost("remote")
		r.host.change("fake-first")
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"device_code":"fake-device","user_code":"FAKE-CODE","expires_in":120,"interval":5}`))}, nil
	}
	mode := "device"
	_, err := r.svc.Login(context.Background(), "remote", &mode, nil)
	if err == nil || r.svc.devices.byHost["remote"] != nil || r.exec.writeCount() != 0 {
		t.Fatalf("err=%v", err)
	}
}

func TestForgottenDeviceReportsTheHostChange(t *testing.T) {
	r := newTargetRig(t)
	r.start(t)
	r.svc.ForgetHost("remote")
	r.tasks.Wait()
	state, err := r.svc.Status(context.Background(), "remote")
	if err != nil || state["pending"] != nil || state["error"] != "主機已更換" {
		t.Fatalf("state=%v err=%v", state, err)
	}
	if _, err = r.svc.Cancel(context.Background(), "remote"); err != nil {
		t.Fatal(err)
	}
	state, err = r.svc.Status(context.Background(), "remote")
	if err != nil || state["error"] != nil {
		t.Fatalf("state=%v err=%v", state, err)
	}
}

func TestANewLoginClearsThePreviousHostChangeMessage(t *testing.T) {
	r := newTargetRig(t)
	r.start(t)
	r.svc.ForgetHost("remote")
	r.tasks.Wait()
	mode, user := "switch", "fake-user"
	if _, err := r.svc.Login(context.Background(), "remote", &mode, &user); err != nil {
		t.Fatal(err)
	}
	state, err := r.svc.Status(context.Background(), "remote")
	if err != nil || state["error"] != nil {
		t.Fatalf("state=%v err=%v", state, err)
	}
}

type blockedFirstStatus struct {
	*targetExec
	mu      sync.Mutex
	blocked bool
	entered chan struct{}
	release chan struct{}
}

func (e *blockedFirstStatus) Exec(ctx context.Context, fence ports.HostFence, script string, stdin []byte) (ports.ExecResult, error) {
	result, err := e.targetExec.Exec(ctx, fence, script, stdin)
	if fence.HostID != hosts.LocalHost && strings.Contains(script, "AM_PATH") {
		e.mu.Lock()
		first := !e.blocked
		e.blocked = true
		e.mu.Unlock()
		if first {
			close(e.entered)
			<-e.release
		}
	}
	return result, err
}

func TestEarlierLoginCannotCancelLaterDeviceSession(t *testing.T) {
	for _, replaceHost := range []bool{false, true} {
		t.Run(map[bool]string{false: "concurrent", true: "host-replaced"}[replaceHost], func(t *testing.T) {
			r := newTargetRig(t)
			block := &blockedFirstStatus{targetExec: r.exec, entered: make(chan struct{}), release: make(chan struct{})}
			r.svc.d.Exec = block
			mode := "device"
			done := make(chan error, 1)
			go func() { _, err := r.svc.Login(context.Background(), "remote", &mode, nil); done <- err }()
			<-block.entered
			if replaceHost {
				r.svc.ForgetHost("remote")
				r.host.change("fake-second")
			}
			if _, err := r.svc.Login(context.Background(), "remote", &mode, nil); err != nil {
				t.Fatal(err)
			}
			r.svc.devices.mu.Lock()
			newSession := r.svc.devices.byHost["remote"]
			r.svc.devices.mu.Unlock()
			close(block.release)
			if err := <-done; err == nil {
				t.Fatal("old login succeeded")
			}
			r.svc.devices.mu.Lock()
			got := r.svc.devices.byHost["remote"]
			r.svc.devices.mu.Unlock()
			if got == nil || got != newSession {
				t.Fatal("new session was replaced or canceled")
			}
			r.svc.abortDevice("remote")
			r.tasks.Wait()
		})
	}
}

type changingFenceHosts struct {
	*targetHosts
	remoteLookups int
}

func (h *changingFenceHosts) CurrentFence(ctx context.Context, host string) (*ports.HostFence, error) {
	fence, err := h.targetHosts.CurrentFence(ctx, host)
	if host != hosts.LocalHost {
		h.remoteLookups++
		h.change("fake-second")
	}
	return fence, err
}

func TestLoginCapturesTargetWithoutASeparateFenceLookup(t *testing.T) {
	r := newTargetRig(t)
	h := &changingFenceHosts{targetHosts: r.host}
	r.svc.d.Hosts = h
	mode := "copy"
	if _, err := r.svc.Login(context.Background(), "remote", &mode, nil); err != nil {
		t.Fatal(err)
	}
	if h.remoteLookups != 0 {
		t.Fatal("a separate fence lookup allowed the target to change before capture")
	}
	current, _ := r.host.Resolve("remote")
	if current.Cfg.SSH != "fake-first" || r.exec.writeCount() != 1 {
		t.Fatal("the write did not stay on the captured target")
	}
}
