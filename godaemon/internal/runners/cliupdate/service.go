package cliupdate

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	LogFile = "cli-update.log"

	finishRetryInitial = time.Second
	finishRetryMax     = 60 * time.Second
)

var ErrMissingDeps = errors.New("cli update: every dependency is required")

var boot = sync.OnceValue(db.NewULID)

type Events interface {
	Emit(ctx context.Context, kind string, payload any) error
}

type Hosts interface {
	HostResolver
	Fence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
	IsCurrent(ctx context.Context, fence ports.HostFence) (bool, error)
	RunIfCurrent(ctx context.Context, fence ports.HostFence, fn func(context.Context) error) (bool, error)
}

type Upstream interface {
	LatestTargetForHost(kind, host string) (string, bool)
	BehindTargetForHost(kind, host string) (string, bool)
}

type Deps struct {
	Store             *db.CoreStore
	DataDir           string
	Files             ports.LocalFS
	Hosts             Hosts
	Events            Events
	EmitBotStatus     func(ctx context.Context, botID string)
	Upstream          Upstream
	NoteInstalled     func(ctx context.Context, kind, host, version string)
	ForgetDiskVersion func(host, kind string)
	HerdrUpgrading    func(host string) bool
	MuseVersion       func(ctx context.Context, run db.Run) (*string, error)
	KindDisabled      func(ctx context.Context, host, kind string) bool
}

func (d Deps) missing() bool {
	return d.Store == nil || d.DataDir == "" || d.Hosts == nil || d.Events == nil || d.EmitBotStatus == nil || d.Upstream == nil ||
		d.NoteInstalled == nil || d.ForgetDiskVersion == nil || d.HerdrUpgrading == nil || d.MuseVersion == nil
}

type Service struct {
	d      Deps
	ctx    context.Context
	cancel context.CancelFunc

	mu          sync.Mutex
	wg          sync.WaitGroup
	closed      bool
	withdrawals sync.Map
	recoveries  map[string]recoveryState
	finished    finishedSignal
}

