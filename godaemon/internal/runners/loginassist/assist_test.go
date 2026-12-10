package loginassist

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const fixtures = "../../../../crates/am-lifecycle/src/lifecycle/fixtures/"

func fixture(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const loginURL = "https://claude.com/cai/oauth/authorize?code=true&client_id=9d1c250a-e61b-44d9-88ed-5944d1962f5e&response_type=code&redirect_uri=https%3A%2F%2Fplatform.claude.com%2Foauth%2Fcode%2Fcallback&scope=org%3Acreate_api_key+user%3Aprofile+user%3Ainference+user%3Asessions%3Aclaude_code+user%3Amcp_servers+user%3Afile_upload+user%3Aplugins&code_challenge=FAKEchallengeFAKEchallengeFAKEchallenge0000&code_challenge_method=S256&state=FAKEstateFAKEstateFAKEstateFAKEstate0000000"

const agyFullURL = "https://accounts.google.com/o/oauth2/auth?access_type=offline&client_id=1071006060591-tmhssin2h21lcre235vtolojh4g403ep.apps.googleusercontent.com&code_challenge=AZACQEgomic4tzhEkHOik4tsX_Jonr9Sieqvx2zgZ9s&code_challenge_method=S256&prompt=consent&redirect_uri=https%3A%2F%2Fantigravity.google%2Foauth-callback&response_type=code&scope=https%3A%2F%2Fwww.googleapis.com%2Fauth%2Fcloud-platform+https%3A%2F%2Fwww.googleapis.com%2Fauth%2Fuserinfo.email+https%3A%2F%2Fwww.googleapis.com%2Fauth%2Fuserinfo.profile+https%3A%2F%2Fwww.googleapis.com%2Fauth%2Fcclog+https%3A%2F%2Fwww.googleapis.com%2Fauth%2Fexperimentsandconfigs+https%3A%2F%2Fwww.googleapis.com%2Fauth%2Faicode+openid&state=sBA1zPfivfOXbw8g4b6zjA"

func unwrapped(t *testing.T) string {
	return fixture(t, fixtures+"claude-2.1.289-auth-login-unwrapped.txt")
}
func wrapped(t *testing.T) string {
	return fixture(t, fixtures+"claude-2.1.289-auth-login-wrapped.txt")
}
func failed(t *testing.T) string { return fixture(t, fixtures+"claude-2.1.289-auth-login-failed.txt") }
func agyMenu(t *testing.T) string {
	return fixture(t, "../../../../crates/am-base/src/login_assist/agy_1_menu.txt")
}
func agyURL(t *testing.T) string {
	return fixture(t, "../../../../crates/am-base/src/login_assist/agy_2_url.txt")
}
func agyFailed(t *testing.T) string {
	return fixture(t, "../../../../crates/am-base/src/login_assist/agy_4_failed.txt")
}

func rendered(raw string) string {
	var out strings.Builder
	r := []rune(raw)
	for i := 0; i < len(r); i++ {
		c := r[i]
		next := rune(0)
		if i+1 < len(r) {
			next = r[i+1]
		}
		switch {
		case c == 0x1b && next == ']':
			for i++; i < len(r) && r[i] != 0x7; i++ {
			}
		case c == 0x1b && next == '[':
			for i += 2; i < len(r) && !(r[i] >= '@' && r[i] <= '~'); i++ {
			}
		case c == '\r':
		default:
			out.WriteRune(c)
		}
	}
	return out.String()
}

func str(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

func TestTheRealScreensGiveTheURLAndThePrompt(t *testing.T) {
	for name, screen := range map[string]string{
		"unwrapped": unwrapped(t), "wrapped": wrapped(t),
		"mac_builder": rendered(fixture(t, fixtures+"claude-2.1.289-auth-login-mac_builder.ansi")),
	} {
		s := ParseScreen(screen)
		if str(s.URL) != loginURL || !s.AwaitingCode || s.Failure != nil {
			t.Errorf("%s: %+v url=%s", name, s, str(s.URL))
		}
	}
}

func TestTheWrappedScreenReallyIsWrappedMidWord(t *testing.T) {
	n := 0
	for _, l := range strings.Split(wrapped(t), "\n") {
		if strings.Contains(l, "oauth") || strings.HasPrefix(l, "callback") || strings.HasPrefix(l, "p_servers") {
			n++
		}
		if strings.Contains(l, loginURL) {
			t.Fatal("the wrapped fixture holds the url on one line")
		}
	}
	if n < 3 {
		t.Fatalf("only %d wrapped url rows", n)
	}
}

func TestAfterAFailedCodeTheCLIIsNoLongerWaiting(t *testing.T) {
	s := ParseScreen(failed(t))
	if s.AwaitingCode || str(s.Failure) != "Login failed: Request failed with status code 400" || str(s.URL) != loginURL {
		t.Fatalf("%+v failure=%s", s, str(s.Failure))
	}
}

func TestThePromptMustBeTheLastNonEmptyLine(t *testing.T) {
	u := unwrapped(t)
	if !ParseScreen(u + "\n\n  \n").AwaitingCode {
		t.Fatal("trailing blank lines keep the prompt last")
	}
	for _, tail := range []string{" 123abc", "\nuser@host:~$", "\nsomething else"} {
		if ParseScreen(strings.TrimRight(u, " \t\r\n") + tail).AwaitingCode {
			t.Errorf("%q", tail)
		}
	}
	if ParseScreen("user@host:~$ claude auth login\n").AwaitingCode || ParseScreen("").URL != nil {
		t.Fatal("no prompt yet")
	}
}

func TestOnlyClaudeLoginURLsAreHandedToThePage(t *testing.T) {
	if !IsLoginURL(loginURL) || !IsLoginURL("https://platform.claude.com/oauth/authorize?a=b") || !IsLoginURL("https://claude.ai/oauth/authorize?a=b") {
		t.Fatal("claude login urls pass")
	}
	for _, bad := range []string{
		"http://claude.com/cai/oauth/authorize?x=1",
		"https://evil.example/cai/oauth/authorize?x=1",
		"https://claude.com.evil.example/oauth/authorize",
		"https://evilclaude.com/oauth/authorize",
		"https://claude.com@evil.example/oauth/authorize",
		"https://claude.com:8443/oauth/authorize",
		"https://claude.com/cai/other?x=1",
		"https://claude.com/oauth/authorize?x=\"<script>",
		"javascript:alert(1)",
		"https://claude.com/oauth/authorize?" + strings.Repeat("a", maxURLLen),
		"",
	} {
		if IsLoginURL(bad) {
			t.Errorf("%s", bad)
		}
	}
	if ParseScreen(strings.ReplaceAll(unwrapped(t), "https://claude.com/", "https://evil.example/")).URL != nil {
		t.Fatal("a foreign url is never handed over")
	}
	trailing := "visit: https://claude.com/oauth/authorize?a=b and then\nTAIL\nPaste code here if prompted >"
	if got := str(ParseScreen(trailing).URL); got != "https://claude.com/oauth/authorize?a=b" {
		t.Fatal(got)
	}
}

func TestOnlyOAuthCodeCharactersAreTyped(t *testing.T) {
	for _, ok := range []string{"abc123", "AbC-def_ghi.jkl~mno", "code#state", "a/b+c=d%20e:f", strings.Repeat("a", MaxCodeLen)} {
		if !ValidCode(ok) {
			t.Errorf("%s", ok)
		}
	}
	for _, bad := range []string{"", "two words", "a;rm -rf /", "$(id)", "`id`", "a|b", "a&b", "x\ny", "x\ty", "a'b", "a\"b", "é", strings.Repeat("a", MaxCodeLen+1)} {
		if ValidCode(bad) {
			t.Errorf("%q", bad)
		}
	}
}

const codexDevice = "WARNING: proceeding, even though we could not create PATH aliases: Refusing to create helper binaries under temporary dir \"/tmp\"\n" +
	"\nWelcome to Codex [v0.166.0]\nOpenAI's command-line coding agent\n\n" +
	"Follow these steps to sign in with ChatGPT using device code authorization:\n\n" +
	"1. Open this link in your browser and sign in to your account\n   https://auth.openai.com/codex/device\n\n" +
	"2. Enter this one-time code (expires in 15 minutes)\n   AB7K-QX29\n\n" +
	"Continue only if you started this login in Codex. If a website or another person gave you this code, cancel.\n"

func TestCodexDeviceScreenGivesTheFixedURLAndTheOneTimeCode(t *testing.T) {
	s := ParseDeviceScreen(codexDevice)
	if str(s.URL) != "https://auth.openai.com/codex/device" || str(s.DeviceCode) != "AB7K-QX29" || s.AwaitingCode || s.Failure != nil {
		t.Fatalf("%+v", s)
	}
}

func TestADeviceCodeIsOnlyTakenFromTheLineAfterThePrompt(t *testing.T) {
	if ParseDeviceScreen("   https://auth.openai.com/codex/device\n2. Enter this one-time code (expires in 15 minutes)\n").DeviceCode != nil {
		t.Fatal("no line after the prompt")
	}
	for _, bad := range []string{"   <b>AB7K-QX29</b>", "   AB7K QX29", "   AB7K_QX29", "   ABCDEFGHIJKLMNOPQRSTUVWXYZ"} {
		s := ParseDeviceScreen("https://auth.openai.com/codex/device\nenter this one-time code\n" + bad + "\n")
		if s.DeviceCode != nil || s.URL == nil {
			t.Errorf("%q: %+v", bad, s)
		}
	}
	if ParseDeviceScreen("https://evil.example/codex/device\none-time code\nAB7K-QX29").URL != nil {
		t.Fatal("only the fixed url")
	}
	if got := str(ParseDeviceScreen("One-Time Code\n\n  AB7K-QX29\none-time code\nZZZZ-9999").DeviceCode); got != "AB7K-QX29" {
		t.Fatalf("the first prompt line and the first non-empty line after it: %s", got)
	}
}

func TestAFailedDeviceLoginReportsTheCLILine(t *testing.T) {
	if got := str(ParseDeviceScreen("Login failed: device code expired\n").Failure); got != "Login failed: device code expired" {
		t.Fatal(got)
	}
}

func TestTheRealAgyScreensGiveMenuURLPromptAndFailure(t *testing.T) {
	if on, menu := AgyMenuCursor(agyMenu(t)); !on || !menu {
		t.Fatal("the cursor starts on Google OAuth")
	}
	if _, menu := AgyMenuCursor(agyURL(t)); menu {
		t.Fatal("the url screen is not the menu")
	}
	if on, menu := AgyMenuCursor("Select login method:\n  1. Google OAuth\n> 2. API key\n"); on || !menu {
		t.Fatal("a menu with the cursor elsewhere")
	}
	if m := ParseAgyScreen(agyMenu(t)); m.URL != nil || m.AwaitingCode || m.Failure != nil {
		t.Fatalf("%+v", m)
	}
	s := ParseAgyScreen(agyURL(t))
	if str(s.URL) != agyFullURL || !s.AwaitingCode || s.Failure != nil {
		t.Fatalf("%+v url=%s", s, str(s.URL))
	}
	f := ParseAgyScreen(agyFailed(t))
	if f.AwaitingCode || str(f.Failure) != `Got an error: token exchange failed: oauth2: "invalid_grant" "Malformed auth code."` {
		t.Fatalf("%+v %s", f, str(f.Failure))
	}
	if ParseAgyScreen(agyURL(t)+"\n"+agyFailed(t)).AwaitingCode || ParseAgyScreen("user@host:~$ agy\n").AwaitingCode {
		t.Fatal("a failure after the prompt, or no prompt, is not awaiting a code")
	}
}

func TestOnlyGoogleAccountsURLsAreHandedToThePageForAgy(t *testing.T) {
	if !IsAgyLoginURL(agyFullURL) {
		t.Fatal("the real url passes")
	}
	for _, bad := range []string{
		"http://accounts.google.com/o/oauth2/auth?a=b",
		"https://accounts.google.com.evil.example/o/oauth2/auth?a=b",
		"https://evilaccounts.google.com/o/oauth2/auth?a=b",
		"https://accounts.google.com@evil.example/o/oauth2/auth?a=b",
		"https://accounts.google.com:8443/o/oauth2/auth?a=b",
		"https://www.google.com/o/oauth2/auth?a=b",
		"https://accounts.google.com/other?a=b",
		"https://accounts.google.com/o/oauth2/auth?x=\"<script>",
		"",
	} {
		if IsAgyLoginURL(bad) {
			t.Errorf("%s", bad)
		}
	}
	if ParseAgyScreen(strings.ReplaceAll(agyURL(t), "https://accounts.google.com/", "https://evil.example/")).URL != nil {
		t.Fatal("a foreign url is never handed over")
	}
}

type fakeShells struct {
	mu      sync.Mutex
	screens map[string]string
	live    map[string]string
	typed   []string
	keys    [][]string
	order   []string
	readErr error
}

func (s *fakeShells) Read(_ context.Context, _, paneID, source string, lines uint32, ansi bool) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readErr != nil {
		return nil, s.readErr
	}
	if source != "recent_unwrapped" || lines != ReadLines || ansi {
		return nil, errors.New("unexpected read arguments")
	}
	if _, ok := s.live[paneID]; !ok {
		return nil, notFound("shell")
	}
	return map[string]any{"text": s.screens[paneID]}, nil
}

func (s *fakeShells) SendText(_ context.Context, _, _, text string, enter bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if enter {
		return errors.New("enter must be sent separately")
	}
	s.typed = append(s.typed, text)
	s.order = append(s.order, "pane.send_text")
	return nil
}

func (s *fakeShells) SendKeys(_ context.Context, _, _ string, keys []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keys = append(s.keys, keys)
	s.order = append(s.order, "pane.send_keys")
	return nil
}

func (s *fakeShells) IsLive(_, paneID, createdAt string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	got, ok := s.live[paneID]
	return ok && got == createdAt
}

func (s *fakeShells) setScreen(paneID, text string) {
	s.mu.Lock()
	s.screens[paneID] = text
	s.mu.Unlock()
}

type fakeHosts struct{}

func (fakeHosts) Fence(_ context.Context, host string) (ports.HostFence, ports.SessionID, bool) {
	return ports.HostFence{HostID: host, Generation: 1}, "agents-manager", host != "nowhere"
}

type fakeHerdr struct {
	mu    sync.Mutex
	procs map[string]string
	raw   map[string][]ports.HerdrProcessInfo
	err   error
}

func (h *fakeHerdr) PaneProcessInfo(_ context.Context, _ ports.HostFence, _ ports.SessionID, paneID string) ([]ports.HerdrProcessInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.err != nil {
		return nil, h.err
	}
	if raw, ok := h.raw[paneID]; ok {
		return raw, nil
	}
	shell := int64(41102)
	return []ports.HerdrProcessInfo{{PID: &shell, Argv: strings.Fields(h.procs[paneID])}}, nil
}

func (h *fakeHerdr) set(paneID, command string) {
	h.mu.Lock()
	h.procs[paneID] = command
	h.mu.Unlock()
}

type fakeOutcome struct {
	mu   sync.Mutex
	done []string
}

func (o *fakeOutcome) LoginFinished(_ context.Context, host, identity string) {
	o.mu.Lock()
	o.done = append(o.done, host+"/"+identity)
	o.mu.Unlock()
}

type fx struct {
	t       *testing.T
	ctx     context.Context
	a       *Assist
	shells  *fakeShells
	herdr   *fakeHerdr
	outcome *fakeOutcome
	now     time.Time
	sleeps  int
	onSleep func(n int)
	pane    string
}

const pane = "w1:p1"

func newFx(t *testing.T) *fx {
	t.Helper()
	f := &fx{
		t: t, ctx: context.Background(), now: time.Unix(1_800_000_000, 0), pane: pane,
		shells: &fakeShells{screens: map[string]string{}, live: map[string]string{}},
		herdr:  &fakeHerdr{procs: map[string]string{}}, outcome: &fakeOutcome{},
	}
	a, err := New(Deps{
		Shells: f.shells, Hosts: fakeHosts{}, Herdr: f.herdr, Outcome: f.outcome,
		Now: func() time.Time { return f.now },
		Sleep: func(_ context.Context, d time.Duration) bool {
			f.sleeps++
			f.now = f.now.Add(d)
			if f.onSleep != nil {
				f.onSleep(f.sleeps)
			}
			return true
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	f.a = a
	return f
}

func (f *fx) openShell(paneID string) string {
	created := "created-" + paneID
	f.shells.mu.Lock()
	f.shells.live[paneID] = created
	f.shells.mu.Unlock()
	return created
}

func (f *fx) closeShell(paneID string) {
	f.shells.mu.Lock()
	delete(f.shells.live, paneID)
	f.shells.mu.Unlock()
	f.a.Forget("local", paneID)
}

func (f *fx) reserve(identity string) *Reservation {
	f.t.Helper()
	r, err := f.a.Reserve("local", identity)
	if err != nil {
		f.t.Fatal(err)
	}
	return r
}

func loginPane(t *testing.T, kind, identity, cli, screen string) *fx {
	f := newFx(t)
	f.reserve(identity).Register(pane, f.openShell(pane), kind)
	f.shells.setScreen(pane, screen)
	f.herdr.set(pane, cli)
	return f
}

func claudePane(t *testing.T, screen string) *fx {
	return loginPane(t, "claude", "cc9", "claude auth login", screen)
}

func agyPane(t *testing.T, screen string) *fx {
	return loginPane(t, "agy", "ag9", "agy", screen)
}

func conflict(t *testing.T, err error) map[string]any {
	t.Helper()
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict {
		t.Fatalf("expected a 409, got %v", err)
	}
	return lc.Body
}

func is(err error, kind ports.LcErrorKind) bool {
	var lc *ports.LcError
	return errors.As(err, &lc) && lc.Kind == kind
}

func (f *fx) quiet() bool { return len(f.shells.typed) == 0 && len(f.shells.keys) == 0 }

func TestTheStatusGivesTheURLTheIdentityAndWhetherACodeIsWanted(t *testing.T) {
	f := claudePane(t, unwrapped(t))
	v, err := f.a.Status(f.ctx, "local", pane)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"host": "local", "pane_id": pane, "identity": "cc9", "kind": "claude", "flow": "code", "url": loginURL,
		"device_code": nil, "awaiting_code": true, "code_sent": false, "failure": nil,
	}
	if !reflect.DeepEqual(v, want) {
		t.Fatalf("status: %v", v)
	}
	f.shells.setScreen(pane, "user@host:~$ claude auth login\n")
	v, _ = f.a.Status(f.ctx, "local", pane)
	if v["url"] != nil || v["awaiting_code"] != false {
		t.Fatalf("status: %v", v)
	}
	d := loginPane(t, "codex", "co1", "codex login", codexDevice)
	v, _ = d.a.Status(d.ctx, "local", pane)
	if v["flow"] != "device" || v["device_code"] != "AB7K-QX29" || v["url"] != CodexDeviceURL {
		t.Fatalf("device status: %v", v)
	}
	if conflict(t, second(d.a.SubmitCode(d.ctx, "local", pane, "abc")))["reason"] != "login_code_not_used" || !d.quiet() {
		t.Fatal("a device-code login takes no pasted code")
	}
}

func second(_ map[string]any, err error) error { return err }

func TestOnlyRegisteredLoginPanesAreServed(t *testing.T) {
	f := newFx(t)
	f.openShell("plain")
	f.shells.setScreen("plain", unwrapped(t))
	if _, err := f.a.Status(f.ctx, "local", "plain"); !is(err, ports.LcNotFound) {
		t.Fatalf("an unregistered pane: %v", err)
	}
	if _, err := f.a.SubmitCode(f.ctx, "local", "plain", "abc"); !is(err, ports.LcNotFound) || !f.quiet() {
		t.Fatalf("an unregistered pane: %v", err)
	}
	f.reserve("cc9").Register("plain", "some-other-shell", "claude")
	if _, err := f.a.Status(f.ctx, "local", "plain"); !is(err, ports.LcNotFound) {
		t.Fatalf("a reused pane id: %v", err)
	}
	if f.a.IsRegistered("local", "plain") {
		t.Fatal("a mismatch is forgotten on the spot")
	}
	g := claudePane(t, unwrapped(t))
	if !g.a.IsRegistered("local", pane) {
		t.Fatal("registered")
	}
	g.closeShell(pane)
	if g.a.IsRegistered("local", pane) {
		t.Fatal("closing the shell forgets the login pane")
	}
	if _, err := g.a.Status(g.ctx, "local", pane); !is(err, ports.LcNotFound) {
		t.Fatal(err)
	}
	old := claudePane(t, unwrapped(t))
	old.now = old.now.Add(MaxAge)
	if old.a.IsRegistered("local", pane) {
		t.Fatal("an entry older than the pane lifetime no longer counts")
	}
	if _, err := old.a.Status(old.ctx, "local", pane); !is(err, ports.LcNotFound) {
		t.Fatal(err)
	}
}

func TestASecondLivePaneForTheSameHostIdentityIsRejected(t *testing.T) {
	f := newFx(t)
	f.reserve("cc9").Register("first", f.openShell("first"), "claude")
	f.openShell("second")
	_, err := f.a.Reserve("local", "cc9")
	if conflict(t, err)["reason"] != "identity_login_in_progress" {
		t.Fatal(err)
	}
	if !f.a.IsRegistered("local", "first") || f.a.IsRegistered("local", "second") {
		t.Fatal("one identity on one host has one live code entry pane")
	}
}

func TestIdentityLoginReservationsSerializeOpenAndReleaseWhenClosed(t *testing.T) {
	f := newFx(t)
	first := f.reserve("cc9")
	if _, err := f.a.Reserve("local", "cc9"); conflict(t, err)["reason"] != "identity_login_in_progress" {
		t.Fatal(err)
	}
	first.Release()
	first.Release()
	second := f.reserve("cc9")
	second.Register("w1:p1", "shell-1", "claude")
	second.Release()
	if _, err := f.a.Reserve("local", "cc9"); conflict(t, err)["reason"] != "identity_login_in_progress" {
		t.Fatal("an active login pane keeps the identity reserved")
	}
	other, err := f.a.Reserve("remote", "cc9")
	if err != nil {
		t.Fatal("another host is a different key")
	}
	other.Release()
	f.a.Forget("local", "w1:p1")
	if _, err := f.a.Reserve("local", "cc9"); err != nil {
		t.Fatal("closing a pane releases the identity")
	}
}

func TestForgettingAHostDropsItsPanesAndReservations(t *testing.T) {
	f := newFx(t)
	f.reserve("cc1")
	f.reserve("cc2").Register("w1:p1", "s", "claude")
	far, _ := f.a.Reserve("far", "cc1")
	far.Register("w9:p9", "s", "claude")
	f.a.ForgetHost("local")
	if _, err := f.a.Reserve("local", "cc1"); err != nil {
		t.Fatal("the opening reservation is gone")
	}
	if f.a.IsRegistered("local", "w1:p1") || !f.a.IsRegistered("far", "w9:p9") {
		t.Fatal("only that host's panes are dropped")
	}
}

func TestTheConflictNamesTheExistingLoginPaneSoThePageCanReopenIt(t *testing.T) {
	f := newFx(t)
	first := f.reserve("cc9")
	_, err := f.a.Reserve("local", "cc9")
	body := conflict(t, err)
	if _, has := body["pane_id"]; has || body["reason"] != "identity_login_in_progress" {
		t.Fatalf("no pane is registered yet: %v", body)
	}
	first.Register(pane, f.openShell(pane), "claude")
	_, err = f.a.Reserve("local", "cc9")
	body = conflict(t, err)
	if body["pane_id"] != pane || body["host"] != "local" || body["kind"] != "claude" || body["identity"] != "cc9" || body["message"] != msgInProgress {
		t.Fatalf("%v", body)
	}
	f.a.PruneDead("local", "cc9")
	if !f.a.IsRegistered("local", pane) {
		t.Fatal("a live pane survives pruning")
	}
	if _, err := f.a.Reserve("local", "cc9"); err == nil {
		t.Fatal("and still blocks")
	}
}

func TestADeadLoginPaneDoesNotBlockANewLogin(t *testing.T) {
	f := newFx(t)
	f.reserve("cc9").Register("w1:p1", "shell-gone", "claude")
	if _, err := f.a.Reserve("local", "cc9"); err == nil {
		t.Fatal("reserve itself does not ask the shell registry")
	}
	f.a.PruneDead("local", "cc9")
	if f.a.IsRegistered("local", "w1:p1") {
		t.Fatal("a dead pane is forgotten")
	}
	f.reserve("cc9").Release()
	f.openShell("plain")
	f.reserve("cc8").Register("plain", "some-other-shell", "claude")
	f.a.PruneDead("local", "cc8")
	f.reserve("cc8").Release()
	f.reserve("cc7").Register("w2:p2", "shell-gone", "claude")
	f.a.PruneDead("local", "cc6")
	if !f.a.IsRegistered("local", "w2:p2") {
		t.Fatal("pruning one identity leaves another alone")
	}
}

func TestACodeSentOnceCannotBeSubmittedAgainWhileThePromptIsStillVisible(t *testing.T) {
	f := claudePane(t, unwrapped(t))
	f.a.panes[key{"local", pane}].codeSent = true
	_, err := f.a.SubmitCode(f.ctx, "local", pane, "second-code")
	if body := conflict(t, err); body["reason"] != "code_already_sent" || body["sent"] != false || body["message"] != msgAlreadySent {
		t.Fatalf("%v", body)
	}
	if !f.quiet() {
		t.Fatal("one pane gets one code submission")
	}
}

func TestACodeIsTypedOnlyWhileThePromptIsTheLastLine(t *testing.T) {
	f := claudePane(t, unwrapped(t))
	f.onSleep = func(n int) {
		if n == 1 {
			f.shells.setScreen(pane, failed(t))
		}
	}
	out, err := f.a.SubmitCode(f.ctx, "local", pane, "  fake-code#state123  ")
	if err != nil {
		t.Fatal(err)
	}
	if out["sent"] != true || out["outcome"] != "failed" || out["message"] != "Login failed: Request failed with status code 400" {
		t.Fatalf("%v", out)
	}
	if !reflect.DeepEqual(f.shells.typed, []string{"fake-code#state123"}) || !reflect.DeepEqual(f.shells.keys, [][]string{{"enter"}}) {
		t.Fatalf("typed %v keys %v", f.shells.typed, f.shells.keys)
	}
	if !reflect.DeepEqual(f.shells.order, []string{"pane.send_text", "pane.send_keys"}) {
		t.Fatalf("the code is typed, rechecked, then entered: %v", f.shells.order)
	}
	if v, _ := f.a.Status(f.ctx, "local", pane); v["code_sent"] != true {
		t.Fatalf("%v", v)
	}
	if len(f.outcome.done) != 0 {
		t.Fatal("a failed login keeps the login prompt")
	}
}

func TestACodeIsRefusedWhenTheScreenIsNotWaitingForOne(t *testing.T) {
	u := strings.TrimRight(unwrapped(t), " \t\r\n")
	for why, c := range map[string][2]string{
		"the cli already failed": {failed(t), whyPromptMoved},
		"no prompt yet":          {"user@host:~$ claude auth login\nOpening browser to sign in…\n", whyNoPrompt},
		"text after the prompt":  {u + " typed", whyPromptMoved},
		"back at the shell":      {u + "\nuser@host:~$ ", whyPromptMoved},
	} {
		f := claudePane(t, c[0])
		_, err := f.a.SubmitCode(f.ctx, "local", pane, "abc123")
		body := conflict(t, err)
		if body["reason"] != "not_awaiting_code" || body["sent"] != false || body["retryable"] != true || !f.quiet() {
			t.Errorf("%s: %v", why, body)
		}
		if want := "登入終端現在不在等 code（" + c[1] + "），一個字都沒送；到「終端」看一下或重新按登入"; body["message"] != want {
			t.Errorf("%s: %v", why, body["message"])
		}
	}
}

func TestACodeIsNotTypedWhenClaudeIsNoLongerTheForegroundProcess(t *testing.T) {
	f := claudePane(t, unwrapped(t))
	f.herdr.set(pane, "-zsh")
	_, err := f.a.SubmitCode(f.ctx, "local", pane, "abc123")
	if body := conflict(t, err); body["reason"] != "not_awaiting_code" || !f.quiet() {
		t.Fatalf("%v", body)
	}
	g := claudePane(t, unwrapped(t))
	g.herdr.err = errors.New("herdr is away")
	if _, err := g.a.SubmitCode(g.ctx, "local", pane, "abc123"); conflict(t, err)["reason"] != "not_awaiting_code" || !g.quiet() {
		t.Fatal("an unreadable foreground counts as no cli")
	}
	h := claudePane(t, unwrapped(t))
	h.herdr.set(pane, "/usr/local/bin/claude auth login")
	if _, err := h.a.SubmitCode(h.ctx, "local", pane, "abc123"); err != nil || len(h.shells.typed) != 1 {
		t.Fatalf("a full path to the cli still matches by file name: %v", err)
	}
}

func TestALoginThatExitsAfterTheCodeIsTypedGetsNoEnter(t *testing.T) {
	f := claudePane(t, unwrapped(t))
	f.a.deps.afterTyped = func(string) { f.herdr.set(pane, "-zsh") }
	_, err := f.a.SubmitCode(f.ctx, "local", pane, "abc123")
	body := conflict(t, err)
	if body["reason"] != "not_awaiting_code" || body["sent"] != false {
		t.Fatalf("%v", body)
	}
	if !reflect.DeepEqual(f.shells.keys, [][]string{{"ctrl+u"}}) || len(f.shells.typed) != 1 {
		t.Fatalf("no enter, the typed code is cleared: %v %v", f.shells.keys, f.shells.typed)
	}
	if v, _ := f.a.Status(f.ctx, "local", pane); v["code_sent"] != true {
		t.Fatal("the code reached the pane, so it cannot be sent again")
	}
}

func TestAMalformedCodeIsA400BeforeAnythingIsRead(t *testing.T) {
	f := claudePane(t, unwrapped(t))
	f.shells.readErr = errors.New("must not be read")
	for _, bad := range []string{"", "   ", "a b", "x;y", "$(id)"} {
		if _, err := f.a.SubmitCode(f.ctx, "local", pane, bad); !is(err, ports.LcBad) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if !f.quiet() {
		t.Fatal("nothing is typed")
	}
}

func TestAFinishedLoginClearsTheLoginPromptButAFailedOneKeepsIt(t *testing.T) {
	for after, cleared := range map[string]bool{"user@host:~$ \n": true, failed(t): false} {
		f := claudePane(t, unwrapped(t))
		f.onSleep = func(n int) {
			if n == 1 {
				f.shells.setScreen(pane, after)
			}
		}
		out, err := f.a.SubmitCode(f.ctx, "local", pane, "fake-code#1")
		if err != nil {
			t.Fatal(err)
		}
		want := "failed"
		if cleared {
			want = "finished"
		}
		if out["outcome"] != want || (len(f.outcome.done) == 1) != cleared {
			t.Errorf("%v done=%v", out, f.outcome.done)
		}
		if cleared && (f.outcome.done[0] != "local/cc9" || out["message"] != nil) {
			t.Errorf("%v %v", out, f.outcome.done)
		}
	}
}

func TestTheOutcomeWaitEndsPendingAfterEightSecondsOrFinishedWhenThePaneIsGone(t *testing.T) {
	f := claudePane(t, unwrapped(t))
	out, err := f.a.SubmitCode(f.ctx, "local", pane, "abc123")
	if err != nil || out["outcome"] != "pending" || out["message"] != nil || out["sent"] != true {
		t.Fatalf("%v %v", out, err)
	}
	if want := int(OutcomeWait / OutcomePoll); f.sleeps != want {
		t.Fatalf("polled %d times, want %d", f.sleeps, want)
	}
	g := claudePane(t, unwrapped(t))
	g.onSleep = func(int) { g.closeShell(pane) }
	out, err = g.a.SubmitCode(g.ctx, "local", pane, "abc123")
	if err != nil || out["outcome"] != "finished" || len(g.outcome.done) != 1 {
		t.Fatalf("a pane that is gone counts as finished: %v %v", out, err)
	}
	h := claudePane(t, unwrapped(t))
	ctx, cancel := context.WithCancel(h.ctx)
	h.a.deps.Sleep = func(context.Context, time.Duration) bool { cancel(); return false }
	if _, err := h.a.SubmitCode(ctx, "local", pane, "abc123"); !is(err, ports.LcUpstream) {
		t.Fatalf("a caller that left stops the wait: %v", err)
	}
}

func TestAnAgyLoginPaneIsRegisteredAndServesURLAndCode(t *testing.T) {
	f := agyPane(t, agyURL(t))
	if !f.a.IsRegistered("local", pane) {
		t.Fatal("registered")
	}
	v, err := f.a.Status(f.ctx, "local", pane)
	if err != nil || v["kind"] != "agy" || v["flow"] != "code" || v["identity"] != "ag9" || v["url"] != agyFullURL || v["awaiting_code"] != true {
		t.Fatalf("%v %v", v, err)
	}
	out, err := f.a.SubmitCode(f.ctx, "local", pane, "4/0AXgood-code")
	if err != nil || out["sent"] != true || len(f.shells.typed) != 1 {
		t.Fatalf("%v %v", out, err)
	}
	if _, err := f.a.SubmitCode(f.ctx, "local", pane, "4/0AXgood-code"); conflict(t, err)["reason"] != "code_already_sent" {
		t.Fatal(err)
	}
}

func TestAgyWithoutThePromptGetsNoCode(t *testing.T) {
	f := agyPane(t, agyMenu(t))
	if _, err := f.a.SubmitCode(f.ctx, "local", pane, "4/0AXgood-code"); conflict(t, err)["reason"] != "not_awaiting_code" || len(f.shells.typed) != 0 {
		t.Fatal(err)
	}
}

func TestTheAgyAssistPicksGoogleOnlyOnTheMenuAndQuitsOnlyAfterAConfirmedLogin(t *testing.T) {
	f := agyPane(t, agyMenu(t))
	f.a.AgyAssistTick(f.ctx, "local", pane, false)
	if !reflect.DeepEqual(f.shells.keys, [][]string{{"enter"}}) {
		t.Fatalf("%v", f.shells.keys)
	}
	f.shells.setScreen(pane, agyURL(t))
	f.a.AgyAssistTick(f.ctx, "local", pane, false)
	f.a.AgyAssistTick(f.ctx, "local", pane, true)
	if len(f.shells.keys) != 1 {
		t.Fatal("the url screen gets no keys, not even after a confirmed login")
	}
	f.shells.setScreen(pane, agyFailed(t))
	f.a.AgyAssistTick(f.ctx, "local", pane, true)
	if len(f.shells.typed) != 0 {
		t.Fatal("the error page gets no /quit")
	}
	f.shells.setScreen(pane, "\n Antigravity CLI ready\n\n > \n")
	f.a.AgyAssistTick(f.ctx, "local", pane, false)
	if len(f.shells.typed) != 0 {
		t.Fatal("no /quit before the login is confirmed")
	}
	f.a.AgyAssistTick(f.ctx, "local", pane, true)
	f.a.AgyAssistTick(f.ctx, "local", pane, true)
	if !reflect.DeepEqual(f.shells.typed, []string{"/quit"}) || !reflect.DeepEqual(f.shells.keys[len(f.shells.keys)-1], []string{"enter"}) {
		t.Fatalf("/quit is sent once: %v %v", f.shells.typed, f.shells.keys)
	}
}

func TestTheAgyMenuIsPickedAtMostThreeTimesAndOnlyOnAgyPanes(t *testing.T) {
	f := agyPane(t, "Select login method:\n  1. Google OAuth\n> 2. API key\n")
	for i := 0; i < 5; i++ {
		f.a.AgyAssistTick(f.ctx, "local", pane, false)
	}
	if len(f.shells.keys) != AgyMaxMenuPicks || !reflect.DeepEqual(f.shells.keys[0], []string{"up", "enter"}) {
		t.Fatalf("%v", f.shells.keys)
	}
	c := claudePane(t, agyMenu(t))
	c.a.AgyAssistTick(c.ctx, "local", pane, false)
	if !c.quiet() {
		t.Fatal("a claude login pane is never driven by the agy assist")
	}
	g := agyPane(t, "\n Antigravity CLI ready\n\n > \n")
	g.herdr.set(pane, "-zsh")
	g.a.AgyAssistTick(g.ctx, "local", pane, true)
	if !g.quiet() {
		t.Fatal("no /quit when agy is not the foreground process")
	}
}

func TestLoginAssistMatchesTheRustSourcesVerbatim(t *testing.T) {
	collapse := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	base := collapse(fixture(t, "../../../../crates/am-base/src/login_assist.rs"))
	runner := collapse(fixture(t, "../../../../daemon/src/runners/login_assist.rs"))
	for _, s := range []string{
		`pub const PROMPT: &str = "` + Prompt + `";`,
		`pub const OUTCOME_WAIT: Duration = Duration::from_secs(8);`,
		`pub const OUTCOME_POLL: Duration = Duration::from_millis(500);`,
		`pub const MAX_AGE: Duration = Duration::from_secs(20 * 60);`,
		`pub const MAX_CODE_LEN: usize = 1024;`,
		`const MAX_URL_LEN: usize = 4096;`,
		`pub const READ_LINES: u32 = 80;`,
		`"` + urlPunctuation + `"`,
		`"` + codePunctuation + `"`,
		`["claude.com", "claude.ai", "anthropic.com"]`,
		`pub const CODEX_DEVICE_URL: &str = "` + CodexDeviceURL + `";`,
		`pub const AGY_CODE_PROMPT: &str = "` + AgyCodePrompt + `";`,
		`pub const AGY_MENU_TITLE: &str = "` + AgyMenuTitle + `";`,
		`pub const AGY_MENU_GOOGLE: &str = "` + AgyMenuGoogle + `";`,
		`const AGY_FAILURE_PREFIX: &str = "` + agyFailure + `";`,
		`const AGY_BACK_HINT: &str = "` + agyBackHint + `";`,
		`pub const AGY_MAX_MENU_PICKS: u8 = 3;`,
		`(4..=24).contains(&code.len())`,
		`l.find("` + loginFailed + `")`,
		`.chars().take(200)`,
		`"` + msgAlreadySent + `"`,
	} {
		if !strings.Contains(base, collapse(s)) {
			t.Errorf("am-base login_assist.rs drifted: %s", s)
		}
	}
	for _, s := range []string{
		`"` + msgInProgress + `"`,
		`"` + msgBadCode + `"`,
		`"` + msgDeviceFlow + `"`,
		`"登入終端現在不在等 code（{why}），一個字都沒送；到「終端」看一下或重新按登入"`,
		`"` + whyPromptMoved + `"`,
		`"` + whyNoPrompt + `"`,
		`"{} 已經不在這個終端裡跑了"`,
		`"送出前 {} 已經結束；code 沒有送出，請重新登入"`,
		`"` + readSource + `", READ_LINES`,
		`json!({"sent": true, "outcome": "finished", "message": Value::Null})`,
		`json!({"sent": true, "outcome": "pending", "message": Value::Null})`,
		`json!({"sent": true, "outcome": "failed", "message": s.failure})`,
		`&["up", "enter"]`,
		`"/quit"`,
		`"ctrl+u"`,
	} {
		if !strings.Contains(runner, collapse(s)) {
			t.Errorf("runners/login_assist.rs drifted: %s", s)
		}
	}
}

func TestForegroundPIDsMatchArgvOrArgv0ByFileNameAndKeepAMissingPIDLikeRust(t *testing.T) {
	f := newFx(t)
	argv0 := "/opt/bin/claude"
	seven := int64(7)
	f.herdr.raw = map[string][]ports.HerdrProcessInfo{
		"p": {
			{Argv: []string{"-zsh"}, PID: new(int64)},
			{Argv: []string{"node", "/usr/lib/claude"}, PID: &seven},
			{Argv0: &argv0},
			{Argv: []string{"claude-helper"}},
		},
	}
	got, err := f.a.foregroundPIDs(f.ctx, "local", "p", "claude")
	if err != nil || len(got) != 2 || got[0] != (pid{v: 7, ok: true}) || got[1] != (pid{}) {
		t.Fatalf("got %+v %v", got, err)
	}
	if !f.a.stillThere(f.ctx, "local", "p", "claude", []pid{{}}) {
		t.Fatal("a pid-less process still matches a pid-less one, as Option<i64> equality does")
	}
	if f.a.stillThere(f.ctx, "local", "p", "claude", []pid{{v: 8, ok: true}}) {
		t.Fatal("another pid is not the same process")
	}
}
