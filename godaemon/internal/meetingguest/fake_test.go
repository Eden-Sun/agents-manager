//go:build unix

package meetingguest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const fakeClaude = `#!/bin/sh
b="@BASE@"
if [ "$1" = --version ]; then cat "$b/version"; exit 0; fi
kind=guest; s=""; prev=""
for a in "$@"; do
  [ "$a" = -p ] && kind=oneoff
  [ "$prev" = --session-id ] && s="$a"
  prev="$a"
done
env | sort > "$b/$kind.env"
: > "$b/$kind.args"
for a in "$@"; do printf '%s\0' "$a" >> "$b/$kind.args"; done
pwd -P > "$b/$kind.cwd"
if [ -f "$b/unknown" ]; then echo "error: unknown option '--restricted'" >&2; exit 1; fi
if [ $kind = oneoff ]; then cat > "$b/oneoff.in"; echo run >> "$b/oneoff.runs"; for a in "$@"; do if [ -f "$b/no-$a" ]; then cat "$b/no-$a"; exit 1; fi; done; cat "$b/answer"; exit 0; fi
cat briefing.txt > "$b/guest.in"; ls -l briefing.txt | cut -c1-10 > "$b/guest.mode"
m="$HOME/.claude/projects/-fake"
[ -f "$b/row" ] && mkdir -p "$m" && cat "$b/row" >> "$m/$s.jsonl"
[ -f "$b/quiet" ] && exec sleep 60
said=$(sed '/^MORE NOTES$/,$d; s/\\/\\\\/g; s/"/\\"/g' briefing.txt | awk '{printf "%s\\n", $0}')
[ -f "$b/unread" ] && said="I cannot see a file."
m="$HOME/.claude/projects/-fake"; mkdir -p "$m"
[ -n "$CLAUDE_CONFIG_DIR" ] && m="$CLAUDE_CONFIG_DIR/projects/-fake" && mkdir -p "$m"
printf '%s\n' '{"type":"assistant","message":{"content":[{"type":"text","text":"'"$said"'"}],"stop_reason":"end_turn"}}' >> "$m/$s.jsonl"
exec sleep 60
`

const goodAnswer = `{"type":"system","subtype":"init","tools":[],"mcp_servers":[],"permissionMode":"dontAsk","claude_code_version":"2.1.358"}
{"type":"result","subtype":"success","is_error":false,"result":"The notes."}
`

type fakePane struct {
	label string
	cmd   *exec.Cmd
	done  chan struct{}
}

type fakeHost struct {
	t    *testing.T
	base string
	home string

	mu      sync.Mutex
	offline bool
	deaf    int
	dialog  bool
	shown   string
	login   bool
	onRead  func()
	stuck   bool
	next    int
	panes   map[string]*fakePane
	box     string
	ghost   string
	call    bool
	ended   string
	typed   []string
	wishes  string
	config  string
}

func newFakeHost(t *testing.T) *fakeHost {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &fakeHost{t: t, base: base, home: filepath.Join(base, "home"), panes: map[string]*fakePane{}, wishes: "none"}
	for _, d := range []string{h.home, filepath.Join(base, "bin"), filepath.Join(base, "project")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	h.put("version", "2.1.358 (Claude Code)\n")
	h.put("answer", goodAnswer)
	if err := os.WriteFile(filepath.Join(base, "bin", "claude"), []byte(strings.ReplaceAll(fakeClaude, "@BASE@", base)), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for id := range h.panes {
			h.kill(id)
		}
	})
	return h
}

func (h *fakeHost) put(name, text string) {
	h.t.Helper()
	if err := os.WriteFile(filepath.Join(h.base, name), []byte(text), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

func (h *fakeHost) get(name string) string {
	h.t.Helper()
	raw, err := os.ReadFile(filepath.Join(h.base, name))
	if err != nil {
		h.t.Fatal(err)
	}
	return string(raw)
}

func (h *fakeHost) path() string { return filepath.Join(h.base, "bin") + ":/usr/bin:/bin" }

func (h *fakeHost) Known(string) (bool, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return !h.offline, true
}

func (h *fakeHost) Exec(ctx context.Context, _, script string, stdin []byte) (int, string, error) {
	if up, _ := h.Known(""); !up {
		return 0, "", errors.New("offline")
	}
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script)
	cmd.Env = []string{"HOME=" + h.home, "PATH=/usr/bin:/bin"}
	cmd.Stdin = bytes.NewReader(stdin)
	out, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), string(out), ctx.Err()
	}
	return 0, string(out), err
}

func (h *fakeHost) OpenPane(_ context.Context, _, label string) (string, string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.next++
	ws := fmt.Sprintf("w%d", h.next)
	h.panes[ws] = &fakePane{label: label}
	return ws, ws + ":p", nil
}

func (h *fakeHost) kill(ws string) {
	h.mu.Lock()
	p := h.panes[ws]
	delete(h.panes, ws)
	h.mu.Unlock()
	if p != nil && p.cmd != nil {
		_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
		<-p.done
	}
}

func (h *fakeHost) ClosePane(_ context.Context, _, ws, label string) error {
	h.mu.Lock()
	p := h.panes[ws]
	stuck := h.stuck
	h.mu.Unlock()
	if stuck {
		return errors.New("the pane cannot be closed now")
	}
	if p != nil && p.label == label {
		h.kill(ws)
	}
	return nil
}

func (h *fakeHost) SweepPanes(ctx context.Context, host, label string) error {
	h.mu.Lock()
	var all []string
	for ws := range h.panes {
		all = append(all, ws)
	}
	h.mu.Unlock()
	for _, ws := range all {
		if err := h.ClosePane(ctx, host, ws, label); err != nil {
			return err
		}
	}
	return nil
}