func New(lifetime context.Context, d Deps) (*Service, error) {
	if d.missing() {
		return nil, ErrMissingDeps
	}
	ctx, cancel := context.WithCancel(lifetime)
	return &Service{d: d, ctx: ctx, cancel: cancel, recoveries: map[string]recoveryState{}}, nil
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

func pause(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (s *Service) current(ctx context.Context, fence ports.HostFence) bool {
	ok, err := s.d.Hosts.IsCurrent(ctx, fence)
	return err == nil && ok
}

func (s *Service) emit(ctx context.Context, kind string, payload map[string]any) {
	if err := s.d.Events.Emit(ctx, kind, payload); err != nil && ctx.Err() == nil {
		slog.Warn("cli update: emitting the event failed", "kind", kind, "error", err)
	}
}

func targetOf(entry hostexec.HostEntry) string {
	return fmt.Sprintf("%s:%d/%s", entry.Cfg.SSH, entry.Cfg.SSHPort, entry.Cfg.HerdrSession)
}

func (s *Service) hostTarget(fence ports.HostFence) (string, bool) {
	if fence.HostID == hosts.LocalHost {
		return hosts.LocalHost, true
	}
	entry, ok := s.d.Hosts.Resolve(fence.HostID)
	if !ok || entry.Generation != fence.Generation {
		return "", false
	}
	return targetOf(entry), true
}

func scanRows(ctx context.Context, q db.CoreConn, stmt string, args []any, scan func(*sql.Rows) error) error {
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

func (s *Service) exec(ctx context.Context, stmt string, args ...any) (int64, error) {
	var n int64
	err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, stmt, args...)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	return n, err
}

func (s *Service) RunningList(ctx context.Context) []map[string]any {
	out := []map[string]any{}
	err := s.d.Store.Read(func(q db.CoreConn) error {
		return scanRows(ctx, q,
			"SELECT id, host, kind, target_version, phase, boot FROM cli_updates WHERE status = 'running' ORDER BY started_at",
			nil, func(r *sql.Rows) error {
				var id, host, kind, target, phase, b string
				if err := r.Scan(db.StrictDests(&id, &host, &kind, &target, &phase, &b)...); err != nil {
					return err
				}
				out = append(out, map[string]any{"update_id": id, "host": host, "kind": kind, "target_version": target, "phase": phase, "recovered": b != boot()})
				return nil
			})
	})
	if err != nil {
		return []map[string]any{}
	}
	return out
}

func (s *Service) setPhase(ctx context.Context, id, phase string, from *string) {
	_, err := s.exec(ctx,
		"UPDATE cli_updates SET phase = ?, from_version = COALESCE(?, from_version), updated_at = ? WHERE id = ? AND status = 'running'",
		phase, from, db.Now(), id)
	if err != nil && ctx.Err() == nil {
		slog.Warn("could not record the cli-update phase", "update_id", id, "error", err)
	}
}

type finishState int

const (
	finishCommitted finishState = iota + 1
	finishSuperseded
	finishAborted
)

type storedRow struct {
	status string
	result *string
}

func (s *Service) storedTerminal(ctx context.Context, id string) (*storedRow, error) {
	var row *storedRow
	err := s.d.Store.Read(func(q db.CoreConn) error {
		return scanRows(ctx, q, "SELECT status, result FROM cli_updates WHERE id = ?", []any{id}, func(r *sql.Rows) error {
			row = &storedRow{}
			return r.Scan(db.StrictDests(&row.status, &row.result)...)
		})
	})
	return row, err
}

func decodeResult(raw string) (map[string]any, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var v map[string]any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if v == nil {
		return nil, errors.New("not an object")
	}
	return v, nil
}

func (s *Service) finishRow(ctx context.Context, id string, v map[string]any) (map[string]any, finishState) {
	defer s.finished.fire()
	status := "failed"
	if v["ok"] == true {
		status = "done"
	}
	serialized, err := serdejson.MarshalString(v)
	if err != nil {
		slog.Error("cli-update result is not serializable", "update_id", id, "error", err)
		serialized = "{}"
	}
	retry := finishRetryInitial
	for {
		if ctx.Err() != nil {
			return nil, finishAborted
		}
		s.setPhase(ctx, id, "finishing", nil)
		now := db.Now()
		n, err := s.exec(ctx,
			"UPDATE cli_updates SET status = ?, result = ?, updated_at = ?, finished_at = ? WHERE id = ? AND status = 'running'",
			status, serialized, now, now, id)
		switch {
		case err != nil:
			slog.Error("could not record the cli-update result; retaining the host slot and retrying", "update_id", id, "error", err)
		case n == 1:
			return v, finishCommitted
		default:
			row, err := s.storedTerminal(ctx, id)
			switch {
			case err != nil:
				slog.Error("could not reread cli-update terminal state; retaining the host slot and retrying", "update_id", id, "error", err)
			case row != nil && row.result != nil && (row.status == "done" || row.status == "failed"):
				stored, err := decodeResult(*row.result)
				if err != nil {
					slog.Error("the competing cli-update terminal result is unreadable; suppressing the local result", "update_id", id, "error", err)
					return nil, finishSuperseded
				}
				return stored, finishCommitted
			case row != nil && row.status == "running":
				slog.Error("cli-update terminal CAS made no change while the row is still running; retaining the host slot and retrying", "update_id", id, "rows_affected", n)
			default:
				slog.Warn("cli-update row was removed or superseded before terminal commit; suppressing the local result", "update_id", id)
				return nil, finishSuperseded
			}
		}
		if !pause(ctx, retry) {
			return nil, finishAborted
		}
		retry = min(retry*2, finishRetryMax)
	}
}

func verifyDurableKind(expected string, stored *string, readErr error, updateID string) error {
	if !supportedKind(expected) {
		return fmt.Errorf("cli-update %s 的啟動 kind 無效：%q", updateID, expected)
	}
	switch {
	case readErr != nil:
		return fmt.Errorf("讀取 cli-update %s 的 kind 失敗：%w", updateID, readErr)
	case stored == nil:
		return fmt.Errorf("cli-update %s 的 durable job 列已不存在", updateID)
	case *stored != expected:
		return fmt.Errorf("cli-update %s 的 kind 不一致：啟動時是 %s，durable 列是 %s", updateID, expected, *stored)
	}
	return nil
}

func (s *Service) scalar(ctx context.Context, stmt string, args ...any) (*string, error) {
	var out *string
	err := s.d.Store.Read(func(q db.CoreConn) error {
		return scanRows(ctx, q, stmt, args, func(r *sql.Rows) error {
			var v string
			if err := r.Scan(db.StrictDests(&v)...); err != nil {
				return err
			}
			out = &v
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) readDurableKind(ctx context.Context, updateID string) (*string, error) {
	return s.scalar(ctx, "SELECT kind FROM cli_updates WHERE id=?", updateID)
}

func (s *Service) chainOf(ctx context.Context, updateID string) (string, bool) {
	v, err := s.scalar(ctx, "SELECT chain_id FROM cli_update_chain_members WHERE update_id = ?", updateID)
	if err != nil || v == nil {
		return "", false
	}
	return *v, true
}

func merged(base map[string]any, extra ...map[string]any) map[string]any {
	out := maps.Clone(base)
	for _, e := range extra {
		maps.Copy(out, e)
	}
	return out
}

func show(v any) string {
	raw, err := serdejson.MarshalString(v)
	if err != nil {
		return "null"
	}
	return raw
}

func (s *Service) logPath() string { return filepath.Join(s.d.DataDir, LogFile) }

func (s *Service) logLine(line string) {
	path := s.logPath()
	err := localfs.AppendLog(s.d.Files, path, db.Now()+" "+line+"\n")
	if err != nil {
		slog.Warn("could not write the cli-update log", "path", path, "error", err)
	}
}
