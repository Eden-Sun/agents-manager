package projectrelocate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/stateview"
)

const localHost = "local"

const (
	rewriteCwdSQL = "UPDATE bots SET cwd = ? || substr(cwd, ?) WHERE project_id = ? AND (cwd = ? OR substr(cwd, 1, ?) = ?)"

	rewriteAttachmentsSQL = `UPDATE attachments SET agent_path = ? || substr(agent_path, ?)
         WHERE bot_id IN (SELECT id FROM bots WHERE project_id = ?) AND (agent_path = ? OR substr(agent_path, 1, ?) = ?)`

	hasSharedSQL = "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'shared_bots')"

	rewriteSharedSQL = `UPDATE shared_bots SET workspace = ? || substr(workspace, ?)
             WHERE bot_id IN (SELECT id FROM bots WHERE project_id = ?) AND (workspace = ? OR substr(workspace, 1, ?) = ?)`

	rewriteCwdSQLCI = "UPDATE bots SET cwd = ? || substr(cwd, ?) WHERE project_id = ? AND (lower(cwd) = lower(?) OR substr(lower(cwd), 1, ?) = lower(?))"

	rewriteAttachmentsSQLCI = `UPDATE attachments SET agent_path = ? || substr(agent_path, ?)
         WHERE bot_id IN (SELECT id FROM bots WHERE project_id = ?) AND (lower(agent_path) = lower(?) OR substr(lower(agent_path), 1, ?) = lower(?))`

	rewriteSharedSQLCI = `UPDATE shared_bots SET workspace = ? || substr(workspace, ?)
             WHERE bot_id IN (SELECT id FROM bots WHERE project_id = ?) AND (lower(workspace) = lower(?) OR substr(lower(workspace), 1, ?) = lower(?))`

	aliasKeysSQL = "SELECT key FROM pane_aliases"

	moveAliasSQL = "UPDATE OR REPLACE pane_aliases SET key = ? WHERE key = ?"
)

type Prober interface {
	ProbeRemoteDir(ctx context.Context, host, path string) (isDir bool, home string, err error)
}

type Relocator struct {
	Store          *db.CoreStore
	Locks          ports.BotLock
	FleetOperators func(ctx context.Context) []string
	Remote         Prober
	LocalHome      func() string
}

var _ core.Relocator = Relocator{}

func bad(reason string) error {
	return &ports.LcError{Kind: ports.LcBadValue, Body: map[string]any{"error": "bad_request", "reason": reason}}
}

func upstream(err error) error {
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error()}
}

func NormalizePath(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if strings.ContainsFunc(p, unicode.IsControl) {
		return "", bad("path_not_absolute")
	}
	if vol := filepath.VolumeName(p); vol != "" && filepath.IsAbs(p) {
		p = filepath.FromSlash(p)
		sep := string(filepath.Separator)
		p = strings.TrimRight(p, sep)
		if p == vol {
			return "", bad("path_not_absolute")
		}
		for _, seg := range strings.Split(p[len(vol):], sep)[1:] {
			if seg == "" || seg == "." || seg == ".." {
				return "", bad("path_not_absolute")
			}
		}
		return p, nil
	}
	if !strings.HasPrefix(p, "/") {
		return "", bad("path_not_absolute")
	}
	p = strings.TrimRight(p, "/")
	if p == "" {
		return "", bad("path_not_absolute")
	}
	for _, seg := range strings.Split(p, "/")[1:] {
		if seg == "" || seg == "." || seg == ".." {
			return "", bad("path_not_absolute")
		}
	}
	return p, nil
}

func SwapPrefix(value, old, new string) (string, bool) {
	if value == old {
		return new, true
	}
	if rest, ok := strings.CutPrefix(value, old); ok && HasSepPrefix(rest) {
		return new + rest, true
	}
	return "", false
}

func HasSepPrefix(s string) bool {
	return strings.HasPrefix(s, "/") || (runtime.GOOS == "windows" && strings.HasPrefix(s, "\\"))
}

func RewriteMDPath(path, old, new, home string) (string, bool) {
	tilde := path == "~" || strings.HasPrefix(path, "~/")
	if !tilde {
		return SwapPrefix(path, old, new)
	}
	if home == "" {
		return "", false
	}
	swapped, ok := SwapPrefix(home+path[1:], old, new)
	if !ok {
		return "", false
	}
	if swapped == home {
		return "~", true
	}
	if rest, ok := strings.CutPrefix(swapped, home); ok && HasSepPrefix(rest) {
		return "~" + rest, true
	}
	return swapped, true
}