func (h *fakeHost) Type(_ context.Context, _, pane, line string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.typed = append(h.typed, line)
	if h.deaf > 0 {
		h.deaf--
		return nil
	}
	p := h.panes[strings.TrimSuffix(pane, ":p")]
	p.cmd = exec.Command("/bin/sh", "-c", line)
	p.cmd.Env = []string{
		"HOME=" + h.home, "PATH=" + h.path(), "USER=u", "LOGNAME=u", "SHELL=/bin/sh", "TERM=xterm", "LANG=C", "TMPDIR=/tmp",
		"AM_BOT_ID=b", "AM_BOT_TOKEN=secret", "AM_AGENT_NAME=a", "HERDR_PANE_ID=p", "HERDR_SOCKET=s",
		"ANTHROPIC_API_KEY=k", "CLAUDE_CODE_USE_BEDROCK=1", "CLAUDE_CONFIG_DIR=/elsewhere",
	}
	p.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := p.cmd.Start(); err != nil {
		return err
	}
	done, cmd := make(chan struct{}), p.cmd
	p.done = done
	go func() { _ = cmd.Wait(); close(done) }()
	return nil
}

func (h *fakeHost) Claude(_ context.Context, _, pane string) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	p := h.panes[strings.TrimSuffix(pane, ":p")]
	if p == nil || p.cmd == nil {
		return 0, nil
	}
	select {
	case <-p.done:
		return 0, nil
	default:
		return p.cmd.Process.Pid, nil
	}
}

const rule = "────────────────────────────────────────────────────────────"

func (h *fakeHost) Screen(_ context.Context, _, pane string, styled bool) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.panes[strings.TrimSuffix(pane, ":p")] == nil {
		return "", errors.New("no such pane")
	}
	switch {
	case h.login:
		return "❯ " + repeatAll + "\n  ⎿  Not logged in · Please run /login\n\n✻ Worked for 0s\n" + rule + "\n❯ \n" + rule + "\n", nil
	case h.shown != "":
		return h.shown, nil
	case h.dialog:
		return "Do you trust the files in this folder?\n\n❯ 1. Yes, proceed\n  2. No, exit\n\nEnter to confirm · Esc to exit\n", nil
	}
	box := h.box
	if box == "" && h.ghost != "" {
		if box = h.ghost; styled {
			box = "\x1b[2m" + h.ghost + "\x1b[22m"
		}
	}
	if h.onRead != nil && styled && h.box == callCommand {
		h.onRead()
	}
	screen := "  hello\n\n" + rule + "\n❯\u00a0" + box + "\n" + rule + "\n  don't ask on\n"
	if h.ended != "" && !h.call {
		screen = strings.Replace(screen, "  hello\n", "  hello\n∷ "+h.ended+"\n", 1)
	}
	if h.call {
		screen += "  ✔ Call · listening · ctrl+x m to mute · ctrl+x h to hang up\n"
	}
	return screen, nil
}

func (h *fakeHost) SendText(_ context.Context, _, _, text string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.typed = append(h.typed, text)
	h.box += text
	return nil
}

func (h *fakeHost) SendKeys(_ context.Context, _, _ string, keys []string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.typed = append(h.typed, "keys "+strings.Join(keys, " "))
	switch strings.Join(keys, " ") {
	case "ctrl+u":
		h.box = ""
	case "ctrl+x h":
		h.call = false
	case "Enter":
		sent := h.box
		if h.box = ""; sent == "" {
			sent = h.ghost
		}
		switch sent {
		case callCommand:
			h.call = true
		case wishesPrompt:
			h.appendLocked(map[string]any{"type": "user", "message": map[string]any{"content": sent}},
				map[string]any{"type": "assistant", "message": map[string]any{"content": []any{map[string]any{"type": "text", "text": h.wishes}}, "stop_reason": "end_turn"}})
		default:
			h.t.Errorf("something else was submitted: %q", sent)
		}
	}
	return nil
}

func (h *fakeHost) transcripts() []string {
	dir := h.config
	if dir == "" {
		dir = filepath.Join(h.home, ".claude")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "projects", "*", "*.jsonl"))
	return files
}

func (h *fakeHost) appendLocked(rows ...any) {
	files := h.transcripts()
	if len(files) != 1 {
		h.t.Errorf("%d transcripts", len(files))
		return
	}
	f, err := os.OpenFile(files[0], os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		h.t.Error(err)
		return
	}
	defer func() { _ = f.Close() }()
	for _, r := range rows {
		raw, err := json.Marshal(r)
		if err != nil {
			h.t.Error(err)
		}
		_, _ = f.Write(append(raw, '\n'))
	}
}

func (h *fakeHost) said() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.typed)
}

func (h *fakeHost) left() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for ws := range h.panes {
		out = append(out, "pane "+ws)
	}
	dirs, _ := filepath.Glob(filepath.Join(h.home, ".config", "agents-manager", folderName, "g.*"))
	files, _ := filepath.Glob(filepath.Join(h.home, ".config", "agents-manager", folderName, "empty", "*"))
	return slices.Concat(out, dirs, files, h.transcripts())
}

func fastTiming() Timing {
	return Timing{
		Settle: time.Millisecond, Began: 2 * time.Second, Poll: 10 * time.Millisecond, Follow: 200 * time.Millisecond,
		Ready: 10 * time.Second, Probe: 10 * time.Second, Briefing: 10 * time.Second, Wishes: 5 * time.Second, Cleanup: 10 * time.Second,
	}
}

func newService(t *testing.T, h *fakeHost) *Service {
	t.Helper()
	n := 0
	return &Service{Dir: t.TempDir(), Host: h, NewID: func() string { n++; return fmt.Sprintf("G%d", n) }, Timing: fastTiming()}
}

func codeOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return fmt.Sprint(err)
}
