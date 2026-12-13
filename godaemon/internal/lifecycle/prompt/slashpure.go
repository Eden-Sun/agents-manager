package prompt

import (
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
)

type liveApplyWindow struct {
	startedAt  ports.MonoTime
	finishedAt *ports.MonoTime
	sentLine   *string
}

type LiveApplyWindows struct {
	clock ports.Clock
	mu    sync.Mutex
	m     map[string]*liveApplyWindow
}

func NewLiveApplyWindows(clock ports.Clock) *LiveApplyWindows {
	return &LiveApplyWindows{clock: clock, m: map[string]*liveApplyWindow{}}
}

func (w *LiveApplyWindows) Enter(runID string, sentLine *string) func() {
	now := w.clock.MonoNow()
	w.mu.Lock()
	for id, win := range w.m {
		if win.finishedAt != nil && sinceMono(now, *win.finishedAt) >= 60*time.Second {
			delete(w.m, id)
		}
	}
	w.m[runID] = &liveApplyWindow{startedAt: now, sentLine: sentLine}
	w.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			fin := w.clock.MonoNow()
			w.mu.Lock()
			defer w.mu.Unlock()
			if win, ok := w.m[runID]; ok && win.startedAt == now {
				win.finishedAt = &fin
			}
		})
	}
}

type LiveApplyMatchKind int

const (
	LiveApplyNone LiveApplyMatchKind = iota
	LiveApplyInProgressOrOverlapped
	LiveApplyRecentTail
)

type LiveApplyMatch struct {
	Kind     LiveApplyMatchKind
	SentLine *string
}

func (w *LiveApplyWindows) Match(runID string, edgeAt ports.MonoTime) LiveApplyMatch {
	w.mu.Lock()
	defer w.mu.Unlock()
	win, ok := w.m[runID]
	if !ok {
		return LiveApplyMatch{}
	}
	notAncient := edgeAt >= win.startedAt || sinceMono(win.startedAt, edgeAt) <= 2*time.Second
	if win.finishedAt == nil {
		if notAncient {
			return LiveApplyMatch{Kind: LiveApplyInProgressOrOverlapped}
		}
		return LiveApplyMatch{}
	}
	fin := *win.finishedAt
	switch {
	case notAncient && edgeAt <= fin:
		return LiveApplyMatch{Kind: LiveApplyInProgressOrOverlapped}
	case edgeAt > fin && sinceMono(edgeAt, fin) <= 2*time.Second:
		var line *string
		if win.sentLine != nil {
			v := *win.sentLine
			line = &v
		}
		return LiveApplyMatch{Kind: LiveApplyRecentTail, SentLine: line}
	}
	return LiveApplyMatch{}
}

func LiveSlashCommand(kind, field, value string, effort *string) (string, bool) {
	switch {
	case kind == "grok" && field == "effort":
		return "", false
	case ((kind == "claude" || kind == kinds.MuseClaude) || kind == "agy") && field == "effort":
		return "/effort " + strings.ToLower(asciiLower(value)), true
	case kind == "grok" && field == "model":
		line := "/model " + value
		if effort != nil {
			if e := strings.TrimSpace(*effort); e != "" {
				line += " " + asciiLower(e)
			}
		}
		return line, true
	case ((kind == "claude" || kind == kinds.MuseClaude) || kind == "agy") && field == "model":
		return "/model " + value, true
	}
	return "", false
}

func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

type SlashBlocked int

const (
	SlashOK SlashBlocked = iota
	SlashNotRunning
	SlashAgentBusy
	SlashTurnInFlight
	SlashNoPane
)

func (b SlashBlocked) Reason() string {
	switch b {
	case SlashNotRunning:
		return "not_running"
	case SlashAgentBusy:
		return "agent_busy"
	case SlashTurnInFlight:
		return "turn_in_flight"
	case SlashNoPane:
		return "no_pane"
	case SlashOK:
	}
	return ""
}

func trimmedPane(run db.Run) (string, bool) {
	if run.PaneID == nil {
		return "", false
	}
	p := strings.TrimSpace(*run.PaneID)
	return p, p != ""
}

func SlashGate(run db.Run, turnInFlight bool) (string, SlashBlocked) {
	if run.State != "running" {
		return "", SlashNotRunning
	}
	if run.AgentStatus == "working" || run.AgentStatus == "blocked" {
		return "", SlashAgentBusy
	}
	if turnInFlight {
		return "", SlashTurnInFlight
	}
	p, ok := trimmedPane(run)
	if !ok {
		return "", SlashNoPane
	}
	return p, SlashOK
}

