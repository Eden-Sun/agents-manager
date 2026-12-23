package updatechain

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/cliupdate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	fallbackPoll = 15 * time.Second
	chainLimit   = 30 * time.Minute
)

var ErrMissingDeps = errors.New("update chain: every dependency is required")

type InstallIn struct {
	Host          string `json:"host"`
	Kind          string `json:"kind"`
	TargetVersion string `json:"target_version"`
}

type Member struct {
	UpdateID string `json:"update_id"`
	Host     string `json:"host"`
	Kind     string `json:"kind"`
}

func memberRows(members []Member) []map[string]any {
	out := make([]map[string]any, 0, len(members))
	for _, m := range members {
		out = append(out, map[string]any{"update_id": m.UpdateID, "host": m.Host, "kind": m.Kind})
	}
	return out
}

type Updates interface {
	StartChained(ctx context.Context, h http.Header, host string, kind, target *string, runner cliupdate.Runner, chainID *string) (map[string]any, error)
	Finished() <-chan struct{}
}

type Hosts interface {
	Fence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
}

type Candidates interface {
	Candidates(ctx context.Context, scope *reconcile.Scope) ([]reconcile.Cand, error)
}

type Deps struct {
	Store       *db.CoreStore
	Updates     Updates
	Runner      cliupdate.Runner
	Hosts       Hosts
	Bulk        Candidates
	ScheduleIDs func(ctx context.Context, ids []string) error
	Events      cliupdate.Events
}

var (
	_ Updates    = (*cliupdate.Service)(nil)
	_ Candidates = (*reconcile.Bulk)(nil)
)

type Service struct {
	d      Deps
	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	wg      sync.WaitGroup
	closed  bool
	driving map[string]bool
	recheck time.Duration
}

func New(lifetime context.Context, d Deps) (*Service, error) {
	if d.Store == nil || d.Updates == nil || d.Runner == nil || d.Hosts == nil || d.Bulk == nil || d.ScheduleIDs == nil || d.Events == nil {
		return nil, ErrMissingDeps
	}
	ctx, cancel := context.WithCancel(lifetime)
	return &Service{d: d, ctx: ctx, cancel: cancel, driving: map[string]bool{}, recheck: fallbackPoll}, nil
}

func (s *Service) Close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.cancel()
	s.wg.Wait()
}

func (s *Service) track() (func(), bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.ctx.Err() != nil {
		return nil, false
	}
	s.wg.Add(1)
	return s.wg.Done, true
}

func await(ctx context.Context, changed <-chan struct{}, atMost time.Duration) {
	t := time.NewTimer(atMost)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-changed:
	case <-t.C:
	}
}

func (s *Service) exec(ctx context.Context, stmt string, args ...any) error {
	return s.d.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, stmt, args...)
		return err
	})
}

