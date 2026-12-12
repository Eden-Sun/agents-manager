package cclass

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/configcheck"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type shellCall struct {
	op, host, pane, text, source string
	lines                        uint32
	ansi, enter, confirmed       bool
	keys                         []string
	cwd                          *string
}

type fakeShells struct {
	mu       sync.Mutex
	calls    []shellCall
	list     []HostShell
	sendErr  error
	closeErr error
	echoErr  error
	drafts   []string
}

func (f *fakeShells) rec(c shellCall) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, c)
}

func (f *fakeShells) Open(_ context.Context, host string, cwd *string) (HostShell, error) {
	f.rec(shellCall{op: "open", host: host, cwd: cwd})
	return HostShell{Host: host, HerdrSession: "agm", WorkspaceID: "w1", TabID: "t1", PaneID: "w1:p1", CWD: "/tmp", CreatedAt: "2026-01-01T00:00:00.000Z"}, nil
}

func (f *fakeShells) List(_ context.Context, host string) ([]HostShell, error) {
	f.rec(shellCall{op: "list", host: host})
	return f.list, nil
}

func (f *fakeShells) Read(_ context.Context, host, pane, source string, lines uint32, ansi bool) (map[string]any, error) {
	f.rec(shellCall{op: "read", host: host, pane: pane, source: source, lines: lines, ansi: ansi})
	return map[string]any{"host": host, "pane_id": pane, "text": "screen"}, nil
}

func (f *fakeShells) SendText(_ context.Context, host, pane, text string, enter bool) error {
	f.rec(shellCall{op: "text", host: host, pane: pane, text: text, enter: enter})
	return f.sendErr
}

func (f *fakeShells) SendKeys(_ context.Context, host, pane string, keys []string) error {
	f.rec(shellCall{op: "keys", host: host, pane: pane, keys: keys})
	return f.sendErr
}

func (f *fakeShells) EchoTerminal(_ context.Context, host, pane string) (map[string]any, error) {
	f.rec(shellCall{op: "echo", host: host, pane: pane})
	if f.echoErr != nil {
		return nil, f.echoErr
	}
	return map[string]any{"format": "ansi", "pane_id": pane, "text": "typed-echo"}, nil
}

func (f *fakeShells) CloseConfirmed(_ context.Context, host, pane string, confirmed bool) error {
	f.rec(shellCall{op: "close", host: host, pane: pane, confirmed: confirmed})
	return f.closeErr
}

func (f *fakeShells) ClearDraft(_ context.Context, host, pane string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.drafts = append(f.drafts, host+"/"+pane)
}

func (f *fakeShells) ops() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.calls))
	for i, c := range f.calls {
		out[i] = c.op
	}
	return out
}

func (f *fakeShells) last() shellCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[len(f.calls)-1]
}

func shellEnv(t *testing.T) (*env, *fakeShells) {
	e := newEnv(t)
	fs := &fakeShells{}
	e.rt.Shells = fs
	return e, fs
}

const hostPane = "/api/hosts/local/shells/w1:p1"

func TestTextAndKeyNamesAreBoundedBeforeTheyReachHerdr(t *testing.T) {
	if CheckText(strings.Repeat("a", MaxTextBytes)) != nil || CheckText("") != nil {
		t.Fatal("text within the limit is accepted")
	}
	var lc *ports.LcError
	if err := CheckText(strings.Repeat("a", MaxTextBytes+1)); !errors.As(err, &lc) || lc.Kind != ports.LcBad {
		t.Fatalf("too long = %v", err)
	}
	ok := func(k ...string) bool { return CheckKeys(k) == nil }
	if !ok("ctrl+c") || !ok("enter") || !ok("y") || !ok("shift+tab", "up", "up") || !ok("/") {
		t.Fatal("normal keys")
	}
	if ok() || ok("ctrl+c\nrm -rf ~") || ok("ctrl c") || ok("a\x00") || ok(strings.Repeat("x", 33)) || ok("a　") {
		t.Fatal("bad keys must be refused")
	}
	many := make([]string, MaxKeys+1)
	for i := range many {
		many[i] = "a"
	}
	if ok(many...) || !ok(many[:MaxKeys]...) {
		t.Fatal("key count limit")
	}
	if !ok(strings.Repeat("é", 32)) {
		t.Fatal("key length counts characters, not bytes")
	}
}

