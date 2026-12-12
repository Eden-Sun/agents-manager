package hostwire

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/mgr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/events"
)

type LocalLink struct {
	Local  func() bool
	Remote ConnStatus
}

func (l *LocalLink) StatusOf(name string) (mgr.Status, bool) {
	if name == hosts.LocalHost {
		var st mgr.Status
		if l.Remote != nil {
			st, _ = l.Remote.StatusOf(name)
		}
		return mgr.Status{Connected: l.Local != nil && l.Local(), Error: st.Error}, true
	}
	if l.Remote == nil {
		return mgr.Status{}, false
	}
	return l.Remote.StatusOf(name)
}

type EventSessions struct {
	Sessions *Sessions
	Clients  func(ctx context.Context, host, session string) (events.Client, bool)
}

var _ events.Sessions = EventSessions{}

func (e EventSessions) Client(ctx context.Context, host, session string) (events.Client, bool) {
	if e.Clients == nil {
		return nil, false
	}
	return e.Clients(ctx, host, session)
}

func (e EventSessions) SessionFor(_ context.Context, host string) (string, bool) {
	return e.Sessions.SessionForHost(host)
}

func (e EventSessions) HostConnected(_ context.Context, host string) bool {
	if e.Sessions == nil || e.Sessions.Conns == nil {
		return false
	}
	st, ok := e.Sessions.Conns.StatusOf(host)
	return ok && st.Connected
}

func (e EventSessions) ActiveRuns(ctx context.Context, host, pane, session, fallback string) (int, error) {
	var n int
	err := e.Sessions.Store.Read(func(q db.CoreConn) error {
		runs, err := db.ActiveRunsForPane(ctx, q, host, pane, session, fallback)
		n = len(runs)
		return err
	})
	return n, err
}

func (e EventSessions) SessionForRun(ctx context.Context, runID string) (string, bool) {
	var run *db.Run
	if err := e.Sessions.Store.Read(func(q db.CoreConn) error {
		var err error
		run, err = db.Fetch[db.Run](ctx, q, runID)
		return err
	}); err != nil || run == nil {
		return "", false
	}
	session, ok, err := e.Sessions.SessionForRun(ctx, *run)
	return session, ok && err == nil
}

func optString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (s *Sessions) DaemonStatus() map[string]any {
	hostsJSON := map[string]any{}
	names := []string{hosts.LocalHost}
	if s.Auth != nil {
		names = s.Auth.Names()
	}
	for _, name := range names {
		st, _ := s.Conns.StatusOf(name)
		since := st.DisconnectedSince
		if name == hosts.LocalHost || st.Connected {
			since = ""
		}
		hostsJSON[name] = map[string]any{"connected": st.Connected, "error": optString(st.Error), "disconnected_since": optString(since)}
	}
	return map[string]any{
		"herdr_connected":   s.LocalConnected(),
		"default_connected": s.DefaultConnected != nil && s.DefaultConnected.Load(),
		"hosts":             hostsJSON,
	}
}
