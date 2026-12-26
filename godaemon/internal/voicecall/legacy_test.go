package voicecall

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type legacyHost struct {
	t        *testing.T
	file     string
	bots     []*LegacyBot
	err      error
	busy     int
	restarts []string
	starts   []string
	marked   bool
}

func (h *legacyHost) LegacyBot(context.Context, string, string) (*LegacyBot, error) {
	bot := h.bots[0]
	if len(h.bots) > 1 {
		h.bots = h.bots[1:]
	}
	return bot, nil
}

func (h *legacyHost) RestartIdle(_ context.Context, _, run, session string) (bool, error) {
	raw, _ := os.ReadFile(h.file)
	h.marked = strings.Contains(string(raw), `"leaving":true`)
	if h.busy > 0 {
		h.busy--
		return true, nil
	}
	h.restarts = append(h.restarts, run+"/"+session)
	return false, h.err
}

func (h *legacyHost) StartAgain(_ context.Context, _, session string) error {
	h.starts = append(h.starts, session)
	return h.err
}

func TestABotLeftInTheRemovedPhoneModeIsBroughtBackOnce(t *testing.T) {
	const saved = `{"bot_id":"b1","from_run":"r0","run":"r1","session":"s1","switched":true}`
	left := strings.Replace(saved, "}", `,"leaving":true}`, 1)
	on := &LegacyBot{RunID: "r1", RunState: "running", Session: "s2"}
	for _, c := range []struct {
		name     string
		file     string
		bots     []*LegacyBot
		busy     int
		err      error
		restarts string
		starts   string
	}{
		{"idle on the phone run", saved, []*LegacyBot{on}, 0, nil, "r1/s2", ""},
		{"busy at first", saved, []*LegacyBot{on}, 3, nil, "r1/s2", ""},
		{"the restart fails", saved, []*LegacyBot{on}, 0, errors.New("no"), "r1/s2", ""},
		{"an open restart finishes first", saved, []*LegacyBot{{Settling: true}, {RunID: "r1", RunState: "starting"}, on}, 0, nil, "r1/s2", ""},
		{"the daemon stopped after the restart", left, []*LegacyBot{{RunID: "r2", RunState: "running"}}, 0, nil, "", ""},
		{"the daemon stopped inside the restart", left, []*LegacyBot{{LastRun: "r1", LastState: "stopped"}}, 0, nil, "", "s1"},
		{"the user stopped the bot", saved, []*LegacyBot{{LastRun: "r1", LastState: "stopped"}}, 0, nil, "", ""},
		{"the phone run died", saved, []*LegacyBot{{LastRun: "r1", LastState: "failed", Session: "s3"}}, 0, nil, "", "s3"},
		{"it could not start again", saved, []*LegacyBot{{LastRun: "r1", LastState: "failed"}}, 0, errors.New("no"), "", "s1"},
		{"the bot was deleted", saved, []*LegacyBot{nil}, 0, nil, "", ""},
		{"an unreadable record", `{"bot_id":`, []*LegacyBot{on}, 0, nil, "", ""},
		{"an incomplete record", `{"bot_id":"b1"}`, []*LegacyBot{on}, 0, nil, "", ""},
	} {
		dir := t.TempDir()
		l := NewLegacy(dir, nil)
		l.Poll = time.Millisecond
		if err := os.MkdirAll(l.Dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(l.path(), []byte(c.file), 0o600); err != nil {
			t.Fatal(err)
		}
		h := &legacyHost{t: t, file: l.path(), bots: c.bots, busy: c.busy, err: c.err}
		l.Host = h
		l.Restore(context.Background())
		l.Restore(context.Background())
		if got := strings.Join(h.restarts, ","); got != c.restarts {
			t.Errorf("%s: restarts %q", c.name, got)
		}
		if got := strings.Join(h.starts, ","); got != c.starts {
			t.Errorf("%s: starts %q", c.name, got)
		}
		if c.restarts != "" && !h.marked {
			t.Errorf("%s: the restart began before the record said so", c.name)
		}
		if files, _ := filepath.Glob(filepath.Join(l.Dir, "*")); len(files) != 0 {
			t.Errorf("%s: left behind %v", c.name, files)
		}
	}
}

func TestABotThatStaysBusyIsLeftAlone(t *testing.T) {
	l := NewLegacy(t.TempDir(), nil)
	l.Poll, l.Wait = time.Millisecond, 30*time.Millisecond
	_ = os.MkdirAll(l.Dir, 0o700)
	_ = os.WriteFile(l.path(), []byte(`{"bot_id":"b1","from_run":"r0","run":"r1","session":"s1"}`), 0o600)
	h := &legacyHost{file: l.path(), bots: []*LegacyBot{{RunID: "r1", RunState: "running"}}, busy: 1 << 30}
	l.Host = h
	l.Restore(context.Background())
	if _, err := os.Stat(l.path()); len(h.restarts) != 0 || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("restarts %v, record %v", h.restarts, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = os.WriteFile(l.path(), []byte(`{"bot_id":"b1","from_run":"r0","run":"r1","session":"s1"}`), 0o600)
	l.Restore(ctx)
	if _, err := os.Stat(l.path()); err != nil {
		t.Fatalf("a daemon that stops while waiting must keep the record: %v", err)
	}
}