func TestOverLongTextOrBadKeysNeverReachTheShell(t *testing.T) {
	e, fs := shellEnv(t)
	big := `{"text":"` + strings.Repeat("a", MaxTextBytes+1) + `"}`
	if got := e.call(hostShellText, auth.User, http.MethodPost, hostPane+"/text", big, "name", "local", "pane_id", "w1:p1"); got.status != http.StatusBadRequest {
		t.Fatalf("big text = %d", got.status)
	}
	if got := e.call(hostShellKeys, auth.User, http.MethodPost, hostPane+"/keys", `{"keys":["ctrl c"]}`, "name", "local", "pane_id", "w1:p1"); got.status != http.StatusBadRequest {
		t.Fatalf("bad key = %d", got.status)
	}
	if got := e.call(hostShellKeys, auth.User, http.MethodPost, hostPane+"/keys", `{}`, "name", "local", "pane_id", "w1:p1"); got.status != http.StatusUnprocessableEntity {
		t.Fatalf("missing keys = %d", got.status)
	}
	if got := e.call(hostShellText, auth.User, http.MethodPost, hostPane+"/text", `{"enter":false}`, "name", "local", "pane_id", "w1:p1"); got.status != http.StatusUnprocessableEntity {
		t.Fatalf("missing text = %d", got.status)
	}
	if len(fs.ops()) != 0 {
		t.Fatalf("shell touched: %v", fs.ops())
	}
}

func TestAnEchoAfterASendCarriesTheAnsiSnapshotAndPlainSendsStayEmpty(t *testing.T) {
	e, fs := shellEnv(t)
	got := e.call(hostShellText, auth.User, http.MethodPost, hostPane+"/text?echo=ansi", `{"text":"ls"}`, "name", "local", "pane_id", "w1:p1")
	term, _ := got.body["terminal"].(map[string]any)
	if got.status != http.StatusOK || term["format"] != "ansi" || term["pane_id"] != "w1:p1" {
		t.Fatalf("echo = %d %v", got.status, got.body)
	}
	if c := fs.calls[0]; c.text != "ls" || !c.enter {
		t.Fatalf("enter defaults to true: %+v", c)
	}
	got = e.call(hostShellText, auth.User, http.MethodPost, hostPane+"/text", `{"text":"","enter":false}`, "name", "local", "pane_id", "w1:p1")
	if got.raw != `{}` || fs.last().enter {
		t.Fatalf("plain = %s %+v", got.raw, fs.last())
	}
	got = e.call(hostShellKeys, auth.User, http.MethodPost, hostPane+"/keys?echo=text&echo=ansi", `{"keys":["enter"]}`, "name", "local", "pane_id", "w1:p1")
	if _, ok := got.body["terminal"]; !ok {
		t.Fatalf("the last echo value wins like Rust's query map: %v", got.body)
	}
	if !reflect.DeepEqual(fs.ops(), []string{"text", "echo", "text", "keys", "echo"}) {
		t.Fatalf("ops = %v", fs.ops())
	}
}

func TestAFailedEchoReadKeepsTheSendSuccessful(t *testing.T) {
	e, fs := shellEnv(t)
	fs.echoErr = errors.New("read failed")
	got := e.call(hostShellKeys, auth.User, http.MethodPost, hostPane+"/keys?echo=ansi", `{"keys":["enter"]}`, "name", "local", "pane_id", "w1:p1")
	if got.status != http.StatusOK || got.raw != `{"terminal":null}` {
		t.Fatalf("= %d %s", got.status, got.raw)
	}
}

