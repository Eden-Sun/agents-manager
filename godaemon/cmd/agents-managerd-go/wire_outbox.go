package main

import (
	"context"
	"errors"
	"io"
	"time"

	apioutbox "github.com/Eden-Sun/agents-manager/godaemon/internal/api/outbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/outbox"
	outboxremote "github.com/Eden-Sun/agents-manager/godaemon/internal/outbox/remote"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type hostExecStreamer interface {
	Stream(ctx context.Context, fence ports.HostFence, script string, stdin []byte) (*hostexec.Stream, error)
}

type liveOutboxEnv struct {
	c *core
}

type liveOutboxConn struct {
	c          *core
	host       string
	remotePath string
	connected  bool
	fence      ports.HostFence
}

func wireOutbox(c *core) error {
	if c.rt.Mode != ports.ModeLive {
		apioutbox.ResetRemote()
		return nil
	}
	apioutbox.ConfigureRemote(liveOutboxEnv{c: c})
	c.onShutdown = append(c.onShutdown, apioutbox.ResetRemote)
	return nil
}

func (e liveOutboxEnv) BotHost(ctx context.Context, botID string) (string, error) {
	var host string
	err := e.c.conn.QueryRowContext(ctx,
		`SELECT p.host FROM bots b JOIN projects p ON p.id = b.project_id WHERE b.id = ? AND b.deleted_at IS NULL AND p.deleted_at IS NULL`,
		botID,
	).Scan(db.StrictDests(&host)...)
	return host, err
}

func (e liveOutboxEnv) HostConn(ctx context.Context, host string) (outboxremote.Conn, bool) {
	if e.c.hosts.conns == nil || e.c.hosts.conns.mgr == nil || e.c.hosts.auth == nil {
		return nil, false
	}
	st, ok := e.c.hosts.conns.mgr.StatusOf(host)
	if !ok {
		return nil, false
	}
	entry, resolved := e.c.hosts.auth.Resolve(host)
	if !resolved {
		return nil, false
	}
	fence, err := e.c.hosts.auth.Fence(ctx, host)
	if err != nil || fence == nil {
		return nil, false
	}
	return liveOutboxConn{
		c:          e.c,
		host:       host,
		remotePath: entry.Cfg.RemotePath,
		connected:  st.Connected,
		fence:      *fence,
	}, true
}

func (e liveOutboxEnv) Instance() (string, bool) {
	slug := e.c.rt.RuntimeMeta.Instance()
	return slug, slug != ""
}

func (e liveOutboxEnv) IsShareBot(ctx context.Context, botID string) (bool, error) {
	var shared bool
	err := e.c.conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM shared_bots WHERE bot_id = ?)`, botID).Scan(db.StrictDests(&shared)...)
	return shared, err
}

func (r liveOutboxConn) Name() string { return r.host }

func (r liveOutboxConn) IsConnected() bool {
	if !r.connected || r.c.hosts.auth == nil {
		return false
	}
	current, err := r.c.hosts.auth.IsCurrent(context.Background(), r.fence)
	return err == nil && current
}

func (r liveOutboxConn) RemotePath() string { return r.remotePath }

func (r liveOutboxConn) Home(ctx context.Context) (string, error) {
	return r.c.hosts.auth.Home(ctx, r.fence)
}

func (r liveOutboxConn) ExecTimeout(ctx context.Context, script string, timeout time.Duration) ([]byte, error) {
	res, err := r.c.rt.HostExec.Exec(ports.WithExecBudget(ctx, timeout), r.fence, script, nil)
	if err != nil {
		return nil, err
	}
	if res.ExitCode == 255 {
		return nil, errors.New(res.Stderr)
	}
	return []byte(res.Stdout), nil
}

func (r liveOutboxConn) ExecStdin(ctx context.Context, script string, data []byte, timeout time.Duration) ([]byte, error) {
	res, err := r.c.rt.HostExec.Exec(ports.WithExecBudget(ctx, timeout), r.fence, script, data)
	if err != nil {
		return nil, err
	}
	if res.ExitCode == 255 {
		return nil, errors.New(res.Stderr)
	}
	return []byte(res.Stdout), nil
}

type previewFileSource struct{ c *core }

func (s previewFileSource) OpenFile(ctx context.Context, botID, rel string) (io.ReadCloser, string, error) {
	d := deps.Current()
	if d == nil {
		return nil, "", errors.New("deps not wired")
	}
	if s.c.rt.Mode == ports.ModeLive {
		env := liveOutboxEnv(s)
		target, err := outboxremote.ResolveTarget(ctx, env, botID)
		if err != nil {
			return nil, "", err
		}
		if target != nil {
			dl, err := outboxremote.File(ctx, target, rel, false)
			if err != nil {
				return nil, "", err
			}
			if dl == nil {
				return nil, "", outboxNotFound("file")
			}
			return dl.Body, outbox.MimeOf(dl.Name), nil
		}
	}
	if _, ok := outbox.DirFor(d.DataDir, botID); !ok {
		return nil, "", outboxNotFound("bot")
	}
	f, name, ok := outbox.OpenDownload(d.DataDir, botID, rel)
	if !ok {
		return nil, "", outboxNotFound("file")
	}
	if _, err := outbox.CheckDownload(f); err != nil {
		f.Close()
		var big outbox.TooLarge
		if errors.As(err, &big) {
			return nil, "", ports.NewLcConflict("file_too_large", map[string]any{"reason": "file_too_large", "size": big.Size, "max": outbox.MaxBytes})
		}
		return nil, "", outboxNotFound("file")
	}
	return f, outbox.MimeOf(name), nil
}

func outboxNotFound(what string) error {
	return &ports.LcError{Kind: ports.LcNotFound, Message: what}
}

func (r liveOutboxConn) Stream(ctx context.Context, script string, stdin []byte) (io.ReadCloser, error) {
	s, ok := r.c.rt.HostExec.(hostExecStreamer)
	if !ok {
		return nil, errors.New("hostexec stream not wired")
	}
	return s.Stream(ctx, r.fence, script, stdin)
}