func RewriteAliasKey(key, host, old, new string) (string, bool) {
	v, err := serdejson.DecodeAny(key)
	if err != nil {
		return "", false
	}
	arr, ok := v.([]any)
	if !ok || len(arr) == 0 {
		return "", false
	}
	if h, ok := arr[0].(string); !ok || h != host {
		return "", false
	}
	if len(arr) < 2 {
		return "", false
	}
	cwd, ok := arr[1].(string)
	if !ok {
		return "", false
	}
	next, ok := SwapPrefix(strings.TrimRight(cwd, "/"), old, new)
	if !ok {
		return "", false
	}
	arr[1] = next
	out, err := serdejson.MarshalString(arr)
	if err != nil {
		return "", false
	}
	return out, true
}

func (r Relocator) Authorize(ctx context.Context, botID *string) error {
	if botID == nil {
		return nil
	}
	ok, err := r.isFleetOperator(ctx, *botID)
	if err != nil {
		return err
	}
	if ok {
		return nil
	}
	return &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{"error": "forbidden", "reason": "user_only"}}
}

func (r Relocator) isFleetOperator(ctx context.Context, caller string) (bool, error) {
	listed := false
	if r.FleetOperators != nil {
		for _, id := range r.FleetOperators(ctx) {
			if id == caller {
				listed = true
				break
			}
		}
	}
	if !listed {
		return false, nil
	}
	var me *db.Bot
	if err := r.Store.Read(func(q db.CoreConn) error {
		var err error
		me, err = db.Fetch[db.Bot](ctx, q, caller)
		return err
	}); err != nil {
		return false, upstream(err)
	}
	return me != nil && me.DeletedAt == nil && me.ParentBotID == nil && me.ManagedBy != "child", nil
}

func (r Relocator) probe(ctx context.Context, host, path string) (bool, string, error) {
	if host == localHost {
		home := ""
		if r.LocalHome != nil {
			home = strings.TrimRight(r.LocalHome(), "/")
		}
		st, err := os.Stat(path)
		return err == nil && st.IsDir(), home, nil
	}
	if r.Remote == nil {
		return false, "", &ports.LcError{Kind: ports.LcUnavailable, Body: map[string]any{"error": "unavailable", "reason": "not_wired", "what": "remote_probe", "retryable": false}}
	}
	isDir, home, err := r.Remote.ProbeRemoteDir(ctx, host, path)
	return isDir, strings.TrimRight(home, "/"), err
}

func (r Relocator) Prepare(ctx context.Context, projectID, rawPath string) (*core.Relocation, error) {
	rel, err := r.prepare(ctx, projectID, rawPath)
	if errors.Is(err, errJournalClosed) {
		rel, err = r.prepare(ctx, projectID, rawPath)
	}
	if errors.Is(err, errJournalClosed) {
		return nil, upstream(err)
	}
	return rel, err
}

func (r Relocator) prepare(ctx context.Context, projectID, rawPath string) (*core.Relocation, error) {
	newPath, err := NormalizePath(rawPath)
	if err != nil {
		return nil, err
	}
	var project *db.Project
	var live []db.Project
	var open *journal
	if err := r.Store.Read(func(q db.CoreConn) error {
		var err error
		if project, err = db.ProjectByID(ctx, q, projectID); err != nil {
			return err
		}
		if open, err = r.openJournal(ctx, q, projectID); err != nil {
			return err
		}
		live, err = stateview.LiveProjects(ctx, q)
		return err
	}); err != nil {
		return nil, upstream(err)
	}
	if project == nil || project.DeletedAt != nil {
		return nil, &ports.LcError{Kind: ports.LcNotFound, Message: "project"}
	}
	if project.HandedOffTo != nil {
		return nil, ports.NewLcConflict("handed_off", map[string]any{"project_id": projectID, "handed_off_to": *project.HandedOffTo})
	}
	notFound := func(p string) error {
		return &ports.LcError{Kind: ports.LcBadValue, Body: map[string]any{"error": "bad_request", "reason": "path_not_found", "host": project.Host, "path": p}}
	}
	if project.Host == localHost {
		c, err := filepath.EvalSymlinks(newPath)
		if err != nil {
			return nil, notFound(newPath)
		}
		abs, err := filepath.Abs(c)
		if err != nil {
			return nil, notFound(newPath)
		}
		newPath = strings.TrimRight(abs, "/")
	}
	if rel, handled, err := r.resume(ctx, project, open, newPath); handled {
		return rel, err
	}
	old := strings.TrimRight(project.Path, "/")
	if newPath == old {
		return nil, nil
	}
	for _, p := range live {
		if p.ID != projectID && p.Host == project.Host && strings.TrimRight(p.Path, "/") == newPath {
			return nil, ports.NewLcConflict("path_taken", map[string]any{"project_id": projectID, "host": project.Host, "path": newPath})
		}
	}
	isDir, home, err := r.probe(ctx, project.Host, newPath)
	if err != nil {
		return nil, err
	}
	if !isDir {
		return nil, notFound(newPath)
	}
	unlock, err := r.lockIdle(ctx, projectID)
	if err != nil {
		return nil, err
	}
	return &core.Relocation{Old: old, New: newPath, Host: project.Host, Label: project.Label, Home: home, Release: unlock}, nil
}

