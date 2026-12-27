package meetingguest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

const (
	kind       = "claude"
	captionMax = 256 << 10
)

var ErrNotFixed = errors.New("meetingguest: only the daemon's fixed texts and keys may reach the guest's pane")

type Guest struct {
	meeting    context.Context
	s          *Service
	rec        *record
	id         string
	pane       string
	transcript string
	offset     int64
	lock       chan struct{}

	mu     sync.Mutex
	gone   bool
	closed bool
	seq    int64
}

var _ voicecall.Bots = (*Guest)(nil)

func (g *Guest) ID() string { return g.id }

func (g *Guest) RunID() string { return g.rec.Session }

func (g *Guest) HostName() string { return g.rec.Host }

func (g *Guest) Pane() string { return g.pane }

func (g *Guest) over() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.gone || g.closed
}

func (g *Guest) mine(id, runID string) error {
	if id != g.id || runID != g.rec.Session || g.over() {
		return voicecall.ErrOtherRun
	}
	return nil
}

func (g *Guest) Bot(_ context.Context, id string) (voicecall.Bot, error) {
	if id != g.id {
		return voicecall.Bot{}, nil
	}
	return voicecall.Bot{Supported: true, RunID: g.rec.Session, Running: !g.over()}, nil
}

func (g *Guest) Lock(ctx context.Context, _ string) (func(), error) {
	select {
	case g.lock <- struct{}{}:
		return sync.OnceFunc(func() { <-g.lock }), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (g *Guest) Process(ctx context.Context, id, runID string) (voicecall.Process, error) {
	if err := g.mine(id, runID); err != nil {
		return voicecall.Process{}, err
	}
	if up, _ := g.s.Host.Known(g.rec.Host); !up {
		return voicecall.Process{}, &voicecall.Refusal{Reason: voicecall.RefuseMacOffline}
	}
	pid, err := g.s.Host.Claude(ctx, g.rec.Host, g.pane)
	if err != nil {
		return voicecall.Process{}, err
	}
	if pid == 0 {
		g.lose()
		return voicecall.Process{}, voicecall.ErrOtherRun
	}
	return voicecall.Process{PID: pid, Audio: true}, nil
}

func (g *Guest) lose() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.gone = true
}

func (g *Guest) read(ctx context.Context, styled bool) (string, error) {
	screen, err := g.s.Host.Screen(ctx, g.rec.Host, g.pane, styled)
	if err == nil {
		return screen, nil
	}
	if pid, perr := g.s.Host.Claude(ctx, g.rec.Host, g.pane); perr == nil && pid == 0 {
		g.lose()
		return "", voicecall.ErrOtherRun
	}
	return "", err
}

func (g *Guest) Composer(ctx context.Context, id, runID string) (string, error) {
	if err := g.mine(id, runID); err != nil {
		return "", err
	}
	screen, err := g.read(ctx, true)
	if err != nil {
		return "", err
	}
	return composerState(screen), nil
}

func composerState(screen string) string {
	switch (delivery.Recognizers{}).BoxState(kind, screen) {
	case composer.BoxEmpty:
		return "empty"
	case composer.BoxNonEmpty:
		return "draft"
	case composer.BoxUnready:
	}
	if delivery.ClaudeOpenChoiceMenu(screen) {
		return "dialog"
	}
	return "unready"
}

func (g *Guest) Screen(ctx context.Context, id, runID string) (string, error) {
	if err := g.mine(id, runID); err != nil {
		return "", err
	}
	return g.read(ctx, false)
}

func (g *Guest) SendText(ctx context.Context, id, runID, text string) error {
	if !slices.Contains(fixedTexts, text) {
		return ErrNotFixed
	}
	if err := g.mine(id, runID); err != nil {
		return err
	}
	return g.s.Host.SendText(ctx, g.rec.Host, g.pane, text)
}

func (g *Guest) SendKeys(ctx context.Context, id, runID string, keys ...string) error {
	enter := slices.Equal(keys, []string{"Enter"})
	if !enter && !slices.ContainsFunc(fixedKeys, func(k []string) bool { return slices.Equal(k, keys) }) {
		return ErrNotFixed
	}
	if err := g.mine(id, runID); err != nil {
		return err
	}
	if enter {
		screen, err := g.read(ctx, true)
		if err != nil {
			return err
		}
		text := fixedText(screen)
		if text == "" {
			return ErrNotFixed
		}
		if voicecall.HungUp(ctx) || (text == callCommand && g.meeting.Err() != nil) {
			return voicecall.ErrHungUp
		}
	}
	return g.s.Host.SendKeys(ctx, g.rec.Host, g.pane, keys)
}

func holdsFixed(screen string) bool { return fixedText(screen) != "" }

func fixedText(screen string) string {
	if composerState(screen) != "draft" {
		return ""
	}
	box, ok := composer.ComposerTextWhole(kind, screen)
	if ok {
		for _, text := range fixedTexts {
			if squeeze(text) == squeeze(box) {
				return text
			}
		}
	}
	return ""
}

func (g *Guest) ready(ctx context.Context) error {
	r := g.rec
	d := hosts.SHQuote(r.Dir)
	t := g.s.Timing
	t.Follow = min(t.Follow, 10*t.Poll)
	script := r.config() + "s=" + r.Session + "\nlook() {\nif [ -f " + d + "/failed ]; then echo failed; cat " + d + "/failed; return 0; fi\n" +
		"for f in \"$c\"/projects/*/\"$s\".jsonl; do\nif [ -f \"$f\" ] && grep '\"isApiErrorMessage\":true' \"$f\" | grep -q '" + loginError + "'; then echo login; return 0; fi\nif [ -f \"$f\" ] && grep -q '\"stop_reason\":\"end_turn\"' \"$f\"; then echo ready; echo \"$f\"; wc -c < \"$f\"; return 0; fi\ndone\nreturn 1\n}\n" +
		waiting(t, "look", ":")
	for {
		code, out, err := g.s.Host.Exec(ctx, r.Host, script, nil)
		if ctx.Err() != nil {
			return fail(CodeStart, ctx.Err())
		}
		if err != nil {
			return g.s.lost(r.Host, err)
		}
		lines := strings.Split(strings.TrimSpace(out), "\n")
		if code == 0 && lines[0] == "failed" {
			if len(lines) > 1 && lines[1] == "version" {
				return fail(CodeCLI, errVersion)
			}
			return fail(CodeStart, fmt.Errorf("the guest's script stopped: %v", lines[1:]))
		}
		if code == 0 && lines[0] == "login" {
			return fail(CodeLogin, nil)
		}
		if code == 0 && len(lines) == 3 && lines[0] == "ready" {
			size, err := strconv.ParseInt(strings.TrimSpace(lines[2]), 10, 64)
			if err != nil {
				return fail(CodeStart, err)
			}
			g.transcript, g.offset = lines[1], size
			return nil
		}
		screen, err := g.read(ctx, true)
		switch {
		case errors.Is(err, voicecall.ErrOtherRun):
			return fail(CodeStart, errors.New("the guest's Claude Code ended while starting"))
		case err != nil:
		case showsLoginError(composer.StripANSI(screen)):
			return fail(CodeLogin, nil)
		case composerState(screen) == "dialog", asksForTrust(composer.StripANSI(screen)):
			return fail(CodeDialog, nil)
		}
	}
}

func (g *Guest) briefed(ctx context.Context, first string) error {
	out, err := g.s.exec(ctx, g.rec.Host, "set -e\n"+g.rec.unbrief()+"grep '\"type\":\"assistant\"' "+hosts.SHQuote(g.transcript)+" | head -c "+strconv.Itoa(outputMax), nil)
	if err != nil {
		return err
	}
	said := 0
	for _, row := range strings.Split(out, "\n") {
		var e entry
		if json.Unmarshal([]byte(row), &e) == nil {
			said += utf8.RuneCountInString(squeeze(plain(e.Message.Content)))
		}
	}
	if want := utf8.RuneCountInString(squeeze(first)); said < want*9/10 {
		return fail(CodeStart, fmt.Errorf("the guest repeated %d of %d characters of its briefing", said, want))
	}
	return nil
}

func (g *Guest) tail(ctx context.Context, from int64) (string, error) {
	f := hosts.SHQuote(g.transcript)
	script := "f=" + f + "\n" + waiting(g.s.Timing, "[ \"$(wc -c < \"$f\")\" -gt "+strconv.FormatInt(from, 10)+" ]",
		"tail -c +"+strconv.FormatInt(from+1, 10)+" \"$f\" | head -c "+strconv.Itoa(captionMax))
	code, out, err := g.s.Host.Exec(ctx, g.rec.Host, script, nil)
	if err != nil || code != 0 {
		return "", err
	}
	return out, nil
}

func advance(rows string) (whole string, size int64) {
	if end := strings.LastIndexByte(rows, '\n'); end >= 0 {
		return rows[:end], int64(end + 1)
	}
	if len(rows) >= captionMax {
		return "", int64(len(rows))
	}
	return "", 0
}

func (g *Guest) Captions(ctx context.Context, tell func(Caption)) {
	at := g.offset
	var heard hearing
	for ctx.Err() == nil && !g.over() {
		rows, err := g.tail(ctx, at)
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("meeting guest: the captions could not be read, trying again", "host", g.rec.Host, "error", err)
			}
			sleep(ctx, max(g.s.Timing.Poll, g.s.Timing.Settle))
			continue
		}
		whole, size := advance(rows)
		if size == 0 {
			sleep(ctx, g.s.Timing.Poll)
			continue
		}
		at += size
		for _, row := range strings.Split(whole, "\n") {
			for _, said := range readCaptions(row) {
				if !heard.add(said) {
					continue
				}
				c := said.Caption
				g.mu.Lock()
				g.seq++
				c.Seq = g.seq
				g.mu.Unlock()
				tell(c)
			}
		}
	}
}

