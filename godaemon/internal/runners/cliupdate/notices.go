package cliupdate

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/updatewatch"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/upstreamupdate"
)

const (
	markInstalledRetryInitial = time.Second
	markInstalledRetryMax     = 60 * time.Second
)

type noticeText struct {
	prefix         string
	pendingFrom    func(notice string) (string, bool)
	pendingTo      func(notice string) (string, bool)
	installedText  func(disk, running string) (string, bool)
	runningVersion func(run db.Run) (string, bool)
}

func noticeTextOf(kind string) (noticeText, bool) {
	switch kind {
	case "codex":
		return noticeText{codexupdate.NoticePrefix, codexupdate.PendingFrom, codexupdate.PendingTo, codexupdate.InstalledText,
			func(run db.Run) (string, bool) { return codexupdate.RunningVersionOf(run.ID) }}, true
	case "claude":
		return noticeText{upstreamupdate.ClaudeNoticePrefix, upstreamupdate.ClaudePendingFrom, upstreamupdate.ClaudePendingTo,
			func(disk, running string) (string, bool) {
				return upstreamupdate.ClaudeInstalledText(disk, running), true
			},
			func(run db.Run) (string, bool) { return updatewatch.RunningVersion(run.StatusJSON) }}, true
	}
	return noticeText{}, false
}

func (s *Service) pendingNoticeTarget(kind, notice string) (string, bool) {
	n, ok := noticeTextOf(kind)
	if !ok {
		return "", false
	}
	return n.pendingTo(notice)
}

func (s *Service) activeRuns(ctx context.Context) ([]db.Run, error) {
	var runs []db.Run
	err := s.d.Store.Read(func(q db.CoreConn) error {
		var err error
		runs, err = db.AllActiveRuns(ctx, q)
		return err
	})
	return runs, err
}

func (s *Service) bot(ctx context.Context, id string) (*db.Bot, error) {
	var bot *db.Bot
	err := s.d.Store.Read(func(q db.CoreConn) error {
		var err error
		bot, err = db.Fetch[db.Bot](ctx, q, id)
		return err
	})
	return bot, err
}

func (s *Service) botHost(ctx context.Context, id string) (string, error) {
	host := ""
	err := s.d.Store.Read(func(q db.CoreConn) error {
		var err error
		host, err = db.BotHost(ctx, q, id)
		return err
	})
	return host, err
}

type pendingRun struct {
	run    db.Run
	notice string
}

func (s *Service) pendingRuns(ctx context.Context, host, kind string) ([]pendingRun, error) {
	runs, err := s.activeRuns(ctx)
	if err != nil {
		return nil, fmt.Errorf("enumerate active runs: %w", err)
	}
	var out []pendingRun
	for _, run := range runs {
		if run.UpdateNotice == nil {
			continue
		}
		if _, ok := s.pendingNoticeTarget(kind, *run.UpdateNotice); !ok {
			continue
		}
		bot, err := s.bot(ctx, run.BotID)
		if err != nil {
			return nil, fmt.Errorf("read bot %s: %w", run.BotID, err)
		}
		if bot == nil || bot.Kind != kind {
			continue
		}
		botHost, err := s.botHost(ctx, run.BotID)
		if err != nil {
			return nil, fmt.Errorf("read host for bot %s: %w", run.BotID, err)
		}
		if botHost == host {
			out = append(out, pendingRun{run: run, notice: *run.UpdateNotice})
		}
	}
	return out, nil
}

func (s *Service) pendingTarget(ctx context.Context, host string) (*string, error) {
	runs, err := s.pendingRuns(ctx, host, "codex")
	if err != nil {
		return nil, err
	}
	var best *string
	for _, p := range runs {
		if t, ok := s.pendingNoticeTarget("codex", p.notice); ok && (best == nil || compareVersions(t, *best) >= 0) {
			best = &t
		}
	}
	return best, nil
}

func (s *Service) noticeNeedsThisInstall(kind, notice, after string) bool {
	n, ok := noticeTextOf(kind)
	if !ok || !strings.HasPrefix(notice, n.prefix) {
		return false
	}
	if strings.Contains(notice, "需安裝") {
		target, ok := n.pendingTo(notice)
		return !ok || !parses(target) || !parses(after) || compareVersions(target, after) <= 0
	}
	if strings.Contains(notice, "已安裝") {
		versions := noticeVersions(notice)
		return len(versions) == 0 || !parses(after) || compareVersions(versions[0], after) < 0
	}
	return false
}