func TestASendFailureIsReturnedWithoutAnEcho(t *testing.T) {
	e, fs := shellEnv(t)
	fs.sendErr = &ports.LcError{Kind: ports.LcNotFound, Message: "shell"}
	got := e.call(hostShellText, auth.User, http.MethodPost, hostPane+"/text?echo=ansi", `{"text":"x"}`, "name", "local", "pane_id", "w1:p1")
	if got.status != http.StatusNotFound || got.body["what"] != "shell" {
		t.Fatalf("= %d %v", got.status, got.body)
	}
	if !reflect.DeepEqual(fs.ops(), []string{"text"}) {
		t.Fatalf("ops = %v", fs.ops())
	}
}

func TestACloseRefusalKeepsTheDraftAndASuccessClearsIt(t *testing.T) {
	e, fs := shellEnv(t)
	fs.closeErr = &ports.LcError{Kind: ports.LcUpstream, Message: "pane.close refused"}
	got := e.call(closeHostShell, auth.User, http.MethodDelete, hostPane+"?confirm=true", "", "name", "local", "pane_id", "w1:p1")
	if got.status != http.StatusBadGateway || len(fs.drafts) != 0 || !fs.last().confirmed {
		t.Fatalf("refusal = %d drafts=%v %+v", got.status, fs.drafts, fs.last())
	}
	fs.closeErr = nil
	got = e.call(closeHostShell, auth.User, http.MethodDelete, hostPane+"?confirm=%20yes%20", "", "name", "local", "pane_id", "w1:p1")
	if got.status != http.StatusOK || got.raw != `{}` || !reflect.DeepEqual(fs.drafts, []string{"local/w1:p1"}) || !fs.last().confirmed {
		t.Fatalf("close = %d %s %v", got.status, got.raw, fs.drafts)
	}
	e.call(closeHostShell, auth.User, http.MethodDelete, hostPane+"?confirm=no", "", "name", "local", "pane_id", "w1:p1")
	if fs.last().confirmed {
		t.Fatal("confirm=no is not a confirmation")
	}
}

func TestTheTerminalQueryKeepsRustDefaultsAndBounds(t *testing.T) {
	e, fs := shellEnv(t)
	for _, c := range []struct {
		query, source string
		lines         uint32
		ansi          bool
	}{
		{"", "visible", 200, false},
		{"?source=recent&lines=5", "recent", 5, false},
		{"?lines=0", "visible", 1, false},
		{"?lines=99999", "visible", 2000, false},
		{"?lines=abc", "visible", 200, false},
		{"?lines=-3", "visible", 200, false},
		{"?lines=%2B7", "visible", 7, false},
		{"?lines=99999999999", "visible", 200, false},
		{"?format=text", "visible", 200, false},
		{"?format=ansi&lines=1&lines=9", "visible", 9, true},
	} {
		got := e.call(hostShellTerminal, auth.User, http.MethodGet, hostPane+"/terminal"+c.query, "", "name", "local", "pane_id", "w1:p1")
		l := fs.last()
		if got.status != http.StatusOK || l.source != c.source || l.lines != c.lines || l.ansi != c.ansi {
			t.Errorf("%q = %d %+v", c.query, got.status, l)
		}
	}
	n := len(fs.ops())
	if got := e.call(hostShellTerminal, auth.User, http.MethodGet, hostPane+"/terminal?format=html", "", "name", "local", "pane_id", "w1:p1"); got.status != http.StatusBadRequest || got.body["message"] != "bad format" {
		t.Fatalf("bad format = %d %v", got.status, got.body)
	}
	if len(fs.ops()) != n {
		t.Fatal("a bad format must not read the pane")
	}
}

