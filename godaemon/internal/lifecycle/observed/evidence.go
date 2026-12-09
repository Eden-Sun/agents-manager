package observed

import (
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/claudemode"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Evidence int

const (
	EvidenceIdle Evidence = iota
	EvidenceWorking
	EvidenceUnknown
)

func Menu(text string) bool {
	if tuiprompts.AwaitsMenuChoice(text) || tuiprompts.IsLoginMenu(text) || tuiprompts.IsSwitchModelDialog(text) ||
		tuiprompts.IsAutoModeOffer(text) || tuiprompts.IsOnboardingTheme(text) || tuiprompts.IsSessionPausedMenu(text) {
		return true
	}
	if _, ok := tuiprompts.PermissionPrompt(text); ok {
		return true
	}
	_, ok := tuiprompts.ColdResumeChoice(text)
	return ok
}

func rustLines(s string) []string {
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

func (t *Tracker) ClaudeIdleEvidence(run ports.RunID, screen *string, background *uint32) Evidence {
	if screen == nil {
		return EvidenceUnknown
	}
	if (background != nil && *background > 0) || (t.d.Compacting != nil && t.d.Compacting.HookIsActive(run, t.d.Clock.Now())) {
		return EvidenceWorking
	}
	lines := rustLines(*screen)
	tail := lines
	if len(tail) > 18 {
		tail = tail[len(tail)-18:]
	}
	if status, footer, ok := t.d.Screen.ComposerStatusRows(tail); ok {
		interrupt := false
		for _, row := range footer {
			if (claudemode.IsModeRow(row) && strings.Contains(row, "esc to interrupt")) ||
				strings.HasPrefix(strings.TrimLeft(row, " \t\n\r"), "esc to interrupt") {
				interrupt = true
			}
		}
		active := false
		for _, line := range append(append([]string{}, status...), footer...) {
			if t.d.Screen.ActiveStatusRow(line) {
				active = true
			}
		}
		if interrupt || active || lcaux.ParseBackgroundJobs("claude", strings.Join(footer, "\n")) > 0 {
			return EvidenceWorking
		}
		if background != nil {
			return EvidenceIdle
		}
		return EvidenceUnknown
	}
	for _, line := range tail {
		if entry, ok := strings.CutPrefix(line, "  ❯ /"); ok && strings.Contains(entry, "  ") {
			return EvidenceWorking
		}
	}
	if Menu(strings.Join(tail, "\n")) {
		return EvidenceWorking
	}
	return EvidenceUnknown
}

func (t *Tracker) forgetIdleSeen(run ports.RunID) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.idle, run)
}

func (t *Tracker) idleSeenBefore(run ports.RunID, since string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.d.Clock.MonoNow()
	if prev, ok := t.idle[run]; ok && prev.since == since {
		age := time.Duration(now - prev.at)
		if age < 2*time.Second {
			return false
		}
		if age <= 30*time.Second {
			delete(t.idle, run)
			return true
		}
	}
	t.idle[run] = idleSeen{since: since, at: now}
	return false
}