func (g *Guest) Wishes(ctx context.Context) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, g.s.Timing.Wishes)
	defer cancel()
	unlock, err := g.Lock(ctx, g.id)
	if err != nil {
		return nil, fail(CodeWishes, err)
	}
	defer unlock()
	if err := g.until(ctx, func(screen string) bool {
		return composerState(screen) == "empty" && !voicecall.CallShown(composer.StripANSI(screen))
	}); err != nil {
		return nil, err
	}
	size, err := g.s.exec(ctx, g.rec.Host, "wc -c < "+hosts.SHQuote(g.transcript), nil)
	if err != nil {
		return nil, err
	}
	at, err := strconv.ParseInt(size, 10, 64)
	if err != nil {
		return nil, fail(CodeWishes, err)
	}
	if err := g.SendText(ctx, g.id, g.rec.Session, wishesPrompt); err != nil {
		return nil, g.failed(err)
	}
	if err := g.until(ctx, holdsFixed); err != nil {
		return nil, err
	}
	if err := g.SendKeys(ctx, g.id, g.rec.Session, "Enter"); err != nil {
		return nil, g.failed(err)
	}
	seen := ""
	for ctx.Err() == nil {
		rows, err := g.tail(ctx, at)
		if err != nil {
			return nil, g.failed(err)
		}
		whole, step := advance(rows)
		at += step
		if step == 0 {
			sleep(ctx, g.s.Timing.Poll)
			continue
		}
		seen += whole + "\n"
		if text, done := answerTo(seen, wishesPrompt); done {
			return readWishes(text), nil
		}
	}
	return nil, fail(CodeWishes, ctx.Err())
}

func (g *Guest) failed(err error) *Error {
	if errors.Is(err, voicecall.ErrOtherRun) {
		return fail(CodeGone, nil)
	}
	return fail(CodeWishes, err)
}

func (g *Guest) until(ctx context.Context, shows func(screen string) bool) error {
	for {
		screen, err := g.read(ctx, true)
		if errors.Is(err, voicecall.ErrOtherRun) {
			return fail(CodeGone, nil)
		}
		if err == nil && shows(screen) {
			return nil
		}
		sleep(ctx, g.s.Timing.Poll)
		if ctx.Err() != nil {
			return fail(CodeWishes, errors.New("the guest's input line did not get ready"))
		}
	}
}

func (g *Guest) Close() bool {
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return true
	}
	g.closed = true
	g.mu.Unlock()
	clean := g.s.finish(g.rec)
	g.s.free()
	return clean
}
