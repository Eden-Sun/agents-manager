package runwire

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/clihooks"
)

func (b *Base) exe() string {
	if b.RT.RuntimeMeta == nil {
		return ""
	}
	return b.RT.RuntimeMeta.ExePath()
}

func (b *Base) Codex() clihooks.Codex {
	return clihooks.Codex{FS: b.RT.LocalFS, DataDir: b.DataDir, Instance: b.Instance}
}

func (b *Base) Grok() clihooks.Grok {
	return clihooks.Grok{FS: b.RT.LocalFS, DataDir: b.DataDir, Exe: b.exe(), Instance: b.Instance}
}

func (b *Base) Agy() clihooks.Agy {
	return clihooks.Agy{FS: b.RT.LocalFS, DataDir: b.DataDir, Exe: b.exe(), Instance: b.Instance}
}

func (b *Base) HealCLIHooks(ctx context.Context) error {
	if changed, err := b.Grok().HealAtStartup(ctx, b.GrokHome, b.Home); err != nil {
		slog.Warn("could not check the grok hooks file at startup", "error", err)
	} else if changed {
		slog.Info("repaired the grok hooks file at startup")
	}
	if b.Home == "" {
		slog.Warn("could not check the agy hooks at startup", "error", "no home dir")
		return nil
	}
	if changed, err := b.Agy().HealAt(ctx, b.Home); err != nil {
		slog.Warn("could not check the agy hooks at startup", "error", err)
	} else if changed {
		slog.Info("repaired the agy hooks at startup")
	}
	return nil
}