func TestListAndOpenShapes(t *testing.T) {
	e, fs := shellEnv(t)
	got := e.call(listHostShells, auth.User, http.MethodGet, "/api/hosts/local/shells", "", "name", "local")
	if got.raw != `{"host":"local","max":8,"shells":[]}` {
		t.Fatalf("empty list = %s", got.raw)
	}
	fs.list = []HostShell{{Host: "local", PaneID: "w1:p1"}}
	got = e.call(listHostShells, auth.User, http.MethodGet, "/api/hosts/local/shells", "", "name", "local")
	if shells, _ := got.body["shells"].([]any); len(shells) != 1 {
		t.Fatalf("list = %v", got.body)
	}
	got = e.call(openHostShell, auth.User, http.MethodPost, "/api/hosts/local/shells", "", "name", "local")
	if got.status != http.StatusOK || got.body["pane_id"] != "w1:p1" || got.body["created_at"] == nil || fs.last().cwd != nil {
		t.Fatalf("open without body = %d %v", got.status, got.body)
	}
	got = e.call(openHostShell, auth.User, http.MethodPost, "/api/hosts/local/shells", `{"cwd":"/srv"}`, "name", "local")
	if got.status != http.StatusOK || fs.last().cwd == nil || *fs.last().cwd != "/srv" {
		t.Fatalf("open with cwd = %d %+v", got.status, fs.last())
	}
	if got := e.call(openHostShell, auth.User, http.MethodPost, "/api/hosts/local/shells", `{"cwd":`, "name", "local"); got.status != http.StatusBadRequest {
		t.Fatalf("broken body = %d", got.status)
	}
}

func TestEveryShellRouteIsUserOnlyAndFailsClosedWhenUnwired(t *testing.T) {
	e, fs := shellEnv(t)
	cases := []struct {
		h            handlerFunc
		method, body string
	}{
		{listHostShells, http.MethodGet, ""},
		{openHostShell, http.MethodPost, "{}"},
		{closeHostShell, http.MethodDelete, ""},
		{hostShellTerminal, http.MethodGet, ""},
		{hostShellText, http.MethodPost, `{"text":"id"}`},
		{hostShellKeys, http.MethodPost, `{"keys":["enter"]}`},
		{hostShellLoginStatus, http.MethodGet, ""},
		{hostShellLoginCode, http.MethodPost, `{"code":"abc"}`},
	}
	for i, c := range cases {
		if got := e.call(c.h, auth.Bot, c.method, hostPane, c.body, "name", "local", "pane_id", "w1:p1"); got.status != http.StatusForbidden || got.body["reason"] != "user_only" {
			t.Errorf("case %d by bot = %d %v", i, got.status, got.body)
		}
	}
	if len(fs.ops()) != 0 {
		t.Fatalf("bots touched the shell: %v", fs.ops())
	}
	e.rt.Shells = nil
	for i, c := range cases {
		if got := e.call(c.h, auth.User, c.method, hostPane, c.body, "name", "local", "pane_id", "w1:p1"); got.status != http.StatusServiceUnavailable || got.body["reason"] != "not_wired" {
			t.Errorf("case %d unwired = %d %v", i, got.status, got.body)
		}
	}
}

type fakeLogin struct {
	codes []string
	err   error
}

func (f *fakeLogin) Status(_ context.Context, host, pane string) (map[string]any, error) {
	return map[string]any{"host": host, "pane_id": pane, "url": "https://example.test/oauth"}, f.err
}

func (f *fakeLogin) SubmitCode(_ context.Context, host, pane, code string) (map[string]any, error) {
	if f.err != nil {
		return nil, f.err
	}
	f.codes = append(f.codes, code)
	return map[string]any{"sent": true}, nil
}

