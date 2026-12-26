package codexwarnings

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexstatus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/tuiprompts"
)

const (
	readBudget  = 4 * time.Second
	closeBudget = 3 * time.Second
	openWait    = 1500 * time.Millisecond
	stepWait    = 600 * time.Millisecond
	scrollWait  = 250 * time.Millisecond
	typingWait  = 400 * time.Millisecond
	poll        = 50 * time.Millisecond
	maxScroll   = 40
	pageMargins = 4
)

var (
	ErrNotReady = errors.New("the pane is not an idle empty composer")
	errStuck    = errors.New("the warnings page did not close")
)

type Pane interface {
	Styled(ctx context.Context) (string, error)
	Key(ctx context.Context, key string) error
}

type Reader struct {
	Sleep func(context.Context, time.Duration) error

	mu   sync.Mutex
	seen map[string]attempted
}

type attempted struct {
	run   string
	count int
}

func (r *Reader) Due(bot, run string, count int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seen == nil {
		r.seen = map[string]attempted{}
	}
	a := r.seen[bot]
	if a.run != run {
		a = attempted{run: run}
	}
	a.count = min(a.count, count)
	r.seen[bot] = a
	return count > a.count
}

func (r *Reader) claim(bot, run string, count int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seen == nil {
		r.seen = map[string]attempted{}
	}
	if a := r.seen[bot]; a.run == run && count <= a.count {
		return false
	}
	r.seen[bot] = attempted{run: run, count: count}
	return true
}

func idleScreen(styled string) (int, bool) {
	plain := composer.StripANSI(styled)
	if composer.BoxStateFor("codex", styled) != composer.BoxEmpty || tuiprompts.AwaitsMenuChoice(plain) || strings.Contains(plain, "esc to interrupt") {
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

func (r *Reader) Run(ctx context.Context, bot, run string, s Session) error {
	unlock, ok := s.TryLock()
	if !ok {
		return nil
	}
	defer unlock()
	p, ok := s.Target(ctx)
	if !ok {
		return nil
	}
	entries, err := r.Read(ctx, p, bot, run)
	if errors.Is(err, ErrNotReady) {
		return nil
	}
	return errors.Join(err, s.Store(context.WithoutCancel(ctx), entries))
}

func (r *Reader) Read(ctx context.Context, p Pane, bot, run string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, readBudget)
	defer cancel()
	before, err := p.Styled(ctx)
	if err != nil {
		return nil, err
	}
	count, ok := idleScreen(before)
	if !ok || count == 0 {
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
	if !r.claim(bot, run, count) {
		return nil, ErrNotReady
	}
	if err := p.Key(ctx, "f2"); err != nil {
		return nil, fmt.Errorf("open the warnings page: %w", err)
	}
	entries, readErr := r.walk(ctx, p, width)
	closeCtx, done := context.WithTimeout(context.WithoutCancel(ctx), closeBudget)
	defer done()
	return entries, errors.Join(readErr, r.close(closeCtx, p))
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

func (r *Reader) walk(ctx context.Context, p Pane, width int) ([]string, error) {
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
		if err := p.Key(ctx, "k"); err != nil {
			return out, err
		}
		if pg, ok, err = r.await(ctx, p, stepWait, at(i+1, total)); err != nil || !ok {
			return out, errors.Join(err, fmt.Errorf("warning %d of %d did not appear", i+1, total))
		}
	}
}

func (r *Reader) close(ctx context.Context, p Pane) error {
	back := func(_ page, open bool, screen string) bool {
		return !open && composer.BoxStateFor("codex", screen) == composer.BoxEmpty
	}
	screen, err := p.Styled(ctx)
	if err != nil {
		return err
	}
	pg, open := parsePage(screen)
	for n := 0; open && n <= pg.total; n++ {
		if err := p.Key(ctx, "k"); err != nil {
			return err
		}
		last := pg
		if _, _, err := r.await(ctx, p, stepWait, func(x page, stillOpen bool, _ string) bool { return !stillOpen || x.index != last.index }); err != nil {
			return err
		}
		if screen, err = p.Styled(ctx); err != nil {
			return err
		}
		if pg, open = parsePage(screen); open && pg.index == last.index && pg.index < pg.total {
			break
		}
	}
	if open {
		if err := p.Key(ctx, "escape"); err != nil {
			return err
		}
	}
	if _, ok, err := r.await(ctx, p, stepWait, back); err != nil || !ok {
		return errors.Join(err, errStuck)
	}
	return nil
}
