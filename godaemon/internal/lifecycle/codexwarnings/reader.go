package codexwarnings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexstatus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
)

const (
	readBudget  = 4 * time.Second
	closeBudget = 3 * time.Second
	lateWait    = 8 * time.Second
	lateGrace   = 2 * time.Minute
	openWait    = 1500 * time.Millisecond
	stepWait    = 600 * time.Millisecond
	scrollWait  = 250 * time.Millisecond
	typingWait  = 400 * time.Millisecond
	poll        = 50 * time.Millisecond
	maxScroll   = 40
	pageMargins = 4
	minWidth    = 30
)

var (
	ErrNotReady = errors.New("the pane is not an idle empty composer")
	errStuck    = errors.New("the warnings page did not close")
)

type Pane interface {
	Styled(ctx context.Context) (string, error)
	Key(ctx context.Context, key string) error
}

type Memo struct {
	Count    int   `json:"count"`
	Unclosed int64 `json:"unclosed,omitempty"`
}

type Memory interface {
	Update(ctx context.Context, run string, edit func(*Memo) bool) error
}

type Reader struct {
	Sleep  func(context.Context, time.Duration) error
	Now    func() time.Time
	Memory Memory
}

func DecodeMemo(statusJSON *string) Memo {
	var held map[string]json.RawMessage
	var m Memo
	if statusJSON != nil && json.Unmarshal([]byte(*statusJSON), &held) == nil {
		if err := json.Unmarshal(held[db.CodexWarningsReadKey], &m); err != nil {
			return Memo{}
		}
	}
	return m
}

func EncodeMemo(statusJSON *string, m Memo) (string, error) {
	held := map[string]json.RawMessage{}
	if statusJSON != nil {
		if err := json.Unmarshal([]byte(*statusJSON), &held); err != nil {
			held = map[string]json.RawMessage{}
		}
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return "", err
	}
	held[db.CodexWarningsReadKey] = raw
	out, err := json.Marshal(held)
	return string(out), err
}

func (r *Reader) Due(ctx context.Context, run string, count int) (bool, error) {
	due := false
	err := r.Memory.Update(ctx, run, func(m *Memo) bool {
		was := *m
		m.Count = min(m.Count, count)
		if m.Unclosed != 0 && r.Now().Sub(time.Unix(m.Unclosed, 0)) > lateGrace {
			m.Unclosed = 0
		}
		due = count > m.Count
		return *m != was
	})
	return due, err
}

func (r *Reader) claim(ctx context.Context, run string, count int) (bool, error) {
	claimed := false
	err := r.Memory.Update(ctx, run, func(m *Memo) bool {
		if count <= m.Count {
			return false
		}
		*m, claimed = Memo{Count: count, Unclosed: r.Now().Unix()}, true
		return true
	})
	return claimed, err
}

func (r *Reader) confirmClosed(ctx context.Context, run string) error {
	return r.Memory.Update(context.WithoutCancel(ctx), run, func(m *Memo) bool {
		was := m.Unclosed
		m.Unclosed = 0
		return was != 0
	})
}

func (r *Reader) unclosed(ctx context.Context, run string) (bool, error) {
	open := false
	err := r.Memory.Update(ctx, run, func(m *Memo) bool {
		open = m.Unclosed != 0
		return false
	})
	return open, err
}

func PageOpen(screen string) bool {
	_, open := parsePage(screen)
	return open
}

func (r *Reader) Recover(ctx context.Context, run string, s Session) error {
	unlock, ok := s.TryLock()
	if !ok {
		return nil
	}
	defer unlock()
	if open, err := r.unclosed(ctx, run); err != nil || !open {
		return err
	}
	p, ok := s.Target(ctx)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, lateWait+closeBudget)
	defer cancel()
	screen, err := p.Styled(ctx)
	if err != nil || !PageOpen(screen) {
		return err
	}
	if err := r.close(ctx, p, progress{opened: true, sent: noneSent}); err != nil {
		return err
	}
	return r.confirmClosed(ctx, run)
}

func idleScreen(styled string) (int, bool) {
	plain := composer.StripANSI(styled)
	if composer.BoxStateFor("codex", styled) != composer.BoxEmpty || tuiprompts.AwaitsMenuChoice(plain) || strings.Contains(plain, "esc to int") {
		return 0, false
	}
	count, seen := codexstatus.WarningCount(plain)
	return count, seen
}

func composerTail(styled string) string {
	lines := composer.Lines(styled)
	at, ok := composer.CodexComposerRow(lines)
	if !ok {
		return ""
	}
	return composer.StripANSI(strings.Join(lines[at:], "\n"))
}

func screenWidth(styled string) int {
	width := 0
	for _, line := range composer.Lines(composer.StripANSI(styled)) {
		width = max(width, utf8.RuneCountInString(line))
	}
	return width
}

type Session struct {
	TryLock func() (unlock func(), ok bool)
	Target  func(ctx context.Context) (Pane, bool)
	Store   func(ctx context.Context, entries []string) error
}

