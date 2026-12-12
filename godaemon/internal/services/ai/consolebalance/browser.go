package consolebalance

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rustio"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/utf8lossy"
)

const (
	browserSession = "agm-console-balance"
	billingURL     = "https://platform.claude.com/settings/billing"
	totalBudget    = 60 * time.Second
	closeBudget    = 15 * time.Second
	pollEvery      = 3 * time.Second
	maxPolls       = 8
	postCloseWait  = 3 * time.Second
	openRetryEvery = 2 * time.Second
	openRetries    = 2
	maxLinkHops    = 16
	notInstalled   = "am-console-balance: agent-browser not found"
)

type browser struct {
	s       *Service
	exe     string
	path    string
	started ports.MonoTime
}

func parentDir(path string) string {
	at := strings.LastIndexByte(path, '/')
	if at == 0 {
		return "/"
	}
	return path[:max(at, 0)]
}

func (s *Service) newBrowser(ctx context.Context) *browser {
	b := &browser{s: s, exe: filepath.Join(os.Getenv("HOME"), ".local", "bin", "agent-browser"), started: s.Clock.MonoNow()}
	if _, err := s.Files.Stat(ctx, b.exe); err != nil {
		b.exe = "agent-browser"
	}
	var dirs []string
	add := func(dir string) {
		if !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	current := b.exe
	for range maxLinkHops + 1 {
		dir := parentDir(current)
		if dir == "" {
			break
		}
		add(dir)
		next, err := s.Files.Readlink(ctx, current)
		if err != nil {
			break
		}
		if !filepath.IsAbs(next) {
			next = dir + "/" + next
		}
		current = next
	}
	if len(dirs) == 0 || slices.ContainsFunc(dirs, func(dir string) bool { return strings.Contains(dir, ":") }) {
		return b
	}
	if inherited, ok := os.LookupEnv("PATH"); ok {
		for _, dir := range strings.Split(inherited, ":") {
			add(dir)
		}
	}
	b.path = strings.Join(dirs, ":")
	return b
}

func (b *browser) remaining() time.Duration {
	return max(totalBudget-b.s.Clock.Since(b.started), time.Second)
}

func (b *browser) expired() bool { return b.s.Clock.Since(b.started) >= totalBudget }

func (b *browser) run(ctx context.Context, timeout time.Duration, args ...string) (string, error) {
	exe := hosts.SHQuote(b.exe)
	var script strings.Builder
	if b.path != "" {
		script.WriteString("PATH=" + hosts.SHQuote(b.path) + "; export PATH; ")
	}
	script.WriteString("command -v " + exe + " >/dev/null 2>&1 || { echo " + hosts.SHQuote(notInstalled) + " >&2; exit 127; }; exec " + exe)
	for _, arg := range append([]string{"--session", browserSession}, args...) {
		script.WriteString(" " + hosts.SHQuote(arg))
	}
	res, err := b.s.Exec.Exec(ports.WithExecBudget(ctx, timeout), b.s.Fence, script.String(), nil)
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "", errors.New("agent-browser timed out")
	case err != nil:
		return "", fmt.Errorf("agent-browser spawn failed: %w", err)
	case res.ExitCode == 127 && strings.TrimSpace(res.Stderr) == notInstalled:
		return "", errors.New("agent-browser spawn failed: No such file or directory (os error 2)")
	case res.ExitCode != 0:
		first, _, _ := strings.Cut(utf8lossy.String([]byte(res.Stderr)), "\n")
		if r := []rune(strings.TrimSuffix(first, "\r")); len(r) > 0 {
			first = string(r[:min(len(r), 160)])
		}
		return "", fmt.Errorf("agent-browser exited %d: %s", res.ExitCode, first)
	}
	return utf8lossy.String([]byte(res.Stdout)), nil
}

func (b *browser) close(ctx context.Context) error {
	_, err := b.run(ctx, closeBudget, "close")
	return err
}

