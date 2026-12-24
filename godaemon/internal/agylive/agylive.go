package agylive

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agy/statusline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
)

const (
	BannerLines   uint32 = 1000
	BannerTries          = 20
	compactionCap uint64 = 1_048_576
)

func ParseFooter(screen string) (string, bool) { return runaux.AgyFooterModel(screen) }

func isDigit(c rune) bool { return c >= '0' && c <= '9' }

func isAlnum(c rune) bool { return c < 128 && (unicode.IsLetter(c) || unicode.IsDigit(c)) }

func ParseBanner(scrollback string) (string, bool) {
	var b strings.Builder
	for _, l := range strings.Split(strings.TrimSuffix(scrollback, "\n"), "\n") {
		b.WriteString(strings.TrimSpace(strings.TrimSuffix(l, "\r")))
	}
	joined := b.String()
	at, n := -1, 0
	for _, m := range []string{"Antigravity CLI", "AntigravityCLI"} {
		if i := strings.LastIndex(joined, m); i >= 0 && i > at {
			at, n = i, len(m)
		}
	}
	if at < 0 {
		return "", false
	}
	rest := joined[at+n:]
	if t := strings.TrimLeftFunc(rest, unicode.IsSpace); t == "" || !isDigit(rune(t[0])) {
		return "", false
	}
	window := []rune(rest)
	if len(window) > 300 {
		window = window[:300]
	}
	w := string(window)
	g := strings.Index(w, "Gemini")
	if g < 0 {
		return "", false
	}
	tail := w[g+len("Gemini"):]
	closeAt := strings.Index(tail, ")")
	if closeAt < 0 {
		return "", false
	}
	name, effort, ok := strings.Cut(tail[:closeAt], "(")
	if !ok {
		return "", false
	}
	var words []string
	var cur []rune
	for _, c := range name {
		boundary := len(cur) > 0 && isDigit(cur[len(cur)-1]) != isDigit(c) && c != '.' && cur[len(cur)-1] != '.'
		if unicode.IsSpace(c) || boundary {
			if len(cur) > 0 {
				words = append(words, string(cur))
				cur = nil
			}
			if unicode.IsSpace(c) {
				continue
			}
		}
		if !(isAlnum(c) || c == '.') {
			return "", false
		}
		cur = append(cur, c)
	}
	if len(cur) > 0 {
		words = append(words, string(cur))
	}
	effort = strings.TrimSpace(effort)
	if len(words) == 0 || effort == "" || strings.IndexFunc(effort, func(c rune) bool { return !isAlnum(c) }) >= 0 {
		return "", false
	}
	slug := strings.ToLower("gemini-" + strings.Join(words, "-") + "-" + effort)
	if !runaux.AgyModelAllowed(slug) {
		return "", false
	}
	return slug, true
}

type Banners struct {
	mu    sync.Mutex
	tried map[string]int
}

func NewBanners() *Banners { return &Banners{tried: map[string]int{}} }

func (b *Banners) Try(runID string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.tried[runID]++
	return b.tried[runID] <= BannerTries
}

