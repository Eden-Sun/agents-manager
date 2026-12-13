package shimrefresh

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdrshim"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	TaskName = "remote shim refresh"

	sqlLiveBotsOnHost = `SELECT b.id FROM bots b JOIN projects p ON p.id = b.project_id
         WHERE b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.host = ? ORDER BY b.created_at`
	sqlExpertHost = "SELECT EXISTS(SELECT 1 FROM projects WHERE host=? AND mode='expert' AND deleted_at IS NULL)"
)

var RetryWaits = [...]time.Duration{0, 300 * time.Second, 900 * time.Second, 3600 * time.Second}

type Hosts interface {
	Fence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
	Home(ctx context.Context, fence ports.HostFence) (string, error)
}

type Deps struct {
	Store      *db.CoreStore
	Hosts      Hosts
	Exec       ports.HostExecPort
	Clock      ports.Clock
	Tasks      ports.BgTasks
	Lifetime   context.Context
	Connected  func(host string) bool
	RemoteRoot func() string
	SetStale   func(host string, why *string)
}

type Service struct{ d Deps }

func New(d Deps) (*Service, error) {
	if d.Store == nil || d.Hosts == nil || d.Exec == nil || d.Clock == nil || d.Tasks == nil || d.Lifetime == nil ||
		d.Connected == nil || d.RemoteRoot == nil || d.SetStale == nil {
		return nil, errors.New("shimrefresh: every dependency is required")
	}
	return &Service{d: d}, nil
}

func (s *Service) RefreshHost(ctx context.Context, host string) (herdrshim.RemoteSync, error) {
	var none herdrshim.RemoteSync
	fence, err := s.d.Hosts.Fence(ctx, host)
	if err != nil {
		return none, err
	}
	if fence == nil {
		return none, fmt.Errorf("unknown host `%s`", host)
	}
	if host == hosts.LocalHost {
		return none, nil
	}
	if !s.d.Connected(host) {
		return none, fmt.Errorf("host `%s` is not connected", host)
	}
	bots, err := s.liveBots(ctx, host)
	if err != nil {
		return none, err
	}
	dirs := make([]string, 0, len(bots))
	for _, id := range bots {
		dir, err := s.botDir(ctx, *fence, id)
		if err != nil {
			return none, err
		}
		dirs = append(dirs, dir)
	}
	if len(dirs) == 0 {
		return none, nil
	}
	var names []string
	for _, sh := range herdrshim.Shims() {
		names = append(names, sh.Name)
	}
	return herdrshim.SyncRemote(ports.WithExecBudget(ctx, herdrshim.RemoteSyncTimeout), s.d.Exec, *fence, dirs, names, false)
}

func (s *Service) botDir(ctx context.Context, fence ports.HostFence, bot string) (string, error) {
	if !ports.ValidID(bot) {
		return "", fmt.Errorf("invalid bot id `%s` (must match ^[A-Za-z0-9_-]{1,64}$)", bot)
	}
	home, err := s.d.Hosts.Home(ctx, fence)
	if err != nil {
		return "", err
	}
	return home + "/" + s.d.RemoteRoot() + "/bots/" + bot, nil
}

func (s *Service) liveBots(ctx context.Context, host string) ([]string, error) {
	var out []string
	err := s.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlLiveBotsOnHost, host)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(db.StrictDests(&id)...); err != nil {
				return err
			}
			out = append(out, id)
		}
		return rows.Err()
	})
	return out, err
}

func (s *Service) Spawn(_ context.Context, host string) {
	s.d.Tasks.Go(s.d.Lifetime, TaskName, func(ctx context.Context) { s.run(ctx, host) })
}

func (s *Service) run(ctx context.Context, host string) {
	var last error
	for i, wait := range RetryWaits {
		if wait > 0 && s.d.Clock.Sleep(ctx, wait) != nil {
			return
		}
		if !s.d.Connected(host) {
			return
		}
		r, err := s.RefreshHost(ctx, host)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			s.settle(ctx, host, r)
			return
		}
		last = err
		if i+1 < len(RetryWaits) {
			slog.Warn("could not refresh remote bot shims; will retry", "host", host, "attempt", i+1, "error", err)
		}
	}
	slog.Warn("gave up refreshing remote bot shims; this host's bots keep running the old shim until it reconnects or the daemon restarts", "host", host, "attempts", len(RetryWaits), "error", last)
	s.noteStale(ctx, host, fmt.Sprintf("重試 %d 次都失敗，最後一個錯誤：%v", len(RetryWaits), last))
}

func (s *Service) settle(ctx context.Context, host string, r herdrshim.RemoteSync) {
	if len(r.Updated) == 0 && len(r.Failed) == 0 {
		slog.Debug("every remote bot shim is already the version this binary carries", "host", host)
	}
	if len(r.Updated) > 0 {
		slog.Info("refreshed remote bot shims to this binary's version (no pane restart needed)", "host", host, "count", len(r.Updated), "shims", r.Updated)
	}
	if len(r.Failed) == 0 {
		s.d.SetStale(host, nil)
		return
	}
	slog.Warn("could not refresh some remote shims (old files untouched)", "host", host, "shims", r.Failed)
	s.noteStale(ctx, host, "這幾支換不動（舊檔原封不動）："+debugList(r.Failed))
}

func (s *Service) noteStale(ctx context.Context, host, why string) {
	if s.expertHost(ctx, host) {
		payload := map[string]any{"host": host, "message": why}
		if _, _, err := supervisorinbox.PushInbox(ctx, s.d.Store, "expert-remote-shim-stale:"+host, "ops_alert", nil, nil, nil, payload); err != nil {
			slog.Warn("could not report stale remote shims", "host", host, "error", err)
		}
	}
	s.d.SetStale(host, &why)
}

func (s *Service) expertHost(ctx context.Context, host string) bool {
	var expert bool
	if err := s.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlExpertHost, host)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(db.StrictDests(&expert)...); err != nil {
				return err
			}
		}
		return rows.Err()
	}); err != nil {
		slog.Warn("could not tell whether a host with stale shims has an expert project", "host", host, "error", err)
		return false
	}
	return expert
}

func debugList(items []string) string {
	quoted := make([]string, len(items))
	for i, s := range items {
		quoted[i] = strconv.Quote(s)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}
