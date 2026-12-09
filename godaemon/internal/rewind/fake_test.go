package rewind

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

var fastTiming = Timing{
	Poll:        2 * time.Millisecond,
	TypeSettle:  time.Millisecond,
	MenuWait:    200 * time.Millisecond,
	StepWait:    100 * time.Millisecond,
	ConfirmWait: 200 * time.Millisecond,
	RestoreWait: 200 * time.Millisecond,
	ClearWait:   100 * time.Millisecond,
	HintWait:    200 * time.Millisecond,
}

type uiKind int

const (
	uiIdle uiKind = iota
	uiMenu
	uiConfirm
)

type tuiUI struct {
	kind   uiKind
	cursor int
	entry  int
	option int
}

type tuiFaults struct {
	menuDisabled      bool
	confirmText       string
	startOption       int
	hideOptions       bool
	stuckAfterRestore bool
	composer          string
	ctrlCHintReads    int
	composerTail      int
	styledHint        string
}

type fakeTUI struct {
	mu       sync.Mutex
	entries  []string
	ui       tuiUI
	composer string
	faults   tuiFaults
	log      []string
	restored int
	hintLeft int
}

func newFakeTUI(entries []string, faults tuiFaults) *fakeTUI {
	return &fakeTUI{entries: append([]string(nil), entries...), composer: faults.composer, faults: faults, restored: -1}
}

func (f *fakeTUI) uiState() tuiUI {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ui
}

func (f *fakeTUI) composerText() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.composer
}

func (f *fakeTUI) keyLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.log...)
}

func (f *fakeTUI) restoredAt() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.restored
}

func displayEntry(e string) string {
	lines := composer.Lines(e)
	first := ""
	if len(lines) > 0 {
		first = lines[0]
	}
	if len([]rune(first)) > 60 {
		return string([]rune(first)[:60]) + "…"
	}
	if len(lines) > 1 {
		return first + "…"
	}
	return first
}

func (f *fakeTUI) renderLocked() string {
	var s strings.Builder
	for _, e := range f.entries {
		for i, l := range composer.Lines(e) {
			if i == 0 {
				s.WriteString("❯ ")
			} else {
				s.WriteString("  ")
			}
			s.WriteString(l + "\n")
		}
		s.WriteString("\n⏺ OK\n\n")
	}
	switch f.ui.kind {
	case uiIdle:
		s.WriteString(strings.Repeat("─", 40) + "\n")
		if f.composer == "" {
			s.WriteString("❯\n")
		}
		all := composer.Lines(f.composer)
		from := 0
		if f.faults.composerTail > 0 {
			from = max(len(all)-f.faults.composerTail, 0)
		}
		for i, l := range all[from:] {
			if i == 0 {
				s.WriteString("❯ ")
			} else {
				s.WriteString("  ")
			}
			s.WriteString(l + "\n")
		}
		s.WriteString(strings.Repeat("─", 40))
		if f.hintLeft > 0 {
			f.hintLeft--
			s.WriteString("\n  Press Ctrl-C again to exit\n")
		} else {
			s.WriteString("\n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n")
		}
	case uiMenu:
		cursor := f.ui.cursor
		s.WriteString(strings.Repeat("▔", 40) + "\n   Rewind\n\n   Restore the code and/or conversation to the point before…\n\n")
		top := max(cursor-1, 0)
		if top > 0 {
			s.WriteString(fmt.Sprintf("    ↑ %d more above\n\n", top))
		}
		for i := top; i <= cursor; i++ {
			label := "(current)"
			if i < len(f.entries) {
				label = displayEntry(f.entries[i])
			}
			if i == cursor {
				s.WriteString("   ❯ ")
			} else {
				s.WriteString("     ")
			}
			s.WriteString(label + "\n")
			if i < len(f.entries) {
				s.WriteString("     ⚠ No code restore\n\n")
			}
		}
		if below := max(len(f.entries)-cursor, 0); below > 0 {
			s.WriteString(fmt.Sprintf("    ↓ %d more below\n", below))
		}
		s.WriteString("\n   Enter to continue · Esc to cancel\n")
	case uiConfirm:
		text := f.faults.confirmText
		if text == "" {
			text = f.entries[f.ui.entry]
		}
		s.WriteString(strings.Repeat("▔", 40) + "\n   Rewind\n\n   Confirm you want to restore the conversation to the point before you sent this message:\n\n")
		for i, l := range composer.Lines(text) {
			if i >= 4 {
				break
			}
			s.WriteString("   │ " + l + "\n")
		}
		s.WriteString("   │ (42s ago)\n\n   The conversation will be forked.\n   The code will be unchanged.\n\n")
		options := []string{"1. Restore conversation", "2. Summarize from here", "3. Summarize up to here", "4. Never mind"}
		shown := len(options)
		if f.faults.hideOptions {
			shown = 0
		}
		for i := 0; i < shown; i++ {
			if i == f.ui.option {
				s.WriteString("   ❯ ")
			} else {
				s.WriteString("     ")
			}
			s.WriteString(options[i] + "\n")
		}
	}
	return s.String()
}

