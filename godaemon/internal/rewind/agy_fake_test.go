package rewind

import (
	"fmt"
	"strings"
	"sync"
)

type fakeAgy struct {
	mu        sync.Mutex
	composer  string
	entries   []string
	menu      int
	menuOpen  bool
	hint      bool
	dangerous bool
	log       []string
	clock     int
}

func newFakeAgy(entries []string, composer string) *fakeAgy {
	return &fakeAgy{composer: composer, entries: append([]string(nil), entries...), clock: 1}
}

func newFakeAgyWith(entries []string, composer string, dangerous bool) *fakeAgy {
	a := newFakeAgy(entries, composer)
	a.dangerous = dangerous
	return a
}

func (a *fakeAgy) Log() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.log...)
}

func (a *fakeAgy) Composer() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.composer
}

func (a *fakeAgy) Entries() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.entries...)
}

func (a *fakeAgy) key(k string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.log = append(a.log, k)
	n := len(a.entries)
	switch {
	case !a.menuOpen && k == "Escape":
		if a.hint {
			a.hint = false
			a.menuOpen = true
			a.menu = n
		} else if a.composer == "" {
			a.hint = true
		}
	case a.menuOpen && k == "Escape":
		a.menuOpen = false
	case a.menuOpen && k == "Up":
		if a.menu > 0 {
			a.menu--
		}
	case a.menuOpen && k == "Down":
		if a.menu+1 < n {
			a.menu++
		} else {
			a.menu = n
		}
	case a.menuOpen && k == "Enter" && a.menu < n:
		text := a.entries[a.menu]
		a.entries = a.entries[:a.menu]
		a.composer = text
		a.menuOpen = false
	case !a.menuOpen && k == "ctrl+u":
		if i := strings.LastIndex(a.composer, "\n"); i >= 0 {
			a.composer = a.composer[:i]
		} else {
			a.composer = ""
		}
	}
}

func (a *fakeAgy) render() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out strings.Builder
	out.WriteString(strings.Repeat("─", 40) + "\n")
	out.WriteString("> " + strings.ReplaceAll(a.composer, "\n", "\n  ") + "\n")
	out.WriteString(strings.Repeat("─", 40) + "\n")
	if !a.menuOpen {
		if a.hint {
			out.WriteString("  " + AgyHint + "\n")
		}
		out.WriteString("? for shortcuts    Gemini 4 Neon · high\n")
		return out.String()
	}
	if a.dangerous {
		out.WriteString(AgyTitle + "\n")
	} else {
		out.WriteString(AgyTitle + " " + AgyChatOnly + "\n")
		out.WriteString(AgyUntouched + "\n")
	}
	out.WriteString("\n")
	for i, e := range a.entries {
		mark := "  "
		if i == a.menu {
			mark = "> "
		}
		a.clock++
		out.WriteString(fmt.Sprintf("%s%s\n    (%dm ago)\n", mark, strings.ReplaceAll(e, "\n", " "), a.clock))
	}
	mark := "  "
	if a.menu == len(a.entries) {
		mark = "> "
	}
	out.WriteString(mark + "(current)\n")
	out.WriteString("Keyboard: ↑/↓ Navigate  enter Select  esc Cancel\n")
	return out.String()
}

func (a *fakeAgy) Read() (string, error) {
	return a.render(), nil
}

func (a *fakeAgy) SendText(text string) error {
	panic("agy 倒回絕不打字（/rewind 會還原檔案）")
}

func (a *fakeAgy) SendKeys(keys []string) error {
	for _, k := range keys {
		a.key(k)
	}
	return nil
}