func (b *Banners) RetainRuns(active []string) {
	keep := map[string]bool{}
	for _, id := range active {
		keep[id] = true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for id := range b.tried {
		if !keep[id] {
			delete(b.tried, id)
		}
	}
}

func moved(seen string, child bool, cur *string) (string, bool) {
	if (child || cur != nil) && (cur == nil || *cur != seen) {
		return seen, true
	}
	return "", false
}

type Compactor interface {
	Update(runID string, statusJSON *string, screen string, sizeFallback uint64) (string, bool)
	Unapply(runID string)
}

type Deps interface {
	Run(ctx context.Context, runID string) (*db.Run, error)
	Bot(ctx context.Context, botID string) (*db.Bot, error)
	FollowChildModel(ctx context.Context, botID, model string) error
	WriteRuntimeModel(ctx context.Context, runID, model string) error
	WriteStatusJSON(ctx context.Context, runID, statusJSON string) error
	EmitBotStatus(ctx context.Context, botID string)
}

type SyncDeps interface {
	Deps
	LockBot(ctx context.Context, botID string) (unlock func(), err error)
	ActiveRunID(ctx context.Context, botID string) (string, bool)
	Read(ctx context.Context, runID, paneID, source string, lines uint32) (string, bool)
}

type Live struct {
	Compactions Compactor
	Banners     *Banners
}

func (l *Live) CorrectRuntimeFromScreen(ctx context.Context, d Deps, runID, screen string) bool {
	compacted := l.applyCompaction(ctx, d, runID, screen)
	seen, ok := ParseFooter(screen)
	if !ok {
		return compacted
	}
	return Record(ctx, d, runID, seen) || compacted
}

func (l *Live) applyCompaction(ctx context.Context, d Deps, runID, screen string) bool {
	run, err := d.Run(ctx, runID)
	if err != nil || run == nil {
		return false
	}
	bot, err := d.Bot(ctx, run.BotID)
	if err != nil || bot == nil || bot.Kind != "agy" {
		return false
	}
	next, ok := l.Compactions.Update(runID, run.StatusJSON, screen, compactionCap)
	if !ok {
		return false
	}
	if d.WriteStatusJSON(ctx, runID, next) != nil {
		l.Compactions.Unapply(runID)
		return false
	}
	d.EmitBotStatus(ctx, bot.ID)
	return true
}

func Record(ctx context.Context, d Deps, runID, seen string) bool {
	run, err := d.Run(ctx, runID)
	if err != nil || run == nil {
		return false
	}
	bot, err := d.Bot(ctx, run.BotID)
	if err != nil || bot == nil {
		return false
	}
	child := bot.ManagedBy == "child"
	model, ok := moved(seen, child, run.RuntimeModel)
	if !ok {
		return false
	}
	if child {
		if err := d.FollowChildModel(ctx, bot.ID, model); err != nil {
			slog.Warn("could not follow the agy model in the child's settings, retrying next sweep", "run", runID, "bot", bot.Name, "error", err)
			return false
		}
	}
	if err := d.WriteRuntimeModel(ctx, runID, model); err != nil {
		slog.Warn("could not record the agy runtime model, retrying next sweep", "run", runID, "bot", bot.Name, "error", err)
		return false
	}
	slog.Info("agy runtime corrected", "run", runID, "bot", bot.Name, "model", model, "child", child)
	d.EmitBotStatus(ctx, bot.ID)
	return true
}

func (l *Live) SyncRuntime(ctx context.Context, d SyncDeps, botID, runID, paneID, hint string) {
	run, err := d.Run(ctx, runID)
	if err != nil || run == nil || run.PaneID == nil || *run.PaneID != paneID {
		return
	}
	l.applyCompaction(ctx, d, runID, hint)
	if statusline.HasStatusline(run.StatusJSON) && run.RuntimeModel != nil {
		return
	}
	bot, err := d.Bot(ctx, botID)
	child := err == nil && bot != nil && bot.ManagedBy == "child"
	seen, ok := ParseFooter(hint)
	if !ok {
		if child && run.RuntimeModel == nil && l.Banners.Try(runID) {
			text, ok := d.Read(ctx, runID, paneID, "recent", BannerLines)
			if !ok {
				return
			}
			if seen, ok := ParseBanner(text); ok {
				unlock, err := d.LockBot(ctx, botID)
				if err != nil {
					return
				}
				defer unlock()
				if id, ok := d.ActiveRunID(ctx, botID); ok && id == runID {
					Record(ctx, d, runID, seen)
				}
			}
		}
		return
	}
	if _, ok := moved(seen, child, run.RuntimeModel); !ok {
		return
	}
	unlock, err := d.LockBot(ctx, botID)
	if err != nil {
		return
	}
	defer unlock()
	if id, ok := d.ActiveRunID(ctx, botID); !ok || id != runID {
		return
	}
	text, ok := d.Read(ctx, runID, paneID, "visible", 60)
	if !ok {
		return
	}
	l.CorrectRuntimeFromScreen(ctx, d, runID, text)
}
