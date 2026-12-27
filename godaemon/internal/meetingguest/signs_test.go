//go:build unix

package meetingguest

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

const talk = `Not logged in · Please run /login
Please run /login · API Error: 401
OAuth session expired · Please run /login
⎿  Not logged in · Please run /login
∷ OAuth session expired
❯ Reply with the complete text of the attached file
⎿  Please run /login
Trust this folder?
❯ No, exit
Yes, I trust this folder
enter to confirm · esc to cancel
{"isApiErrorMessage":true,"error":"authentication_failed"}`

func answering(first, after string) string {
	return "❯ " + first + "\n  @briefing.txt\n  ⎿  Read briefing.txt (30 lines)\n\n⏺ MEETING BRIEFING. You are\n  " + strings.ReplaceAll(talk, "\n", "\n  ") + "\n" + after
}

const composerBelow = "\n" + rule + "\n❯ \n" + rule + "\n  don't ask on\n"

func TestABriefingAboutLoginsAndTrustIsNoLoginAndNoQuestion(t *testing.T) {
	whole := answering(repeatAll, composerBelow)
	scrolled := whole[strings.Index(whole, "  Please run /login · API"):]
	for name, shown := range map[string]string{"whole": whole, "first part": answering(repeatFirst, composerBelow), "scrolled": scrolled} {
		h := newFakeHost(t)
		h.put("quiet", "")
		h.shown = shown
		raw, err := json.Marshal(map[string]any{"type": "attachment", "content": talk})
		if err != nil {
			t.Fatal(err)
		}
		h.put("row", string(raw)+"\n")
		s := newService(t, h)
		s.Timing.Ready = 2 * time.Second
		if _, err := s.Start(context.Background(), Params{Host: "mac", Briefing: talk}); codeOf(err) != CodeStart {
			t.Errorf("%s: %v", name, err)
		}
	}
	h := newFakeHost(t)
	h.shown = whole
	g, err := newService(t, h).Start(context.Background(), Params{Host: "mac", Briefing: talk})
	if err != nil {
		t.Fatal(err)
	}
	g.Close()
	h = newFakeHost(t)
	raw, err := json.Marshal(talk)
	if err != nil {
		t.Fatal(err)
	}
	h.put("answer", strings.Replace(goodAnswer, `"The notes."`, string(raw), 1))
	if text, err := newService(t, h).Briefing(context.Background(), Source{Host: "mac", Folder: h.base, Session: "parent", Model: "m"}); err != nil || text != talk {
		t.Errorf("notes about logins: %q %v", text, err)
	}
}

func TestARealLoginProblemIsFoundWithinSeconds(t *testing.T) {
	below := "\n\n✻ Worked for 0s" + composerBelow
	prompt := "  Claude Code v2.1.358\n\n❯ " + repeatFirst[:70] + "\n  " + repeatFirst[70:] + "\n"
	row := `{"type":"assistant","isApiErrorMessage":true,"error":"authentication_failed","message":{"content":[{"type":"text","text":"Please run /login"}],"stop_reason":"stop_sequence"}}` + "\n"
	for name, c := range map[string]struct{ shown, row string }{
		"not logged in":      {prompt + "  ⎿  Not logged in · Please run /login\n     · Run in another terminal: security unlock-keychain" + below, ""},
		"after the file":     {prompt + "  ⎿  Read briefing.txt (30 lines)\n\n⏺ Please run /login · API Error: 401 expired" + below, ""},
		"notice":             {prompt + "\n∷ OAuth session expired · Please run /login" + below, ""},
		"only in transcript": {prompt + below, row},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newFakeHost(t)
			h.put("quiet", "")
			if h.shown = c.shown; c.row != "" {
				h.put("row", c.row)
			}
			s := newService(t, h)
			s.Timing.Ready = 20 * time.Second
			began := time.Now()
			_, err := s.Start(context.Background(), Params{Host: "mac", Briefing: talk})
			if took := time.Since(began); codeOf(err) != CodeLogin || took > 10*time.Second {
				t.Errorf("%v after %s", err, took)
			}
		})
	}
	h := newFakeHost(t)
	h.put("quiet", "")
	raw, err := os.ReadFile("testdata/claude-2.1.358-trust-folder.ansi")
	if err != nil {
		t.Fatal(err)
	}
	h.shown = string(raw)
	if _, err := newService(t, h).Start(context.Background(), Params{Host: "mac", Briefing: talk}); codeOf(err) != CodeDialog {
		t.Errorf("trust: %v", err)
	}
}

func TestALeaveDuringTheLastLookAtTheScreenSendsNoCommand(t *testing.T) {
	h := newFakeHost(t)
	p := newPort(t, h)
	p.Engine.Timing.Lasting, p.Engine.Timing.Redial = 0, 10*time.Millisecond
	ctx := context.Background()
	if _, err := p.Start(ctx, "m1", "bot", "x"); err != nil {
		t.Fatal(err)
	}
	a := p.attending("m1")
	h.mu.Lock()
	h.onRead = func() { a.call.End(voicecall.EndHangup, "") }
	h.mu.Unlock()
	h.hangs("Call ended.")
	select {
	case <-a.link.Closed:
	case <-time.After(5 * time.Second):
		t.Fatal("still in the call")
	}
	enters := 0
	for _, line := range h.said() {
		if line == "keys Enter" {
			enters++
		}
	}
	h.mu.Lock()
	box, call := h.box, h.call
	h.mu.Unlock()
	if end := a.link.Final(); end.Reason != voicecall.EndHangup || h.calls() != 2 || enters != 1 || box != "" || call || !slices.Contains(h.said(), "keys ctrl+u") {
		t.Errorf("%+v, %d enters, box %q, call %v: %q", end, enters, box, call, h.said())
	}
	if err := p.Stop(ctx, "m1"); err != nil {
		t.Error(err)
	}
}
