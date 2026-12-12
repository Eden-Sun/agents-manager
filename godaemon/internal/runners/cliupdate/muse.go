package cliupdate

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (s *Service) markMuseInstalled(ctx context.Context, host, after string, fence ports.HostFence) (count int, current bool, err error) {
	runs, err := s.activeRuns(ctx)
	if err != nil {
		return 0, false, err
	}
	for _, run := range runs {
		if run.State != "running" || run.PaneID == nil {
			continue
		}
		bot, err := s.bot(ctx, run.BotID)
		if err != nil {
			return 0, false, err
		}
		if bot == nil || bot.Kind != muse.Kind {
			continue
		}
		botHost, err := s.botHost(ctx, run.BotID)
		if err != nil {
			return 0, false, err
		}
		if botHost != host {
			continue
		}
		running, err := s.d.MuseVersion(ctx, run)
		if err != nil {
			slog.Warn("could not read the running muse version; leaving its update notice alone", "run", run.ID, "error", err)
			continue
		}
		if running == nil {
			continue
		}
		text, ok := muse.InstalledText(after, *running)
		if !ok || (run.UpdateNotice != nil && *run.UpdateNotice == text) {
			continue
		}
		var changed int64
		ran, err := s.d.Hosts.RunIfCurrent(ctx, fence, func(ctx context.Context) error {
			var err error
			changed, err = s.exec(ctx, "UPDATE runs SET update_notice = ? WHERE id = ? AND update_notice IS ?", text, run.ID, run.UpdateNotice)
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
		}
	}
	return count, s.current(ctx, fence), nil
}
