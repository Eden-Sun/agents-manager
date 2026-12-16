package observed

import (
	"context"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/claudemode"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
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
	if t.d.Compacting != nil && t.d.Compacting.HookIsActive(run, t.d.Clock.Now()) {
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
		if interrupt || active {
			return EvidenceWorking
		}
		shells := lcaux.ParseBackgroundJobs("claude", strings.Join(footer, "\n")) > 0
		if background != nil && *background == 0 && !shells {
			return EvidenceIdle
		}
		if len(footer) > 0 && doneRowInStatus(status) {
			return EvidenceIdle
		}
		if shells || (background != nil && *background > 0) {
			return EvidenceWorking
		}
		if len(footer) > 0 && emptyComposerInTail(tail) && !spinnerRowInTail(tail, t.d.Screen.ActiveStatusRow) {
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

func (t *Tracker) ScreenProvesIdle(ctx context.Context, run db.Run) bool {
	if run.PaneID == nil || strings.TrimSpace(*run.PaneID) == "" {
		return false
	}
	client, err := t.d.Host.ClientFor(ctx, run)
	if err != nil {
		return false
	}
	read, err := client.Read(ctx, *run.PaneID, "recent_unwrapped", 160)
	if err != nil {
		return false
	}
	var background *uint32
	if n, ok := t.d.Host.KnownBackgroundJobs(run.ID); ok {
		background = &n
	}
	return t.ClaudeIdleEvidence(run.ID, &read.Text, background) == EvidenceIdle
}

func (t *Tracker) doneRowAbovePrompt(screen *string) bool {
	if screen == nil {
		return false
	}
	lines := rustLines(*screen)
	tail := lines
	if len(tail) > 18 {
		tail = tail[len(tail)-18:]
	}
	status, _, ok := t.d.Screen.ComposerStatusRows(tail)
	if !ok {
		return false
	}
	return doneRowInStatus(status)
}

func (t *Tracker) emptyComposerAbovePrompt(screen *string) bool {
	if screen == nil {
		return false
	}
	lines := rustLines(*screen)
	tail := lines
	if len(tail) > 18 {
		tail = tail[len(tail)-18:]
	}
	if _, _, ok := t.d.Screen.ComposerStatusRows(tail); !ok {
		return false
	}
	return emptyComposerInTail(tail)
}

func emptyComposerInTail(tail []string) bool {
	prompt := -1
	for i := len(tail) - 1; i >= 0; i-- {
		if strings.HasPrefix(tail[i], "❯") || strings.HasPrefix(tail[i], " ❯") {
			prompt = i
			break
		}
	}
	if prompt < 0 || strings.TrimSpace(tail[prompt]) != "❯" {
		return false
	}
	for i := prompt + 1; i < len(tail); i++ {
		row := strings.TrimSpace(tail[i])
		if row == "" {
			continue
		}
		return isFullRuleText(row)
	}
	return false
}

func spinnerRowInTail(tail []string, active func(string) bool) bool {
	for _, line := range tail {
		if active(line) {
			return true
		}
	}
	return false
}

func isFullRuleText(row string) bool {
	if row == "" {
		return false
	}
	for _, r := range row {
		if r != '─' {
			return false
		}
	}
	return true
}

func doneRowInStatus(status []string) bool {
	for i := len(status) - 1; i >= 0; i-- {
		row := strings.TrimSpace(status[i])
		if row == "" {
			continue
		}
		return isDoneRowText(row)
	}
	return false
}

func isDoneRowText(row string) bool {
	at := strings.LastIndex(row, "· done ")
	if at < 0 {
		return false
	}
	rest := row[at+len("· done "):]
	if len(rest) < 5 {
		return false
	}
	for i := 0; i < 5; i++ {
		if i == 2 {
			if rest[i] != ':' {
				return false
			}
			continue
		}
		if rest[i] < '0' || rest[i] > '9' {
			return false
		}
	}
	if !strings.Contains(row, " for ") {
		return false
	}
	first, _ := utf8.DecodeRuneInString(row)
	return !unicode.IsLetter(first) && !unicode.IsNumber(first)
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