func TestLoginAssistResponsesAreNeverCached(t *testing.T) {
	e, _ := shellEnv(t)
	fl := &fakeLogin{}
	e.rt.Login = fl
	r := e.call(hostShellLoginStatus, auth.User, http.MethodGet, hostPane+"/login", "", "name", "local", "pane_id", "w1:p1")
	if r.status != http.StatusOK || r.body["url"] == nil {
		t.Fatalf("status = %d %v", r.status, r.body)
	}
	got := e.callWithHeaders(hostShellLoginCode, http.MethodPost, hostPane+"/login/code", `{"code":" abc "}`)
	if got.Code != http.StatusOK || got.Header().Get("Cache-Control") != "no-store" || !reflect.DeepEqual(fl.codes, []string{" abc "}) {
		t.Fatalf("code = %d %q %v", got.Code, got.Header().Get("Cache-Control"), fl.codes)
	}
	if got := e.callWithHeaders(hostShellLoginStatus, http.MethodGet, hostPane+"/login", ""); got.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("status must be no-store")
	}
	fl.err = ports.NewLcConflict("not_awaiting_code", map[string]any{"sent": false})
	if got := e.call(hostShellLoginCode, auth.User, http.MethodPost, hostPane+"/login/code", `{"code":"x"}`, "name", "local", "pane_id", "w1:p1"); got.status != http.StatusConflict || got.body["reason"] != "not_awaiting_code" {
		t.Fatalf("conflict = %d %v", got.status, got.body)
	}
	if got := e.call(hostShellLoginCode, auth.User, http.MethodPost, hostPane+"/login/code", `{}`, "name", "local", "pane_id", "w1:p1"); got.status != http.StatusUnprocessableEntity {
		t.Fatalf("missing code = %d", got.status)
	}
}

type fakeShellIDs struct {
	mu      sync.Mutex
	calls   []string
	running int
	peak    int
	gate    chan struct{}
}

func (f *fakeShellIDs) Delete(_ context.Context, host, identity string) (map[string]any, error) {
	f.mu.Lock()
	f.calls = append(f.calls, host+"/"+identity)
	f.running++
	if f.running > f.peak {
		f.peak = f.running
	}
	gate := f.gate
	f.mu.Unlock()
	if gate != nil {
		<-gate
	}
	f.mu.Lock()
	f.running--
	f.mu.Unlock()
	return map[string]any{"ok": true, "host": host, "kind": "claude", "identity": identity, "backup_path": "/home/u/.zshrc.agm-backup", "warning": "external_editor_window"}, nil
}

func identityCall(e *env, kind auth.Kind, host, identity, query string) result {
	return e.call(deleteShellIdentity, kind, http.MethodDelete, "/api/hosts/"+host+"/shell-identities/"+identity+query, "", "name", host, "identity", identity)
}

func TestShellDeleteHandlerIsUserOnlyAndReturnsTheRetainedBackup(t *testing.T) {
	e := newEnv(t)
	fd := &fakeShellIDs{}
	e.rt.ShellIDs = fd
	denied := identityCall(e, auth.Bot, "m4p", "cc0", "?kind=claude")
	if denied.status != http.StatusForbidden || denied.body["reason"] != "user_only" || denied.body["identity"] != "cc0" || denied.body["host"] != "m4p" {
		t.Fatalf("bot = %d %v", denied.status, denied.body)
	}
	if len(fd.calls) != 0 {
		t.Fatal("a non-user request must not touch host files")
	}
	ok := identityCall(e, auth.User, "m4p", "cc0", "?kind=claude")
	if ok.status != http.StatusOK || ok.body["backup_path"] != "/home/u/.zshrc.agm-backup" {
		t.Fatalf("ok = %d %v", ok.status, ok.body)
	}
}

func TestShellIdentityDeletionValidatesKindHostAndName(t *testing.T) {
	e := newEnv(t)
	fd := &fakeShellIDs{}
	e.rt.ShellIDs = fd
	for _, c := range []struct{ host, identity, query string }{
		{"m4p", "cc0", ""},
		{"m4p", "cc0", "?kind=codex"},
		{"m4p", "cc7", "?kind=claude"},
		{"m4p", "co1", "?kind=claude"},
		{"M4P", "cc1", "?kind=claude"},
		{"1host", "cc1", "?kind=claude"},
		{strings.Repeat("h", 33), "cc1", "?kind=claude"},
	} {
		got := identityCall(e, auth.User, c.host, c.identity, c.query)
		if got.status != http.StatusBadRequest || got.body["reason"] != "invalid_shell_identity" || got.body["kind"] != "claude" {
			t.Errorf("%+v = %d %v", c, got.status, got.body)
		}
	}
	if len(fd.calls) != 0 {
		t.Fatalf("invalid requests reached the host: %v", fd.calls)
	}
	if got := identityCall(e, auth.User, "local", "cc6", "?kind=claude"); got.status != http.StatusOK {
		t.Fatalf("valid = %d %v", got.status, got.body)
	}
}