func LiveGate(run db.Run, turnInFlight bool, kind string, fields []string) (pane string, duringTurn bool, blocked SlashBlocked) {
	p, why := SlashGate(run, turnInFlight)
	switch {
	case why == SlashOK:
		return p, false, SlashOK
	case (why == SlashAgentBusy || why == SlashTurnInFlight) && kind == "codex" && len(fields) == 1 && fields[0] == "fast" && run.AgentStatus != "blocked":
		p, ok := trimmedPane(run)
		if !ok {
			return "", false, SlashNoPane
		}
		return p, true, SlashOK
	}
	return "", false, why
}

func ComposerSettled(kind string, prev *string, screen string) bool {
	return composer.PaneAwaitsInput(kind, screen) && prev != nil && *prev == screen
}

func LoginSlashCommand(kind string) (string, bool) {
	if (kind == "claude" || kind == kinds.MuseClaude) || kind == "grok" {
		return "/login", true
	}
	return "", false
}

const lowPriorityCommand = "/low-priority"

func LowPriorityCommand(kind string) (string, bool) {
	if (kind == "claude" || kind == kinds.MuseClaude) {
		return lowPriorityCommand, true
	}
	return "", false
}

func CompactSlashCommand(kind string) (string, bool) {
	if (kind == "claude" || kind == kinds.MuseClaude) || kind == "codex" || kind == "agy" || kind == kinds.ClaudeAPI {
		return "/compact", true
	}
	return "", false
}

func grokModelFromScreen(screen string) (string, bool) {
	frag, ok := runaux.GrokComposerFragment(screen)
	if !ok {
		return "", false
	}
	model, _ := runaux.GrokTitleModelEffort(frag)
	return model, model != ""
}

func isLongRule(line string) bool {
	t := strings.TrimSpace(line)
	n := 0
	for _, c := range t {
		if c != '─' {
			return false
		}
		n++
	}
	return n >= 10
}

func agyLastSlashOutput(screen string) (string, bool) {
	lines := rustLinesOf(screen)
	end := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			end = i + 1
			break
		}
	}
	if end < 0 {
		return "", false
	}
	bottom := lastIndex(lines[:end], isLongRule)
	if bottom < 0 {
		return "", false
	}
	top := lastIndex(lines[:bottom], isLongRule)
	if top < 0 {
		return "", false
	}
	above := lines[:top]
	cmdAt := lastIndex(above, func(l string) bool {
		t := strings.TrimSpace(l)
		return strings.HasPrefix(t, "> /model") || strings.HasPrefix(t, "> /effort")
	})
	if cmdAt < 0 {
		return "", false
	}
	for _, l := range above[cmdAt+1:] {
		if _, rest, ok := strings.Cut(l, "⎿"); ok {
			return strings.TrimSpace(rest), true
		}
	}
	return "", false
}

func lastIndex(lines []string, pred func(string) bool) int {
	for i := len(lines) - 1; i >= 0; i-- {
		if pred(lines[i]) {
			return i
		}
	}
	return -1
}

func rustLinesOf(s string) []string {
	if s == "" {
		return nil
	}
	lines := strings.Split(s, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for i, l := range lines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}
	return lines
}

func agyLastSlashFailed(screen string) bool {
	out, ok := agyLastSlashOutput(screen)
	return ok && (strings.HasPrefix(out, "Invalid model ") || strings.HasPrefix(out, "Invalid effort ") ||
		strings.HasPrefix(out, "Effort isn't adjustable") || strings.Contains(out, ` has no "`))
}

func agyModelMatchesScreen(screen, want string) bool {
	if agyLastSlashFailed(screen) {
		return false
	}
	if runaux.AgyIsOrchestrator(want) {
		if !runaux.AgyFooterIsOrchestrator(screen) {
			return false
		}
		if out, ok := agyLastSlashOutput(screen); ok {
			if display, ok := strings.CutPrefix(out, "Model set to "); ok {
				slug, ok := runaux.AgyDisplayNameToSlug(display)
				return ok && slug == want
			}
		}
		return true
	}
	m, ok := runaux.AgyFooterModel(screen)
	return ok && m == want
}

func agyEffortMatchesScreen(screen, wantEffort string) (string, bool) {
	if agyLastSlashFailed(screen) {
		return "", false
	}
	m, ok := runaux.AgyFooterModel(screen)
	if !ok || !strings.HasSuffix(m, "-"+wantEffort) {
		return "", false
	}
	return m, true
}
