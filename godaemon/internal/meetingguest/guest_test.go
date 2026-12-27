//go:build unix

package meetingguest

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

const nasty = "!touch /tmp/ran\n/clear\n@/etc/passwd It's \"fine\" $(touch ran) `touch ran`\x1b[201~\x03"

func startGuest(t *testing.T, h *fakeHost, s *Service) *Guest {
	t.Helper()
	g, err := s.Start(context.Background(), Params{Host: "mac", Briefing: "Project Tessaro.", ConfigDir: h.config})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { g.Close() })
	return g
}

func args(raw string) []string { return strings.Split(strings.TrimSuffix(raw, "\x00"), "\x00") }

func envKeys(raw string) []string {
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		if k, _, _ := strings.Cut(line, "="); !slices.Contains([]string{"PWD", "OLDPWD", "SHLVL", "_", "__CF_USER_TEXT_ENCODING"}, k) {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

func TestTheGuestStartsWithExactlyTheTestedRestrictions(t *testing.T) {
	for _, own := range []bool{false, true} {
		h := newFakeHost(t)
		want := []string{"HOME", "LANG", "LOGNAME", "PATH", "SHELL", "TERM", "TMPDIR", "USER"}
		if own {
			h.config = filepath.Join(h.home, "own login")
			want = append([]string{"CLAUDE_CONFIG_DIR"}, want...)
		}
		s := newService(t, h)
		g, err := s.Start(context.Background(), Params{Host: "mac", Briefing: nasty, ConfigDir: h.config})
		if err != nil {
			t.Fatal(err)
		}
		defer g.Close()
		got := args(h.get("guest.args"))
		message := h.get("guest.in")
		if want := []string{
			"--model", "claude-opus-5-6", "--effort", "low", "--restricted", "--strict-mcp-config", "--no-chrome", "--permission-mode", "dontAsk", "--tools", "",
			"--session-id", g.RunID(), "--", repeatAll,
		}; !reflect.DeepEqual(got, want) {
			t.Errorf("flags %q", got)
		}
		if mode := strings.TrimSpace(h.get("guest.mode")); mode != "-rw-------" {
			t.Errorf("the briefing's file has the mode %s", mode)
		}
		if !strings.HasPrefix(message, "MEETING BRIEFING. ") || strings.ContainsAny(message, "@\x1b\x03") || !strings.Contains(message, "It's \"fine\" $(touch ran) `touch ran`") || strings.Contains(message, moreNotes) {
			t.Errorf("briefing %q", message)
		}
		if got := envKeys(h.get("guest.env")); !reflect.DeepEqual(got, want) {
			t.Errorf("environment %q", got)
		}
		if got := envKeys(h.get("oneoff.env")); !reflect.DeepEqual(got, want) {
			t.Errorf("environment of the one-off session %q", got)
		}
		if got := strings.TrimSpace(h.get("guest.cwd")); got != filepath.Join(h.home, ".config/agents-manager/meeting-guest/empty") {
			t.Errorf("folder %q", got)
		}
		if left, err := os.ReadDir(strings.TrimSpace(h.get("guest.cwd"))); err != nil || len(left) != 0 {
			t.Errorf("the guest's folder is not empty: %v %v", left, err)
		}
		for _, line := range h.said() {
			if !strings.HasPrefix(line, "exec /bin/sh '"+h.home) || !strings.HasSuffix(line, "/run.sh'") {
				t.Errorf("typed %q", line)
			}
		}
	}
}

func TestTheBriefingComesFromAToolLessForkThatLeavesNoSession(t *testing.T) {
	h := newFakeHost(t)
	s := newService(t, h)
	project := filepath.Join(h.base, "project")
	text, err := s.Briefing(context.Background(), Source{Host: "mac", Folder: project, Session: "parent", Model: "m1"})
	if err != nil || text != "The notes." {
		t.Fatal(text, err)
	}
	if got, want := args(h.get("oneoff.args")), []string{
		"--model", "m1", "--restricted", "--strict-mcp-config", "--no-chrome", "--permission-mode", "dontAsk", "--tools", "",
		"-p", "--verbose", "--output-format", "stream-json", "--no-session-persistence", "--resume", "parent", "--fork-session",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("flags %q", got)
	}
	if h.get("oneoff.in") != briefingPrompt || strings.TrimSpace(h.get("oneoff.cwd")) != project {
		t.Error("the prompt or the folder is wrong")
	}
	if left := h.left(); len(left) != 0 {
		t.Errorf("left behind: %q", left)
	}
	startGuest(t, h, s)
	if n := strings.Count(h.get("oneoff.runs"), "run"); n != 2 {
		t.Errorf("%d one-off runs for a briefing and one check of the model", n)
	}
}

func TestAnythingLessThanTheRestrictionsIsRefused(t *testing.T) {
	row := func(from, to string) string { return strings.Replace(goodAnswer, from, to, 1) }
	for name, c := range map[string]struct{ answer, code string }{
		"a tool":          {row(`"tools":[]`, `"tools":["Read"]`), CodeNotRestricted},
		"no tool list":    {row(`"tools":[],`, ``), CodeNotRestricted},
		"an MCP server":   {row(`"mcp_servers":[]`, `"mcp_servers":[{"name":"x"}]`), CodeNotRestricted},
		"no MCP list":     {row(`"mcp_servers":[],`, ``), CodeNotRestricted},
		"permission mode": {row(`dontAsk`, `bypassPermissions`), CodeNotRestricted},
		"old":             {row(`2.1.358`, `2.1.357`), CodeCLI},
		"no version":      {row(`2.1.358`, ``), CodeCLI},
		"other version":   {row(`2.1.358`, `2.1.400`), CodeCLI},
		"login":           {row(`The notes.`, `Not logged in · Please run /login`), CodeLogin},
		"failed":          {row(`"is_error":false`, `"is_error":true`), CodeStart},
		"no init":         {goodAnswer[strings.Index(goodAnswer, "\n"):], CodeStart},
		"cut":             {goodAnswer[:strings.Index(goodAnswer, "\n")+1], CodeStart},
	} {
		h := newFakeHost(t)
		h.put("answer", c.answer)
		s := newService(t, h)
		if _, err := s.Start(context.Background(), Params{Host: "mac", Briefing: "x"}); codeOf(err) != c.code {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := os.Stat(filepath.Join(h.base, "guest.args")); err == nil {
			t.Errorf("%s: a guest was started", name)
		}
		if left := h.left(); len(left) != 0 {
			t.Errorf("%s: left behind: %q", name, left)
		}
	}
	h := newFakeHost(t)
	h.put("unknown", "")
	if _, err := newService(t, h).Start(context.Background(), Params{Host: "mac", Briefing: "x"}); codeOf(err) != CodeCLI {
		t.Errorf("unknown flag: %v", err)
	}
}

func TestANewClaudeCodeVersionIsProvenAgain(t *testing.T) {
	h := newFakeHost(t)
	s := newService(t, h)
	startGuest(t, h, s).Close()
	h.put("version", "2.1.360 (Claude Code)\n")
	h.put("answer", strings.Replace(goodAnswer, "2.1.358", "2.1.360", 1))
	startGuest(t, h, s).Close()
	if n := strings.Count(h.get("oneoff.runs"), "run"); n != 2 {
		t.Errorf("proven %d times", n)
	}
	h.put("version", "2.1.361 (Claude Code)\n")
	h.put("answer", strings.NewReplacer("2.1.358", "2.1.361", `"tools":[]`, `"tools":["Bash"]`).Replace(goodAnswer))
	if _, err := s.Start(context.Background(), Params{Host: "mac", Briefing: "x"}); codeOf(err) != CodeNotRestricted {
		t.Errorf("a version that brings a tool: %v", err)
	}
}

func TestOnlyFixedTextAndKeysReachThePane(t *testing.T) {
	h := newFakeHost(t)
	g := startGuest(t, h, newService(t, h))
	ctx := context.Background()
	before := len(h.said())
	for _, text := range []string{"!", "! touch ran", "!" + callCommand, callCommand + "\n", "\n! ls", " ", "", "/clear", nasty, "hello", wishesPrompt + "!"} {
		if err := g.SendText(ctx, g.ID(), g.RunID(), text); !errors.Is(err, ErrNotFixed) {
			t.Errorf("text %q: %v", text, err)
		}
	}
	for _, keys := range [][]string{nil, {"!"}, {"Enter", "Enter"}, {"ctrl+x"}, {"ctrl+x", "h", "Enter"}, {"Tab"}, {"Right"}, {"ctrl+u", "Enter"}} {
		if err := g.SendKeys(ctx, g.ID(), g.RunID(), keys...); !errors.Is(err, ErrNotFixed) {
			t.Errorf("keys %q: %v", keys, err)
		}
	}
	for _, c := range []struct{ box, ghost string }{
		{"", ""}, {"", "! touch ran"}, {"", callCommand}, {"! touch ran", ""}, {"/voice", ""}, {callCommand + " x", ""}, {"!" + callCommand, ""},
	} {
		h.mu.Lock()
		h.box, h.ghost = c.box, c.ghost
		h.mu.Unlock()
		if err := g.SendKeys(ctx, g.ID(), g.RunID(), "Enter"); !errors.Is(err, ErrNotFixed) {
			t.Errorf("Enter with %+v: %v", c, err)
		}
	}
	if said := h.said()[before:]; len(said) != 0 {
		t.Errorf("reached the pane: %q", said)
	}
	h.mu.Lock()
	h.box, h.ghost = "", "! touch ran"
	h.mu.Unlock()
	if state, err := g.Composer(ctx, g.ID(), g.RunID()); state != "empty" || err != nil {
		t.Errorf("a suggestion is not a draft: %q %v", state, err)
	}
	for _, id := range [][2]string{{g.ID(), "other"}, {"other", g.RunID()}} {
		if err := g.SendText(ctx, id[0], id[1], callCommand); !errors.Is(err, voicecall.ErrOtherRun) {
			t.Errorf("another run: %v", err)
		}
	}
}

func TestTheFixedTextsAreHarmless(t *testing.T) {
	for _, text := range fixedTexts {
		if strings.ContainsAny(text, "\n\r\x1b@") || strings.HasPrefix(strings.TrimSpace(text), "!") || strings.HasPrefix(text, "/") && text != callCommand {
			t.Errorf("%q", text)
		}
	}
	for _, text := range []string{guestHead, briefingPrompt, probePrompt} {
		if strings.ContainsAny(text[:1], "!/@#") {
			t.Errorf("%q", text[:20])
		}
	}
}

type fakeDevice struct {
	h    *fakeHost
	done chan struct{}
}

func (d *fakeDevice) WriteMic([]byte) error { return nil }

func (d *fakeDevice) ReadSpeaker([]byte) error {
	<-d.done
	return errors.New("closed")
}

func (d *fakeDevice) InUse(context.Context) (bool, error) {
	d.h.mu.Lock()
	defer d.h.mu.Unlock()
	return d.h.call, nil
}

func (d *fakeDevice) Done() <-chan struct{} { return d.done }

func (d *fakeDevice) Close() { close(d.done) }

type fakeAudio struct {
	h     *fakeHost
	owner voicecall.Owner
	pid   int
}

func (a *fakeAudio) Ready(string) bool { return true }

func (a *fakeAudio) Open(_ context.Context, o voicecall.Owner, pid int) (voicecall.Device, error) {
	a.owner, a.pid = o, pid
	return &fakeDevice{h: a.h, done: make(chan struct{})}, nil
}

func callEngine(h *fakeHost, bots voicecall.Bots) (*voicecall.Service, *fakeAudio) {
	audio := &fakeAudio{h: h}
	t := voicecall.DefaultTiming()
	t.Poll, t.Dial = 10*time.Millisecond, 10*time.Millisecond
	return &voicecall.Service{Bots: bots, Audio: audio, NewID: func() string { return "call" }, Timing: t}, audio
}

func listening(t *testing.T, link *voicecall.Link) {
	t.Helper()
	for limit := time.After(10 * time.Second); ; {
		select {
		case e := <-link.Events:
			if v, ok := e.(voicecall.View); ok && v.State == voicecall.StateListening {
				return
			}
		case <-link.Closed:
			t.Fatalf("ended: %+v", link.Final())
		case <-limit:
			t.Fatal("not connected")
		}
	}
}

func ended(t *testing.T, link *voicecall.Link) string {
	t.Helper()
	select {
	case <-link.Closed:
		return link.Final().Reason
	case <-time.After(10 * time.Second):
		t.Fatal("the call did not end")
		return ""
	}
}

func TestTheCallEngineCallsAndHangsUpAGuestUnchanged(t *testing.T) {
	h := newFakeHost(t)
	g := startGuest(t, h, newService(t, h))
	h.mu.Lock()
	h.ghost = "! touch ran"
	h.mu.Unlock()
	before := len(h.said())
	calls, audio := callEngine(h, g)
	_, link, no := calls.Start(context.Background(), g.ID())
	if no != nil {
		t.Fatal(no)
	}
	listening(t, link)
	if audio.owner != (voicecall.Owner{BotID: g.ID(), RunID: g.RunID()}) || audio.pid == 0 {
		t.Errorf("audio for %+v pid %d", audio.owner, audio.pid)
	}
	calls.HangUp(g.ID())
	if reason := ended(t, link); reason != voicecall.EndHangup {
		t.Error(reason)
	}
	if said := h.said()[before:]; !reflect.DeepEqual(said, []string{callCommand, "keys Enter", "keys ctrl+x h"}) {
		t.Errorf("typed %q", said)
	}

	calls.Timing.Limit = 50 * time.Millisecond
	if _, link, no = calls.Start(context.Background(), g.ID()); no != nil {
		t.Fatal(no)
	}
	if reason := ended(t, link); reason != voicecall.EndTimeout {
		t.Error(reason)
	}

	calls.Timing.Limit = time.Minute
	if _, link, no = calls.Start(context.Background(), g.ID()); no != nil {
		t.Fatal(no)
	}
	listening(t, link)
	owner := voicecall.Owner{BotID: g.ID(), RunID: g.RunID()}
	if !g.Close() {
		t.Error("not cleaned up")
	}
	if reason := ended(t, link); reason != voicecall.EndBotStopped {
		t.Error(reason)
	}
	if !calls.HangUpLeftover(context.Background(), owner) {
		t.Error("a call of a guest that is gone stays open")
	}
}

func queued(op, text string) map[string]any {
	return map[string]any{"type": "queue-operation", "operation": op, "timestamp": "2026-12-27T01:02:03.004Z", "content": text}
}

func TestBothKindsOfSpokenTextBecomeCaptions(t *testing.T) {
	h := newFakeHost(t)
	g := startGuest(t, h, newService(t, h))
	got := make(chan Caption, 20)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { g.Captions(ctx, func(c Caption) { got <- c }); close(done) }()
	h.mu.Lock()
	h.appendLocked(
		queued("enqueue", "User (voice): 你好"), queued("remove", "User (voice): 你好"),
		map[string]any{"type": "system", "subtype": "voice_call_talk", "content": "User (voice): 你好"},
		queued("enqueue", "Claude (voice): 早安。\n第二句。"),
		queued("enqueue", "! touch ran"), map[string]any{"type": "user", "message": map[string]any{"content": "! touch ran"}},
		queued("enqueue", "<task-notification>x"), queued("enqueue", wishesPrompt), queued("enqueue", "User (voice):  "),
	)
	h.offline = true
	h.mu.Unlock()
	time.Sleep(30 * time.Millisecond)
	h.mu.Lock()
	h.offline = false
	h.appendLocked(queued("enqueue", "User (voice): bye"))
	h.mu.Unlock()
	const at = "2026-12-27T01:02:03.004Z"
	want := []Caption{
		{1, WhoUser, "你好", at}, {2, WhoClaude, "早安。\n第二句。", at}, {3, WhoUser, "! touch ran", at}, {4, WhoUser, "bye", at},
	}
	for _, w := range want {
		select {
		case c := <-got:
			if c != w {
				t.Errorf("caption %+v, not %+v", c, w)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no caption %+v", w)
		}
	}
	cancel()
	<-done
	if len(got) != 0 {
		t.Errorf("more captions: %+v", <-got)
	}
}

func TestARequestThatIsPassedOnIsOneCaption(t *testing.T) {
	var h hearing
	got := ""
	for _, text := range []string{
		"User (voice): yes", "User (voice): yes", "User (voice): do it", "do it", "do that\nnow", "User (voice): do that\nnow", "do it", "Claude (voice): do it", "User (voice): do it",
	} {
		raw, _ := json.Marshal(queued("enqueue", text))
		for _, c := range readCaptions(string(raw)) {
			if h.add(c) {
				got += c.Who + ":" + squeeze(c.Text) + " "
			}
		}
	}
	if got != "user:yes user:yes user:doit user:dothatnow user:doit claude:doit " {
		t.Error(got)
	}
	for range 100 {
		h.add(spoken{Caption{Who: WhoUser, Text: time.Now().String()}, false})
	}
	if len(h.open) != repeatWindow {
		t.Error(len(h.open))
	}
}

func TestAHalfWrittenRowWaitsAndAHugeOneIsSkipped(t *testing.T) {
	for rows, want := range map[string]int64{"": 0, "half": 0, "a\nhalf": 2, "a\nb\n": 4, strings.Repeat("x", captionMax): captionMax} {
		if _, size := advance(rows); size != want {
			t.Errorf("%d bytes: %d, not %d", len(rows), size, want)
		}
	}
}

func TestTheWishesComeFromOneFixedPrompt(t *testing.T) {
	h := newFakeHost(t)
	g := startGuest(t, h, newService(t, h))
	before := len(h.said())
	h.wishes = "Here they are:\n- 修正匯入\n- Tell Ilka that we are late\n-\nBye"
	got, err := g.Wishes(context.Background())
	if err != nil || !reflect.DeepEqual(got, []string{"修正匯入", "Tell Ilka that we are late"}) {
		t.Error(got, err)
	}
	if said := h.said()[before:]; !reflect.DeepEqual(said, []string{wishesPrompt, "keys Enter"}) {
		t.Errorf("typed %q", said)
	}
	h.wishes = "none"
	if got, err := g.Wishes(context.Background()); err != nil || got == nil || len(got) != 0 {
		t.Error(got, err)
	}
	g.s.Timing.Wishes = 100 * time.Millisecond
	h.mu.Lock()
	h.call = true
	h.mu.Unlock()
	if _, err := g.Wishes(context.Background()); codeOf(err) != CodeWishes {
		t.Errorf("during a call: %v", err)
	}
	h.SweepPanes(context.Background(), "mac", Label)
	if _, err := g.Wishes(context.Background()); codeOf(err) != CodeGone {
		t.Errorf("without a guest: %v", err)
	}
}

func TestAStartThatNeedsAPersonPressesNothing(t *testing.T) {
	for code, set := range map[string]func(h *fakeHost){
		CodeLogin:  func(h *fakeHost) { h.login = true },
		CodeDialog: func(h *fakeHost) { h.dialog = true },
		CodeStart:  func(h *fakeHost) {},
	} {
		h := newFakeHost(t)
		h.put("quiet", "")
		set(h)
		s := newService(t, h)
		s.Timing.Ready = 3 * time.Second
		_, err := s.Start(context.Background(), Params{Host: "mac", Briefing: "x"})
		if codeOf(err) != code {
			t.Errorf("%s: %v", code, err)
		}
		if said := h.said(); len(said) != 2 {
			t.Errorf("%s: typed %q", code, said)
		}
		if left := h.left(); len(left) != 0 {
			t.Errorf("%s: left behind %q", code, left)
		}
	}
}

func TestTheQuestionAboutTrustingTheFolderEndsTheStartAtOnceAndIsNotAnswered(t *testing.T) {
	raw, err := os.ReadFile("testdata/claude-2.1.358-trust-folder.ansi")
	if err != nil {
		t.Fatal(err)
	}
	screen := string(raw)
	other := strings.NewReplacer("❯ No, exit", "  No, exit", "  Yes, I trust", "❯ Yes, I trust").Replace(screen)
	for name, shown := range map[string]string{"as captured": screen, "the other row chosen": other} {
		h := newFakeHost(t)
		h.put("quiet", "")
		h.shown = shown
		s := newService(t, h)
		s.Timing.Ready = 20 * time.Second
		began := time.Now()
		_, err := s.Start(context.Background(), Params{Host: "mac", Briefing: "x"})
		if took := time.Since(began); codeOf(err) != CodeDialog || took > 10*time.Second {
			t.Errorf("%s: %v after %s", name, err, took)
		}
		if said := h.said(); len(said) != 2 {
			t.Errorf("%s: typed %q", name, said)
		}
	}
	if asksForTrust(screen + "\n" + rule + "\n❯ \n" + rule + "\n  don't ask on\n") {
		t.Error("the words in a conversation were taken for the question")
	}
}

func TestAPaneThatIsNotReadyGetsTheLineOnceMore(t *testing.T) {
	h := newFakeHost(t)
	h.deaf = 1
	s := newService(t, h)
	s.Timing.Began = 100 * time.Millisecond
	startGuest(t, h, s)
}

func TestOneGuestAtATimeAndNothingStaysBehind(t *testing.T) {
	h := newFakeHost(t)
	s := newService(t, h)
	g := startGuest(t, h, s)
	if s.Get(g.ID()) != g || s.Get("x") != nil || !IsGuest(g.ID()) || IsGuest("01ABC") {
		t.Error("the guest is not found by its id")
	}
	if _, err := s.Start(context.Background(), Params{Host: "mac", Briefing: "x"}); codeOf(err) != CodeBusy {
		t.Error(err)
	}
	if _, err := s.Briefing(context.Background(), Source{Host: "mac", Folder: "/", Session: "s", Model: "m"}); codeOf(err) != CodeBusy {
		t.Error(err)
	}
	if s.Recover(context.Background()) {
		t.Error("a running guest was taken for a leftover")
	}
	if len(h.left()) != 3 {
		t.Errorf("a pane, a folder and a transcript were expected: %q", h.left())
	}
	for range 2 {
		if !g.Close() || s.Current() != nil {
			t.Error("not closed")
		}
	}
	if left := h.left(); len(left) != 0 {
		t.Errorf("left behind: %q", left)
	}
	h.offline = true
	if _, err := s.Start(context.Background(), Params{Host: "mac", Briefing: "x"}); codeOf(err) != CodeOffline {
		t.Error(err)
	}
	for text, code := range map[string]string{" \n": CodeBriefingEmpty, strings.Repeat("字", MaxBriefingRunes+1): CodeBriefingLong} {
		if _, err := s.Start(context.Background(), Params{Host: "mac", Briefing: text}); codeOf(err) != code {
			t.Error(err)
		}
	}
}

func TestTheNextDaemonClosesALeftoverGuest(t *testing.T) {
	h := newFakeHost(t)
	old := newService(t, h)
	startGuest(t, h, old)
	other, _, _ := h.OpenPane(context.Background(), "mac", "somebody else")
	next := &Service{Dir: old.Dir, Host: h, NewID: old.NewID, Timing: old.Timing}
	h.offline = true
	if next.Recover(context.Background()) {
		t.Error("settled while the host is away")
	}
	note := filepath.Join(h.home, ".config/agents-manager/meeting-guest/empty", briefingFile)
	if err := os.WriteFile(note, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.offline, h.stuck = false, true
	if next.Recover(context.Background()) {
		t.Error("settled although the pane is still there")
	}
	if _, err := next.Start(context.Background(), Params{Host: "mac", Briefing: "x"}); codeOf(err) != CodeBusy {
		t.Error(err)
	}
	h.stuck = false
	for range 2 {
		if !next.Recover(context.Background()) {
			t.Error("not settled")
		}
	}
	if left := h.left(); !reflect.DeepEqual(left, []string{"pane " + other}) {
		t.Errorf("left: %q", left)
	}
}

func TestARecordCannotPointTheCleanUpElsewhere(t *testing.T) {
	h := newFakeHost(t)
	s := newService(t, h)
	keep := filepath.Join(h.base, "project")
	for _, r := range []record{
		{Host: "mac", Dir: keep, Session: "*"}, {Host: "mac", Dir: keep + "/meeting-guest/../g.AAAAAAAA"}, {Host: "mac", Dir: "/"}, {Host: "mac"},
	} {
		raw, _ := json.Marshal(r)
		if err := os.WriteFile(s.path(), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if script := r.clearScript(); strings.Contains(script, "rm ") {
			t.Errorf("%+v: %s", r, script)
		}
		if !s.Recover(context.Background()) {
			t.Error("not settled")
		}
	}
	if _, err := os.Stat(keep); err != nil {
		t.Error(err)
	}
}

func TestLeaveBeforeTheHangupCallbackClearsTheDialWithoutEnter(t *testing.T) {
	h := newFakeHost(t)
	ctx, leave := context.WithCancel(context.Background())
	defer leave()
	g, err := newService(t, h).Start(ctx, Params{Host: "mac", Briefing: "Project Tessaro."})
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	before := len(h.said())
	h.onRead = leave
	calls, _ := callEngine(h, g)
	calls.Timing.Limit = time.Second
	_, link, no := calls.Start(context.Background(), g.ID())
	if no != nil {
		t.Fatal(no)
	}
	ended(t, link)
	if got := h.said()[before:]; !slices.Equal(got, []string{callCommand, "keys ctrl+u"}) {
		t.Errorf("typed %q", got)
	}
}
