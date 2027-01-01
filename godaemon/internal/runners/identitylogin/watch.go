package identitylogin

import (
	"context"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/hostshell"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	watchPoll               = time.Second
	watchDeadline           = 15 * time.Minute
	watchStartup            = 12 * time.Second
	agyLoginRecheckEvery    = 10 * time.Second
	goneChecks              = 180
	reasonLoggedOut         = "剛剛在這台主機登出（重驗問不出來時照登出算）"
	reasonUnknownAfterLogin = "剛在 Windows 完成登入（本機無法自動重驗，改為狀態未知）"
)

type watched struct {
	host      string
	identity  string
	kind      string
	shell     hostshell.Shell
	logout    bool
	fence     ports.HostFence
	credFile  string
	startedAt time.Time
}

func credentialFilePath(kind string, env map[string]string, home string) string {
	switch kind {
	case claudeKind:
		if dir := strings.TrimSpace(env["CLAUDE_CONFIG_DIR"]); dir != "" {
			return filepath.Join(dir, ".credentials.json")
		}
		if home != "" {
			return filepath.Join(home, ".claude", ".credentials.json")
		}
	case "codex":
		if dir := strings.TrimSpace(env["CODEX_HOME"]); dir != "" {
			return filepath.Join(dir, "auth.json")
		}
		if home != "" {
			return filepath.Join(home, ".codex", "auth.json")
		}
	case "grok":
		if dir := strings.TrimSpace(env["GROK_HOME"]); dir != "" {
			return filepath.Join(dir, "auth.json")
		}
		if home != "" {
			return filepath.Join(home, ".grok", "auth.json")
		}
	case agyKind:
		if dir := strings.TrimSpace(env["HOME"]); dir != "" {
			return filepath.Join(dir, filepath.FromSlash(tools.AgyTokenRelPath))
		}
		if home != "" {
			return filepath.Join(home, filepath.FromSlash(tools.AgyTokenRelPath))
		}
	case museKind:
		if dir := strings.TrimSpace(env["XDG_CONFIG_HOME"]); dir != "" {
			return filepath.Join(dir, "muse", "auth.json")
		}
		if home != "" {
			return filepath.Join(home, ".config", "muse", "auth.json")
		}
	}
	return ""
}

func (s *Service) credentialWrittenAfter(path string, since time.Time) bool {
	if path == "" || since.IsZero() {
		return false
	}
	st, err := s.d.Stat(path)
	if err != nil || st.IsDir() {
		return false
	}
	return !st.ModTime().Before(since)
}

func (s *Service) current(ctx context.Context, fence ports.HostFence) bool {
	ok, err := s.d.Hosts.IsCurrent(ctx, fence)
	return err == nil && ok
}

func runsCLI(procs []ports.HerdrProcessInfo, kind string) bool {
	return slices.ContainsFunc(procs, func(p ports.HerdrProcessInfo) bool {
		return tools.ProcessMatchesCLI(p, kind)
	})
}

func (s *Service) watch(w watched) {
	ctx := s.d.Lifetime
	started := s.d.Now()
	nextAgyCheck := started.Add(agyLoginRecheckEvery)
	sawCLI, agyLoggedIn := false, false
	paneID := w.shell.PaneID
	for {
		if !s.d.Sleep(ctx, watchPoll) {
			return
		}
		if !s.current(ctx, w.fence) {
			slog.Info("host was reconnected/reconfigured; login watcher gives up on the old connection", "host", w.host, "pane_id", paneID, "identity", w.identity)
			return
		}
		now := s.d.Now()
		active := sawCLI
		if procs, err := s.d.Herdr.PaneProcessInfo(ctx, w.fence, ports.SessionID(w.shell.HerdrSession), paneID); err == nil {
			active = runsCLI(procs, w.kind)
		}
		sawCLI = sawCLI || active
		ended := (sawCLI && !active) || (!sawCLI && !now.Before(started.Add(watchStartup)))
		if ended || !now.Before(started.Add(watchDeadline)) {
			s.finish(ctx, w, sawCLI && !active)
			return
		}
		if w.kind == agyKind && !w.logout && active {
			s.d.Assist.AgyAssistTick(ctx, w.host, paneID, agyLoggedIn)
		}
		if tools.AgyLoginRecheckDue(w.kind, w.logout, agyLoggedIn, active, now, nextAgyCheck) {
			nextAgyCheck = now.Add(agyLoginRecheckEvery)
			if in := s.d.Recheck.Recheck(ctx, w.host, w.identity, w.fence); in != nil && *in {
				agyLoggedIn = true
				s.d.Prompts.ClearAndPush(ctx, w.host, w.identity)
			}
		}
	}
}

func (s *Service) finish(ctx context.Context, w watched, cleanExit bool) {
	after := s.d.Recheck.Recheck(ctx, w.host, w.identity, w.fence)
	if !w.logout && after != nil && *after {
		s.d.Prompts.ClearAndPush(ctx, w.host, w.identity)
	}
	if !w.logout && after == nil && cleanExit && localPowerShell && w.host == tools.LocalHost && w.identity != "" &&
		s.credentialWrittenAfter(w.credFile, w.startedAt) &&
		s.d.Tools.ClearLoggedOut(ctx, w.host, w.identity, reasonUnknownAfterLogin, w.fence) {
		s.d.HostChanged(ctx, w.fence)
	}
	if w.logout && !tools.LogoutResult(after) && s.d.Tools.RecordLoggedOut(ctx, w.host, w.identity, reasonLoggedOut, w.fence) {
		s.d.HostChanged(ctx, w.fence)
	}
	if s.current(ctx, w.fence) {
		_ = s.d.Shells.Close(ctx, w.host, w.shell.PaneID)
	}
}

func (s *Service) detectWhenGone(host, paneID string) {
	ctx := s.d.Lifetime
	for range goneChecks {
		if !s.d.Sleep(ctx, watchPoll) {
			return
		}
		fence, session, err := s.d.Clients.ClientFor(ctx, host)
		if err != nil {
			break
		}
		if _, err := s.d.Herdr.PaneProcessInfo(ctx, fence, session, paneID); err != nil {
			break
		}
	}
	if ctx.Err() == nil {
		s.d.Detect(host)
	}
}