func (s *Service) fetchClaude(ctx context.Context, t target) snapshot {
	b := s.newBrowser(ctx)
	b.cleanStale(ctx, t.statePath)
	_ = b.close(ctx)
	page, outcome, err := b.read(ctx, t.statePath)
	if closeErr := b.close(context.WithoutCancel(ctx)); closeErr != nil {
		slog.Warn("claude console balance: close failed", "error", closeErr)
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeBudget)
	defer cancel()
	_ = s.Files.Remove(cleanupCtx, stateTempPath(t.statePath))
	switch {
	case err != nil:
		return snapshot{status: statusError, reason: err.Error()}
	case outcome == parseLoggedOut:
		return snapshot{status: statusLoggedOut}
	case outcome == parseFailed:
		return snapshot{status: statusParseFailed}
	}
	return snapshot{status: statusOK, data: map[string]any{
		"purchased_usd": page.purchased, "promotional_usd": page.promotional, "total_usd": page.purchased + page.promotional, "promotions": page.promotions,
	}}
}

func (b *browser) read(ctx context.Context, statePath string) (billing, parseOutcome, error) {
	if err := b.s.Clock.Sleep(ctx, min(postCloseWait, b.remaining())); err != nil {
		return billing{}, parseFailed, err
	}
	for attempt := 0; ; attempt++ {
		_, err := b.run(ctx, b.remaining(), "--state", statePath, "open", billingURL)
		if err == nil {
			break
		}
		if attempt >= openRetries || !strings.Contains(err.Error(), "Failed to connect") || b.expired() {
			return billing{}, parseFailed, err
		}
		if err := b.s.Clock.Sleep(ctx, min(openRetryEvery, b.remaining())); err != nil {
			return billing{}, parseFailed, err
		}
	}
	for range maxPolls {
		if b.expired() {
			return billing{}, parseFailed, errors.New("timed out waiting for billing page")
		}
		if err := b.s.Clock.Sleep(ctx, min(pollEvery, b.remaining())); err != nil {
			return billing{}, parseFailed, err
		}
		text, err := b.run(ctx, b.remaining(), "get", "text", "body")
		if err != nil {
			return billing{}, parseFailed, err
		}
		page, outcome := parseBilling(text)
		if outcome == parseFailed {
			continue
		}
		if outcome == parseOK {
			if err := b.saveState(ctx, statePath); err != nil {
				slog.Warn("claude console balance: state write-back skipped", "error", err)
			}
		}
		return page, outcome, nil
	}
	return billing{}, parseFailed, nil
}

func stateTempPath(statePath string) string {
	return filepath.Join(filepath.Dir(statePath), fmt.Sprintf(".%s.tmp%d", filepath.Base(statePath), os.Getpid()))
}

func (b *browser) cleanStale(ctx context.Context, statePath string) {
	dir := filepath.Dir(statePath)
	prefix := "." + filepath.Base(statePath) + ".tmp"
	own := filepath.Base(stateTempPath(statePath))
	entries, err := b.s.Files.ReadDir(ctx, dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		suffix, ok := strings.CutPrefix(name, prefix)
		if !ok || name == own || suffix == "" || strings.Trim(suffix, "0123456789") != "" {
			continue
		}
		info, err := entry.Info()
		if err == nil && info.Mode().IsRegular() {
			_ = b.s.Files.Remove(ctx, filepath.Join(dir, name))
		}
	}
}

func (b *browser) saveState(ctx context.Context, statePath string) (err error) {
	files := b.s.Files
	tmp := stateTempPath(statePath)
	defer func() {
		if err != nil {
			_ = files.Remove(context.WithoutCancel(ctx), tmp)
		}
	}()
	if err := files.WriteFileAtomic(ctx, tmp, nil, 0o600); err != nil {
		return errors.New("create tmp: " + rustio.Format(err))
	}
	if _, err := b.run(ctx, b.remaining(), "state", "save", tmp); err != nil {
		return err
	}
	raw, err := files.ReadFile(ctx, tmp, 0)
	if err != nil {
		return errors.New("read saved state: " + rustio.Format(err))
	}
	if !utf8.Valid(raw) {
		return errors.New("read saved state: stream did not contain valid UTF-8")
	}
	var state any
	if serdejson.Unmarshal(raw, &state) != nil {
		return errors.New("saved state is not JSON")
	}
	doc, _ := state.(map[string]any)
	if cookies, _ := doc["cookies"].([]any); len(cookies) == 0 {
		return errors.New("saved state has no cookies")
	}
	if err := files.Chmod(ctx, tmp, 0o600); err != nil {
		return errors.New("chmod: " + rustio.Format(err))
	}
	if err := files.Rename(ctx, tmp, statePath); err != nil {
		return errors.New("rename: " + rustio.Format(err))
	}
	return nil
}