func (r Relocator) lockIdle(ctx context.Context, projectID string) (func(), error) {
	bots, err := r.projectBots(ctx, projectID)
	if err != nil {
		return nil, err
	}
	ids := make([]ports.BotID, 0, len(bots))
	for _, b := range bots {
		ids = append(ids, b.ID)
	}
	set, err := r.Locks.LockBotsInOrder(ctx, ids)
	if err != nil {
		return nil, err
	}
	running, err := r.runningBots(ctx, projectID)
	if err != nil {
		set.Unlock()
		return nil, err
	}
	if len(running) > 0 {
		set.Unlock()
		return nil, ports.NewLcConflict("bots_running", map[string]any{"project_id": projectID, "bots": running})
	}
	return set.Unlock, nil
}

func (r Relocator) projectBots(ctx context.Context, projectID string) ([]db.Bot, error) {
	var all []db.Bot
	if err := r.Store.Read(func(q db.CoreConn) error {
		var err error
		all, err = db.LiveBots(ctx, q)
		return err
	}); err != nil {
		return nil, upstream(err)
	}
	out := all[:0]
	for _, b := range all {
		if b.ProjectID == projectID {
			out = append(out, b)
		}
	}
	return out, nil
}

func (r Relocator) runningBots(ctx context.Context, projectID string) ([]any, error) {
	bots, err := r.projectBots(ctx, projectID)
	if err != nil {
		return nil, err
	}
	running := []any{}
	err = r.Store.Read(func(q db.CoreConn) error {
		for _, b := range bots {
			run, err := db.ActiveRun(ctx, q, b.ID)
			if err != nil {
				return err
			}
			if run != nil {
				running = append(running, map[string]any{"id": b.ID, "name": b.Name})
			}
		}
		return nil
	})
	if err != nil {
		return nil, upstream(err)
	}
	return running, nil
}

func rewriteSQLs(ci bool, rel core.Relocation) (cwdSQL, attachmentsSQL, sharedSQL string, from int64, prefix string) {
	sep := "/"
	if ci {
		sep = "\\"
	}
	prefix = rel.Old + sep
	from = int64(len([]rune(rel.Old))) + 1
	if ci {
		return rewriteCwdSQLCI, rewriteAttachmentsSQLCI, rewriteSharedSQLCI, from, prefix
	}
	return rewriteCwdSQL, rewriteAttachmentsSQL, rewriteSharedSQL, from, prefix
}

func (r Relocator) RewriteDB(ctx context.Context, projectID string, rel core.Relocation) error {
	ci := runtime.GOOS == "windows" && filepath.VolumeName(rel.Old) != ""
	cwdSQL, attachmentsSQL, sharedSQL, from, prefix := rewriteSQLs(ci, rel)
	return r.Store.Write(ctx, func(q db.CoreConn) error {
		args := []any{rel.New, from, projectID, rel.Old, from, prefix}
		if _, err := q.ExecContext(ctx, cwdSQL, args...); err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, attachmentsSQL, args...); err != nil {
			return err
		}
		rows, err := q.QueryContext(ctx, hasSharedSQL)
		if err != nil {
			return err
		}
		var hasShared bool
		if rows.Next() {
			err = rows.Scan(db.StrictDests(&hasShared)...)
		} else {
			err = rows.Err()
		}
		rows.Close()
		if err != nil {
			return err
		}
		if hasShared {
			if _, err := q.ExecContext(ctx, sharedSQL, args...); err != nil {
				return err
			}
		}
		rows, err = q.QueryContext(ctx, aliasKeysSQL)
		if err != nil {
			return err
		}
		var keys []string
		for rows.Next() {
			var k string
			if err := rows.Scan(db.StrictDests(&k)...); err != nil {
				rows.Close()
				return err
			}
			keys = append(keys, k)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, k := range keys {
			next, ok := RewriteAliasKey(k, rel.Host, rel.Old, rel.New)
			if !ok {
				continue
			}
			if _, err := q.ExecContext(ctx, moveAliasSQL, next, k); err != nil {
				return err
			}
		}
		return completeJournal(ctx, q, rel.Intent)
	})
}