func (f *fakeTUI) Read() (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	plain := f.renderLocked()
	if f.faults.styledHint == "" {
		return plain, nil
	}
	var out []string
	for _, l := range composer.Lines(plain) {
		if l == "❯" {
			out = append(out, fmt.Sprintf("❯ \x1b[0m\x1b[2m%s\x1b[0m", f.faults.styledHint))
		} else {
			out = append(out, fmt.Sprintf("\x1b[0m\x1b[38;2;136;136;136m%s\x1b[0m", l))
		}
	}
	return strings.Join(out, "\n"), nil
}

func (f *fakeTUI) SendText(text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = append(f.log, "text:"+text)
	if f.ui.kind == uiIdle {
		f.composer += text
	}
	return nil
}

func (f *fakeTUI) SendKeys(keys []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, k := range keys {
		f.keyLocked(k)
	}
	return nil
}

func (f *fakeTUI) keyLocked(k string) {
	f.log = append(f.log, k)
	n := len(f.entries)
	switch {
	case f.ui.kind == uiIdle && k == "Enter" && f.composer == "/rewind" && !f.faults.menuDisabled:
		f.composer = ""
		f.ui = tuiUI{kind: uiMenu, cursor: n}
	case f.ui.kind == uiIdle && k == "ctrl+c":
		f.composer = ""
		f.hintLeft = f.faults.ctrlCHintReads
	case f.ui.kind == uiMenu && k == "Up":
		f.ui.cursor = max(f.ui.cursor-1, 0)
	case f.ui.kind == uiMenu && k == "Down":
		f.ui.cursor = min(f.ui.cursor+1, n)
	case f.ui.kind == uiMenu && k == "Enter" && f.ui.cursor < n:
		f.ui = tuiUI{kind: uiConfirm, entry: f.ui.cursor, option: f.faults.startOption}
	case f.ui.kind == uiMenu && k == "Escape":
		f.ui = tuiUI{kind: uiIdle}
	case f.ui.kind == uiConfirm && k == "Escape":
		f.ui = tuiUI{kind: uiMenu, cursor: f.ui.entry}
	case f.ui.kind == uiConfirm && k == "Up":
		f.ui.option = max(f.ui.option-1, 0)
	case f.ui.kind == uiConfirm && k == "Down":
		f.ui.option = min(f.ui.option+1, 3)
	case f.ui.kind == uiConfirm && (k == "Enter" || k == "1") && (f.ui.option == 0 || k == "1") && !f.faults.stuckAfterRestore:
		text := f.entries[f.ui.entry]
		f.entries = f.entries[:f.ui.entry]
		f.composer = text
		f.restored = f.ui.entry
		f.ui = tuiUI{kind: uiIdle}
	}
}

func (f *fakeTUI) closeConfirmation() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ui = tuiUI{kind: uiIdle}
}