func query(ctx context.Context, q db.CoreConn, stmt string, args []any, scan func(*sql.Rows) error) error {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (s *Service) emit(ctx context.Context, kind string, payload map[string]any) {
	if err := s.d.Events.Emit(ctx, kind, payload); err != nil && ctx.Err() == nil {
		slog.Warn("update chain: emitting the event failed", "kind", kind, "error", err)
	}
}

func encode(v any, fallback string) string {
	raw, err := serdejson.MarshalString(v)
	if err != nil {
		return fallback
	}
	return raw
}

func (s *Service) RunningList(ctx context.Context) []map[string]any {
	out := []map[string]any{}
	err := s.d.Store.Read(func(q db.CoreConn) error {
		return query(ctx, q, "SELECT id, status, members FROM cli_update_chains WHERE status IN ('running', 'restarting') ORDER BY started_at", nil,
			func(r *sql.Rows) error {
				var id, status, raw string
				if err := r.Scan(db.StrictDests(&id, &status, &raw)...); err != nil {
					return err
				}
				members, err := serdejson.DecodeAny(raw)
				if err != nil {
					members = []any{}
				}
				out = append(out, map[string]any{"chain_id": id, "status": status, "members": members})
				return nil
			})
	})
	if err != nil {
		return []map[string]any{}
	}
	return out
}

func messageOf(err error) string {
	var e *ports.LcError
	if !errors.As(err, &e) || e.Body == nil {
		return err.Error()
	}
	if m, ok := e.Body["message"].(string); ok {
		return m
	}
	return encode(e.Body, "{}")
}

func rejection(i InstallIn, err error) any {
	return map[string]any{"host": i.Host, "kind": i.Kind, "reason": "install_not_started", "error": messageOf(err)}
}

func (s *Service) startInstall(ctx context.Context, h http.Header, i InstallIn, chainID string) (Member, error) {
	v, err := s.d.Updates.StartChained(ctx, h, i.Host, &i.Kind, &i.TargetVersion, s.d.Runner, &chainID)
	if err != nil {
		return Member{}, err
	}
	id, _ := v["update_id"].(string)
	return Member{UpdateID: id, Host: i.Host, Kind: i.Kind}, nil
}

func (s *Service) Start(ctx context.Context, h http.Header, installs []InstallIn) (map[string]any, error) {
	if err := cliupdate.RefuseBotCaller(h); err != nil {
		return nil, err
	}
	if len(installs) == 0 {
		return nil, &ports.LcError{Kind: ports.LcBad, Message: "installs 不能是空的"}
	}
	release, ok := s.track()
	if !ok {
		return nil, &ports.LcError{Kind: ports.LcUpstream, Message: "daemon 正在關閉，沒有開始升級"}
	}
	defer release()
	ctx = context.WithoutCancel(ctx)
	first, pending, hosts := []InstallIn{}, []InstallIn{}, map[string]bool{}
	for _, i := range installs {
		if hosts[i.Host] {
			pending = append(pending, i)
			continue
		}
		hosts[i.Host] = true
		first = append(first, i)
	}
	chainID, now := db.NewULID(), db.Now()
	if err := s.exec(ctx, "INSERT INTO cli_update_chains (id, status, members, pending, started_at, updated_at) VALUES (?, 'running', '[]', ?, ?, ?)",
		chainID, encode(pending, "[]"), now, now); err != nil {
		return nil, &ports.LcError{Kind: ports.LcUpstream, Message: "記不下這次串接，沒有開始：" + err.Error()}
	}
	members, rejected := []Member{}, []any{}
	var firstErr error
	for _, i := range first {
		m, err := s.startInstall(ctx, h, i, chainID)
		if err != nil {
			rejected = append(rejected, rejection(i, err))
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		members = append(members, m)
	}
	if len(members) == 0 {
		_ = s.exec(ctx, "DELETE FROM cli_update_chains WHERE id = ?", chainID)
		return nil, firstErr
	}
	if err := s.exec(ctx, "UPDATE cli_update_chains SET members = ?, rejected = ?, updated_at = ? WHERE id = ?",
		encode(members, "[]"), encode(rejected, "[]"), db.Now(), chainID); err != nil {
		slog.Warn("could not record the update-chain members; the drive reads them from cli_update_chain_members", "chain_id", chainID, "error", err)
	}
	queued := make([]map[string]any, 0, len(pending))
	for _, p := range pending {
		queued = append(queued, map[string]any{"host": p.Host, "kind": p.Kind})
	}
	s.emit(ctx, "update_chain_progress", map[string]any{"chain_id": chainID, "phase": "installing", "members": memberRows(members)})
	s.spawnDrive(chainID)
	return map[string]any{"chain_id": chainID, "started": memberRows(members), "queued": queued, "rejected": rejected}, nil
}

func (s *Service) spawnDrive(chainID string) {
	release, ok := s.track()
	if !ok {
		return
	}
	s.mu.Lock()
	taken := s.driving[chainID]
	s.driving[chainID] = true
	s.mu.Unlock()
	if taken {
		release()
		return
	}
	go func() {
		defer release()
		defer func() {
			if p := recover(); p != nil {
				slog.Error("update chain: the drive panicked", "chain_id", chainID, "panic", p)
			}
			s.mu.Lock()
			delete(s.driving, chainID)
			s.mu.Unlock()
		}()
		s.drive(s.ctx, chainID, chainLimit)
	}()
}

func (s *Service) RecoverAtStartup() {
	var ids []string
	err := s.d.Store.Read(func(q db.CoreConn) error {
		return query(s.ctx, q, "SELECT id FROM cli_update_chains WHERE status IN ('running', 'restarting') ORDER BY started_at", nil,
			func(r *sql.Rows) error {
				var id string
				if err := r.Scan(db.StrictDests(&id)...); err != nil {
					return err
				}
				ids = append(ids, id)
				return nil
			})
	})
	if err != nil {
		slog.Warn("could not read unfinished update chains", "error", err)
		return
	}
	for _, id := range ids {
		s.spawnDrive(id)
	}
}
