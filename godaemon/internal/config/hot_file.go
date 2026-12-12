package config

import (
	"bytes"
	"context"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type hotReadErr struct {
	mtime time.Time
	msg   string
}

type hotFile struct {
	seen    []byte
	readErr *hotReadErr
}

func (h *hotFile) settle(text []byte) { h.seen, h.readErr = text, nil }

func (h *hotFile) reload(ctx context.Context, files ports.LocalFS, path string) ([]byte, *Config) {
	info, err := files.Stat(ctx, path)
	if err != nil {
		return nil, nil
	}
	mtime := info.ModTime()
	raw, err := files.ReadFile(ctx, path, 0)
	if err != nil {
		msg := err.Error()
		if h.readErr == nil || !h.readErr.mtime.Equal(mtime) || h.readErr.msg != msg {
			slog.Warn("config.toml changed on disk but could not be read; keeping the in-memory [build]/[agents]", "path", path, "error", msg)
		}
		h.readErr = &hotReadErr{mtime: mtime, msg: msg}
		return nil, nil
	}
	h.readErr = nil
	if bytes.Equal(raw, h.seen) {
		return nil, nil
	}
	h.seen = raw
	if len(bytes.TrimSpace(raw)) == 0 {
		slog.Warn("config.toml changed on disk but is blank; keeping the in-memory [build]/[agents]", "path", path)
		return nil, nil
	}
	parsed, err := Parse(raw)
	if err != nil {
		slog.Warn("config.toml changed on disk but could not be parsed; keeping the in-memory [build]/[agents]", "path", path, "error", err)
		return nil, nil
	}
	WarnHostBaselineOnce(parsed)
	return raw, &parsed
}