func (s *Service) alreadyDurable(ctx context.Context, host, kind, runID, after string) (bool, error) {
	var run *db.Run
	err := s.d.Store.Read(func(q db.CoreConn) error {
		var err error
		run, err = db.Fetch[db.Run](ctx, q, runID)
		return err
	})
	if err != nil {
		return false, err
	}
	if run == nil || (run.State != "starting" && run.State != "running" && run.State != "stopping") {
		return true, nil
	}
	bot, err := s.bot(ctx, run.BotID)
	if err != nil {
		return false, err
	}
	if bot == nil || bot.Kind != kind {
		return true, nil
	}
	botHost, err := s.botHost(ctx, run.BotID)
	if err != nil {
		return false, err
	}
	if botHost != host || run.UpdateNotice == nil {
		return true, nil
	}
	notice := *run.UpdateNotice
	n, ok := noticeTextOf(kind)
	if !ok || !strings.HasPrefix(notice, n.prefix) {
		return true, nil
	}
	if strings.Contains(notice, "需安裝") {
		target, ok := n.pendingTo(notice)
		if !ok || !parses(target) {
			return false, fmt.Errorf("active %s run %s still has an unreadable install notice after a lost CAS", kind, runID)
		}
		if !parses(after) {
			return false, fmt.Errorf("installed %s version %q is not parseable after a lost CAS", kind, after)
		}
		return compareVersions(target, after) > 0, nil
	}
	if strings.Contains(notice, "已安裝") {
		versions := noticeVersions(notice)
		if len(versions) == 0 {
			return false, fmt.Errorf("active %s run %s has an unreadable installed notice after a lost CAS", kind, runID)
		}
		if !parses(after) {
			return false, fmt.Errorf("installed %s version %q is not parseable after a lost CAS", kind, after)
		}
		return compareVersions(versions[0], after) >= 0, nil
	}
	return true, nil
}

func (s *Service) runningBefore(n noticeText, run db.Run, notice, before string) string {
	if v, ok := n.runningVersion(run); ok {
		return v
	}
	if v, ok := n.pendingFrom(notice); ok {
		return v
	}
	if versions := noticeVersions(notice); len(versions) > 1 {
		return versions[1]
	}
	return before
}

func (s *Service) installedNotice(n noticeText, kind, runID, running, after string) (text *string, skip bool, err error) {
	behind := !atLeast(running, after)
	if kind == "claude" {
		if !behind {
			return nil, false, nil
		}
		t, ok := n.installedText(after, running)
		if !ok {
			return nil, false, fmt.Errorf("could not prove %s run %s no longer needs install notice transition", kind, runID)
		}
		return &t, false, nil
	}
	if t, ok := n.installedText(after, running); ok {
		return &t, false, nil
	}
	if !behind {
		return nil, true, nil
	}
	return nil, false, fmt.Errorf("could not prove %s run %s no longer needs install notice transition", kind, runID)
}

func (s *Service) markInstalled(ctx context.Context, host, kind, before, after string, fence ports.HostFence) (count int, current bool, err error) {
	if kind == muse.Kind {
		return s.markMuseInstalled(ctx, host, after, fence)
	}
	runs, err := s.activeRuns(ctx)
	if err != nil {
		return 0, false, err
	}
	n, _ := noticeTextOf(kind)
	for _, run := range runs {
		if !s.current(ctx, fence) {
			return 0, false, nil
		}
		if run.UpdateNotice == nil || !s.noticeNeedsThisInstall(kind, *run.UpdateNotice, after) {
			continue
		}
		notice := *run.UpdateNotice
		bot, err := s.bot(ctx, run.BotID)
		if err != nil {
			return 0, false, err
		}
		if bot == nil {
			continue
		}
		botHost, err := s.botHost(ctx, run.BotID)
		if err != nil {
			return 0, false, err
		}
		if bot.Kind != kind || botHost != host {
			continue
		}
		if !s.current(ctx, fence) {
			return 0, false, nil
		}
		text, skip, err := s.installedNotice(n, kind, run.ID, s.runningBefore(n, run, notice, before), after)
		if err != nil {
			return 0, false, err
		}
		if skip {
			continue
		}
		if !s.current(ctx, fence) {
			return 0, false, nil
		}
		var changed int64
		ran, err := s.d.Hosts.RunIfCurrent(ctx, fence, func(ctx context.Context) error {
			var err error
			changed, err = s.exec(ctx, "UPDATE runs SET update_notice = ? WHERE id = ? AND update_notice = ?", text, run.ID, notice)
			return err
		})
		if err != nil {
			return 0, false, err
		}
		if !ran {
			return 0, false, nil
		}
		if changed == 1 {
			count++
			s.d.EmitBotStatus(ctx, run.BotID)
			continue
		}
		if !s.current(ctx, fence) {
			return 0, false, nil
		}
		durable, err := s.alreadyDurable(ctx, host, kind, run.ID, after)
		if err != nil {
			return 0, false, err
		}
		if !durable {
			return 0, false, fmt.Errorf("%s run %s still needs the installed notice transition after a lost CAS", kind, run.ID)
		}
		if !s.current(ctx, fence) {
			return 0, false, nil
		}
	}
	return count, true, nil
}

func (s *Service) markInstalledUntilDurable(ctx context.Context, host, kind, before, after string, fence ports.HostFence) (int, bool) {
	retry := markInstalledRetryInitial
	for {
		if !s.current(ctx, fence) {
			return 0, false
		}
		n, current, err := s.markInstalled(ctx, host, kind, before, after, fence)
		if err == nil {
			return n, current
		}
		if !s.current(ctx, fence) {
			return 0, false
		}
		slog.Warn("could not durably mark CLI update notices installed; keeping update running and retrying", "host", host, "kind", kind, "error", err)
		s.logLine(fmt.Sprintf("%s notice transition for %s failed; update remains running: %s", kind, host, err.Error()))
		if !pause(ctx, retry) {
			return 0, false
		}
		retry = min(retry*2, markInstalledRetryMax)
	}
}