func TestASecondSameHostDeleteWaitsForTheFirstToFinish(t *testing.T) {
	e := newEnv(t)
	fd := &fakeShellIDs{gate: make(chan struct{})}
	e.rt.ShellIDs = fd
	var wg sync.WaitGroup
	for _, id := range []string{"cc1", "cc2"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			identityCall(e, auth.User, "m4p", id, "?kind=claude")
		}()
	}
	waitFor(t, func() bool { fd.mu.Lock(); defer fd.mu.Unlock(); return len(fd.calls) == 1 })
	time.Sleep(20 * time.Millisecond)
	fd.mu.Lock()
	if len(fd.calls) != 1 {
		fd.mu.Unlock()
		t.Fatal("the second delete on the same host must wait")
	}
	fd.mu.Unlock()
	close(fd.gate)
	wg.Wait()
	if fd.peak != 1 || len(fd.calls) != 2 {
		t.Fatalf("peak=%d calls=%v", fd.peak, fd.calls)
	}
}

func TestAWaitingShellDeleteGivesUpWhenTheCallerLeaves(t *testing.T) {
	unlock, err := lockShellHost(context.Background(), "solo-host")
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := lockShellHost(ctx, "solo-host"); err == nil {
		t.Fatal("a cancelled waiter must not take the lock")
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met")
		}
		time.Sleep(time.Millisecond)
	}
}

type fakePromoter struct {
	mu      sync.Mutex
	calls   []string
	reqs    []PromoteRequest
	release chan struct{}
	done    chan struct{}
	ctxErr  error
	caller  string
}

func (f *fakePromoter) Promote(ctx context.Context, id string, req PromoteRequest) (map[string]any, error) {
	f.mu.Lock()
	f.caller = configcheck.HTTPCaller(ctx)
	f.calls = append(f.calls, id)
	f.reqs = append(f.reqs, req)
	release, done := f.release, f.done
	f.mu.Unlock()
	if release != nil {
		<-release
	}
	f.mu.Lock()
	f.ctxErr = ctx.Err()
	f.mu.Unlock()
	if done != nil {
		close(done)
	}
	return map[string]any{"bot_id": "new-" + id, "name": "promoted"}, nil
}

func promoteCall(e *env, kind auth.Kind, id, body string) result {
	return e.call(promoteBot, kind, http.MethodPost, "/api/bots/"+id+"/promote", body, "id", id)
}

func TestABotTokenCannotPromoteAChild(t *testing.T) {
	e := newEnv(t)
	fp := &fakePromoter{}
	e.rt.Promoter = fp
	child := e.bot("child")
	got := promoteCall(e, auth.Bot, child, "")
	if got.status != http.StatusForbidden || got.body["reason"] != "user_only" || len(fp.calls) != 0 {
		t.Fatalf("= %d %v %v", got.status, got.body, fp.calls)
	}
	if got := promoteCall(e, auth.Bot, child, `{"name":`); got.status != http.StatusBadRequest {
		t.Fatalf("a broken body is rejected before the principal check like axum: %d", got.status)
	}
}

func TestAPromoteInAHandedOffProjectIsRefusedBeforeAnythingIsCopiedOrWritten(t *testing.T) {
	e := newEnv(t)
	fp := &fakePromoter{}
	e.rt.Promoter = fp
	child := e.bot("child")
	e.exec("UPDATE projects SET handed_off_to = 'agm-host' WHERE id = 'p1'")
	got := promoteCall(e, auth.User, child, "")
	if got.status != http.StatusConflict || got.body["reason"] != "handed_off" || got.body["handed_off_to"] != "agm-host" || got.body["bot_id"] != child {
		t.Fatalf("= %d %v", got.status, got.body)
	}
	if len(fp.calls) != 0 {
		t.Fatal("nothing must be promoted")
	}
}

