package attachsweep

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"strings"
	"syscall"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

const (
	UnreferencedKeepSecs = int64(24 * 3600)
	SweepEvery           = 6 * time.Hour

	NamedByAMessage = "NOT EXISTS (SELECT 1 FROM messages m WHERE m.attachments_json IS NOT NULL AND m.attachments_json LIKE '%' || a.id || '%')"

	sqlListOrphans   = "SELECT id, local_path, agent_path, host FROM attachments WHERE state IN ('staging','failed')"
	sqlStagingFailed = "UPDATE attachments SET state = 'failed' WHERE id = ? AND state = 'staging'"
	sqlDeleteOrphan  = "DELETE FROM attachments WHERE id = ?"
	sqlDeleteFailed  = "DELETE FROM attachments WHERE id = ? AND state = 'failed'"
	sqlListFailed    = "SELECT id, local_path, agent_path, host FROM attachments WHERE state = 'failed'"
	createdAt        = "COALESCE(strftime('%Y-%m-%dT%H:%M:%fZ', a.created_at), a.created_at)"
	sqlCandidates    = "SELECT a.id, a.local_path, a.agent_path, a.host FROM attachments a\n          WHERE a.state = 'ready' AND a.message_id IS NULL AND " + createdAt + " <= ? AND " + NamedByAMessage
	sqlMarkFailed    = "UPDATE attachments AS a SET state = 'failed' WHERE a.id = ? AND a.state = 'ready' AND a.message_id IS NULL AND " + createdAt + " <= ? AND " + NamedByAMessage
)

type Hosts interface {
	IsRemote(ctx context.Context, host string) bool
	Exec(ctx context.Context, host, script string) error
}

type Files interface {
	Remove(ctx context.Context, path string) error
}

type Deps struct {
	Store *db.CoreStore
	Files Files
	Hosts Hosts
}

type row struct{ id, localPath, agentPath, host string }

func parentOf(path string) string {
	i := strings.LastIndexByte(path, '/')
	switch {
	case i < 0:
		return "."
	case i == 0:
		return "/"
	}
	return path[:i]
}

func RemoteRemoveScript(agentPath string) string {
	dir := parentOf(agentPath)
	return "d1=" + hosts.SHQuote(parentOf(dir)) + "; d2=" + hosts.SHQuote(dir) + "; p=" + hosts.SHQuote(agentPath) + "\n" +
		"if [ ! -L \"$d1\" ] && [ ! -L \"$d2\" ]; then rm -f \"$p\"; fi\n"
}

func (d Deps) list(ctx context.Context, query string, args ...any) ([]row, error) {
	var out []row
	err := d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r row
			if err := rows.Scan(db.StrictDests(&r.id, &r.localPath, &r.agentPath, &r.host)...); err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

func (d Deps) exec(ctx context.Context, query string, args ...any) (int64, error) {
	var n int64
	err := d.Store.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, query, args...)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	return n, err
}

func (d Deps) removeFiles(ctx context.Context, r row, unreachable map[string]bool) bool {
	err := d.Files.Remove(ctx, r.localPath)
	localGone := err == nil || errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
	remoteGone := true
	if d.Hosts.IsRemote(ctx, r.host) {
		if unreachable[r.host] {
			remoteGone = false
		} else if err := d.Hosts.Exec(ctx, r.host, RemoteRemoveScript(r.agentPath)); err != nil {
			unreachable[r.host] = true
			remoteGone = false
		}
	}
	return localGone && remoteGone
}

func ReconcileOrphans(ctx context.Context, d Deps) int {
	rows, err := d.list(ctx, sqlListOrphans)
	if err != nil {
		slog.Warn("could not list orphaned attachments", "error", err)
		return 0
	}
	cleaned := 0
	for _, r := range rows {
		if d.Hosts.IsRemote(ctx, r.host) {
			_, _ = d.exec(ctx, sqlStagingFailed, r.id)
			continue
		}
		if !d.removeFiles(ctx, r, map[string]bool{}) {
			slog.Warn("orphaned attachment's files are not gone yet; keeping its row for the next startup", "id", r.id, "host", r.host)
			continue
		}
		if _, err := d.exec(ctx, sqlDeleteOrphan, r.id); err != nil {
			slog.Warn("could not remove an orphaned attachment row", "id", r.id, "error", err)
			continue
		}
		cleaned++
	}
	if cleaned > 0 {
		slog.Info("cleaned up orphaned (staging/failed) attachment rows left by a previous run", "cleaned", cleaned)
	}
	return cleaned
}

func (d Deps) deleteFailedRow(ctx context.Context, id string) bool {
	n, err := d.exec(ctx, sqlDeleteFailed, id)
	if err != nil {
		slog.Warn("could not remove a failed attachment row", "id", id, "error", err)
		return false
	}
	return n == 1
}

func SweepUnreferenced(ctx context.Context, d Deps, keepSecs int64) int {
	cutoff := db.IsoIn(-keepSecs)
	rows, err := d.list(ctx, sqlCandidates, cutoff)
	if err != nil {
		slog.Warn("could not list unreferenced attachments", "error", err)
		return 0
	}
	swept := 0
	unreachable := map[string]bool{}
	stuck, err := d.list(ctx, sqlListFailed)
	if err != nil {
		slog.Warn("could not list failed attachments to retry", "error", err)
	}
	for _, r := range stuck {
		if d.removeFiles(ctx, r, unreachable) && d.deleteFailedRow(ctx, r.id) {
			swept++
		}
	}
	for _, r := range rows {
		n, err := d.exec(ctx, sqlMarkFailed, r.id, cutoff)
		switch {
		case err != nil:
			slog.Warn("could not mark an unreferenced attachment row", "id", r.id, "error", err)
		case n == 1:
			if d.removeFiles(ctx, r, unreachable) {
				if d.deleteFailedRow(ctx, r.id) {
					swept++
				}
			} else {
				slog.Warn("unreferenced attachment's files are not gone yet; keeping its row (failed) for the next sweep", "id", r.id, "host", r.host)
			}
		}
	}
	if swept > 0 {
		slog.Info("removed uploaded attachments no message ever referenced", "swept", swept, "keep_hours", keepSecs/3600)
	}
	return swept
}