func (r *Reader) Run(ctx context.Context, run string, s Session) error {
	unlock, ok := s.TryLock()
	if !ok {
		return nil
	}
	defer unlock()
	p, ok := s.Target(ctx)
	if !ok {
		return nil
	}
	entries, err := r.Read(ctx, p, run)
	if errors.Is(err, ErrNotReady) {
		return nil
	}
	return errors.Join(err, s.Store(context.WithoutCancel(ctx), entries))
}

func (r *Reader) Read(ctx context.Context, p Pane, run string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, readBudget)
	defer cancel()
	before, err := p.Styled(ctx)
	if err != nil {
		return nil, err
	}
	count, ok := idleScreen(before)
	if !ok || count == 0 || screenWidth(before) < minWidth {
		return nil, ErrNotReady
	}
	if err := r.Sleep(ctx, typingWait); err != nil {
		return nil, err
	}
	after, err := p.Styled(ctx)
	if err != nil {
		return nil, err
	}
	if again, ok := idleScreen(after); !ok || again != count || composerTail(before) != composerTail(after) {
		return nil, ErrNotReady
	}
	width := screenWidth(before) - pageMargins
	if claimed, err := r.claim(ctx, run, count); err != nil || !claimed {
		return nil, errors.Join(err, ErrNotReady)
	}
	state := progress{sent: noneSent}
	var entries []string
	readErr := p.Key(ctx, "f2")
	if readErr != nil {
		readErr = fmt.Errorf("open the warnings page: %w", readErr)
	} else {
		entries, readErr = r.walk(ctx, p, width, &state)
	}
	closeCtx, done := context.WithTimeout(context.WithoutCancel(ctx), lateWait+closeBudget)
	defer done()
	closeErr := r.close(closeCtx, p, state)
	if closeErr == nil {
		closeErr = r.confirmClosed(ctx, run)
	}
	return entries, errors.Join(readErr, closeErr)
}

const noneSent = 0

type progress struct {
	opened bool
	sent   int
}

func (r *Reader) await(ctx context.Context, p Pane, wait time.Duration, want func(page, bool, string) bool) (page, bool, error) {
	for waited := time.Duration(0); ; waited += poll {
		if err := r.Sleep(ctx, poll); err != nil {
			return page{}, false, err
		}
		screen, err := p.Styled(ctx)
		if err != nil {
			return page{}, false, err
		}
		pg, open := parsePage(screen)
		if want(pg, open, screen) {
			return pg, true, nil
		}
		if waited >= wait {
			return pg, false, nil
		}
	}
}

func (r *Reader) walk(ctx context.Context, p Pane, width int, state *progress) ([]string, error) {
	at := func(i, total int) func(page, bool, string) bool {
		return func(pg page, open bool, _ string) bool {
			return open && pg.index == i && (total == 0 || pg.total == total)
		}
	}
	pg, ok, err := r.await(ctx, p, openWait, at(1, 0))
	if err != nil || !ok {
		return nil, errors.Join(err, errors.New("the first warnings page did not appear"))
	}
	total := pg.total
	state.opened = true
	var out []string
	for i := 1; ; i++ {
		lines := append([]string(nil), pg.body...)
		for n := 0; pg.full() && n < maxScroll; n++ {
			if err := p.Key(ctx, "down"); err != nil {
				return out, err
			}
			last := pg
			next, moved, err := r.await(ctx, p, scrollWait, func(x page, open bool, _ string) bool {
				return open && x.index == i && !x.same(last)
			})
			if err != nil {
				return out, err
			}
			if !moved {
				break
			}
			pg = next
			lines = append(lines, pg.body[len(pg.body)-1])
		}
		text := joinWrapped(lines, width)
		if strings.HasPrefix(text, "Heads up, ") {
			text = strings.Join(strings.Fields(text), " ")
		}
		if text != "" {
			out = append(out, text)
		}
		if i == total {
			return out, nil
		}
		state.sent = i
		if err := p.Key(ctx, "k"); err != nil {
			return out, err
		}
		if pg, ok, err = r.await(ctx, p, stepWait, at(i+1, total)); err != nil || !ok {
			return out, errors.Join(err, fmt.Errorf("warning %d of %d did not appear", i+1, total))
		}
	}
}

func (r *Reader) close(ctx context.Context, p Pane, state progress) error {
	seen, sent := state.opened, state.sent
	for presses := 0; ; presses++ {
		pg, settled, err := r.await(ctx, p, lateWait, func(x page, open bool, screen string) bool {
			if open {
				seen = true
				return x.index != sent
			}
			return seen && composer.BoxStateFor("codex", screen) == composer.BoxEmpty
		})
		if err != nil || !settled {
			return errors.Join(err, errStuck)
		}
		if pg.total == 0 {
			return nil
		}
		if presses > pg.total {
			return errStuck
		}
		if err := p.Key(ctx, "k"); err != nil {
			return errors.Join(err, errStuck)
		}
		sent = pg.index
	}
}