func TestAPromotePassesTheRequestAndReturnsTheBody(t *testing.T) {
	e := newEnv(t)
	fp := &fakePromoter{}
	e.rt.Promoter = fp
	child := e.bot("child")
	got := promoteCall(e, auth.User, child, `{"name":"top","model":"opus","effort":null,"extra":1}`)
	if got.status != http.StatusOK || got.body["bot_id"] != "new-"+child {
		t.Fatalf("= %d %v", got.status, got.body)
	}
	r := fp.reqs[0]
	if r.Name == nil || *r.Name != "top" || r.Model == nil || *r.Model != "opus" || r.Effort != nil {
		t.Fatalf("req = %+v", r)
	}
	if got := promoteCall(e, auth.User, child, ""); got.status != http.StatusOK || fp.reqs[1].Name != nil {
		t.Fatalf("no body = %d %+v", got.status, fp.reqs[1])
	}
	if got := promoteCall(e, auth.User, child, `{"name":5}`); got.status != http.StatusUnprocessableEntity {
		t.Fatalf("bad type = %d", got.status)
	}
}

func TestAPromoteWhoseHandlerIsDroppedStillFinishes(t *testing.T) {
	e := newEnv(t)
	fp := &fakePromoter{release: make(chan struct{}), done: make(chan struct{})}
	e.rt.Promoter = fp
	e.rt.Background = nil
	child := e.bot("child")
	ctx, cancel := context.WithCancel(context.Background())
	r := requestFor(http.MethodPost, "/api/bots/"+child+"/promote", "")
	r = r.WithContext(ctx)
	r.SetPathValue("id", child)
	errc := make(chan error, 1)
	go func() {
		_, err := promoteBot(ctx, request{Request: r, rt: e.rt, principal: auth.Principal{Kind: auth.User}})
		errc <- err
	}()
	waitFor(t, func() bool { fp.mu.Lock(); defer fp.mu.Unlock(); return len(fp.calls) == 1 })
	cancel()
	if err := <-errc; err == nil {
		t.Fatal("the dropped caller gets an error")
	}
	close(fp.release)
	select {
	case <-fp.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the detached promote did not finish")
	}
	fp.mu.Lock()
	defer fp.mu.Unlock()
	if fp.ctxErr != nil {
		t.Fatalf("the detached work must not see the caller's cancellation: %v", fp.ctxErr)
	}
}

func TestAPromoteCarriesTheHTTPCallerIntoTheDetachedWork(t *testing.T) {
	e := newEnv(t)
	fp := &fakePromoter{}
	e.rt.Promoter = fp
	child := e.bot("child")
	r := requestFor(http.MethodPost, "/api/bots/"+child+"/promote", "")
	r.RemoteAddr = "203.0.113.7:5555"
	r.Header.Set("X-AM-Caller", "tester")
	r.SetPathValue("id", child)
	if _, err := promoteBot(r.Context(), request{Request: r, rt: e.rt, principal: auth.Principal{Kind: auth.User}}); err != nil {
		t.Fatal(err)
	}
	fp.mu.Lock()
	defer fp.mu.Unlock()
	if !strings.Contains(fp.caller, "POST /api/bots/"+child+"/promote") || !strings.Contains(fp.caller, "caller_self_reported=tester") {
		t.Fatalf("requested_by must carry the real caller, got %q", fp.caller)
	}
}

func TestPromoteFailsClosedWhenUnwired(t *testing.T) {
	e := newEnv(t)
	if got := promoteCall(e, auth.User, e.bot("c"), ""); got.status != http.StatusServiceUnavailable || got.body["reason"] != "not_wired" {
		t.Fatalf("= %d %v", got.status, got.body)
	}
}
