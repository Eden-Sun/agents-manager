package agycopy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hostexec"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/transcript"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	remoteTimeout      = 30 * time.Second
	remoteStdinTimeout = 120 * time.Second
	localTimeout       = 365 * 24 * time.Hour
	removeTimeout      = 60 * time.Second
	outputLimit        = int64(4) << 30
)

type Hosts interface {
	Fence(ctx context.Context, host string) (*ports.HostFence, error)
	Connected(ctx context.Context, fence ports.HostFence) bool
	Home(ctx context.Context, fence ports.HostFence) (string, error)
	RemotePath(ctx context.Context, fence ports.HostFence) string
}

type Identities interface {
	ForHost(ctx context.Context, host, name string) (*ports.IdentityInfo, error)
	LocalHome() string
}

type Deps struct {
	Store      *db.CoreStore
	Exec       ports.HostExecPort
	Hosts      Hosts
	Identities Identities
}

type Service struct{ d Deps }

func New(d Deps) (*Service, error) {
	var missing []string
	v := reflect.ValueOf(d)
	for i := range v.NumField() {
		f := v.Field(i)
		if f.Kind() == reflect.Interface && !f.IsNil() {
			f = f.Elem()
		}
		switch f.Kind() {
		case reflect.Interface, reflect.Pointer, reflect.Map, reflect.Func:
			if f.IsNil() {
				missing = append(missing, v.Type().Field(i).Name)
			}
		}
	}
	if len(missing) > 0 {
		return nil, errors.New("agycopy 缺依賴：" + strings.Join(missing, "、"))
	}
	return &Service{d: d}, nil
}

type contextError struct {
	msg   string
	cause error
}

func (e *contextError) Error() string { return e.msg }
func (e *contextError) Unwrap() error { return e.cause }

type site struct {
	host   string
	fence  ports.HostFence
	prefix string
	agyDir string
}

func (t site) local() bool { return t.host == hostexec.LocalHost }

func joinPath(base, name string) string {
	if base == "" || strings.HasSuffix(base, "/") {
		return base + name
	}
	return base + "/" + name
}

type siteErr struct {
	identity bool
	cause    error
}

func (e *siteErr) Error() string { return e.cause.Error() }
func (e *siteErr) Unwrap() error { return e.cause }

func (e *siteErr) identityFault() bool { return e != nil && e.identity }

func (s *Service) site(ctx context.Context, host string, identity *string) (site, *siteErr) {
	identityHome, hasIdentityHome := "", false
	if identity != nil {
		if name := strings.TrimSpace(*identity); name != "" {
			id, err := s.d.Identities.ForHost(ctx, host, name)
			if err != nil {
				return site{}, &siteErr{identity: true, cause: fmt.Errorf("identity `%s` on `%s` unreadable: %w", name, host, err)}
			}
			if id == nil {
				return site{}, &siteErr{identity: true, cause: fmt.Errorf("identity `%s` on `%s` not found", name, host)}
			}
			if id.Kind != "agy" {
				return site{}, &siteErr{identity: true, cause: fmt.Errorf("identity `%s` on `%s` is kind `%s`, not agy", name, host, id.Kind)}
			}
			identityHome, hasIdentityHome = tools.AgyIdentityHome(id.Env)
		}
	}
	fence, err := s.d.Hosts.Fence(ctx, host)
	if err != nil || fence == nil {
		return site{}, &siteErr{cause: fmt.Errorf("agy home on `%s` is unknown or the host is not connected", host)}
	}
	t := site{host: host, fence: *fence}
	home := ""
	if t.local() {
		if home = s.d.Identities.LocalHome(); home == "" {
			return site{}, &siteErr{cause: fmt.Errorf("agy home on `%s` is unknown or the host is not connected", host)}
		}
	} else {
		if !s.d.Hosts.Connected(ctx, *fence) {
			return site{}, &siteErr{cause: fmt.Errorf("agy home on `%s` is unknown or the host is not connected", host)}
		}
		if home, err = s.d.Hosts.Home(ctx, *fence); err != nil {
			slog.Debug("agy transcript: remote home unknown", "host", host, "error", err)
			return site{}, &siteErr{cause: fmt.Errorf("agy home on `%s` is unknown or the host is not connected", host)}
		}
		t.prefix = hosts.RemotePathPrefix(s.d.Hosts.RemotePath(ctx, *fence))
	}
	if hasIdentityHome {
		home = config.ExpandHome(identityHome, home)
	}
	t.agyDir = joinPath(joinPath(home, ".gemini"), "antigravity-cli")
	return t, nil
}

func (s *Service) runOn(ctx context.Context, t site, script string) (string, error) {
	return s.exec(ctx, t, script, nil, remoteTimeout)
}

func (s *Service) runOnStdin(ctx context.Context, t site, script string, data []byte) (string, error) {
	return s.exec(ctx, t, script, data, remoteStdinTimeout)
}

func (s *Service) exec(ctx context.Context, t site, script string, stdin []byte, timeout time.Duration) (string, error) {
	if t.local() {
		timeout = localTimeout
	}
	ctx = ports.WithExecOutputLimit(ports.WithExecBudget(ctx, timeout), outputLimit)
	res, err := s.d.Exec.Exec(ctx, t.fence, t.prefix+script, stdin)
	if err != nil {
		return "", err
	}
	stderr := strings.TrimSpace(res.Stderr)
	if res.ExitCode != 0 {
		if t.local() {
			return "", errors.New(res.Stdout + stderr)
		}
		if stderr == "" {
			stderr = "no stderr"
		}
		return "", fmt.Errorf("ssh %s failed (exit status: %d): %s", t.host, res.ExitCode, stderr)
	}
	if res.StdoutTruncated {
		return "", fmt.Errorf("agy copy output on `%s` was truncated", t.host)
	}
	return res.Stdout, nil
}

func sqlite3Missing(host string, err error) error {
	for e := err; e != nil; e = errors.Unwrap(e) {
		if strings.Contains(e.Error(), sqlite3Mark) {
			return fmt.Errorf("%s: `%s` 上沒有 sqlite3 指令，無法複製 agy 對話", SQLite3Missing, host)
		}
	}
	return err
}

func IsSQLite3Missing(err error) bool {
	return err != nil && strings.HasPrefix(err.Error(), SQLite3Missing)
}

type OrphanCopyError struct {
	ID    string
	cause error
}

func (e *OrphanCopyError) Error() string {
	if e.cause == nil {
		return "agy copy abandoned: " + e.ID
	}
	return e.cause.Error()
}
func (e *OrphanCopyError) Unwrap() error { return e.cause }

func (s *Service) removeConfirmed(ctx context.Context, t site, id string) bool {
	out, err := s.runOn(ctx, t, RemoveScript(t.agyDir, []string{id}))
	if err != nil {
		return false
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(strings.TrimPrefix(line, goneMark)) == id && strings.HasPrefix(line, goneMark) {
			return true
		}
	}
	return false
}

func (s *Service) abandon(ctx context.Context, t site, id string, cause error) error {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeTimeout)
	defer cancel()
	if s.removeConfirmed(rctx, t, id) {
		return cause
	}
	return &OrphanCopyError{ID: id, cause: cause}
}

func (s *Service) DiscardOrRegisterBase(ctx context.Context, host string, identity *string, botID, id string) {
	t, serr := s.site(context.WithoutCancel(ctx), host, identity)
	if serr == nil {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), removeTimeout)
		defer cancel()
		if s.removeConfirmed(rctx, t, id) {
			return
		}
	}
	if serr := s.d.Store.Write(context.WithoutCancel(ctx), func(q db.CoreConn) error {
		return RecordCopy(context.WithoutCancel(ctx), q, id, botID, host, identity, "base", nil)
	}); serr != nil {
		slog.Warn("agy copies: could not discard or register the abandoned copy; it needs manual removal", "host", host, "bot", botID, "copy", id, "error", serr)
	}
}

func (s *Service) CloneConversation(ctx context.Context, host string, identity *string, src string, cwd *string) (string, error) {
	if !transcript.AgyValidSessionID(src) {
		return "", fmt.Errorf("bad conversation id `%s`", src)
	}
	t, serr := s.site(ctx, host, identity)
	if serr != nil {
		return "", serr.cause
	}
	next := NewConversationID()
	out, err := s.runOn(ctx, t, CloneScript(t.agyDir, src, next))
	if err != nil {
		return "", s.abandon(ctx, t, next, sqlite3Missing(host, err))
	}
	if strings.Contains(out, sqlite3Mark) {
		return "", s.abandon(ctx, t, next, sqlite3Missing(host, errors.New(out)))
	}
	if !strings.Contains(out, cloneOK) {
		return "", s.abandon(ctx, t, next, fmt.Errorf("conversation copy did not finish: %s", strings.TrimSpace(out)))
	}
	if cwd == nil || strings.TrimSpace(*cwd) == "" {
		return next, nil
	}
	dir := strings.TrimSpace(*cwd)
	if err := s.retarget(ctx, t, strings.TrimRight(t.agyDir, "/")+"/conversations/"+next+".db", dir); err != nil {
		return "", s.abandon(ctx, t, next, &contextError{msg: fmt.Sprintf("could not move the copied conversation `%s` to `%s`", next, dir), cause: err})
	}
	return next, nil
}

func (s *Service) retarget(ctx context.Context, t site, dbPath, cwd string) error {
	f := hosts.SHQuote(dbPath)
	query := func(q string) (string, error) {
		return s.runOn(ctx, t, "sqlite3 -batch -bail -noheader "+f+" "+hosts.SHQuote(q))
	}
	out, err := query(ColumnsSQL)
	if err != nil {
		return err
	}
	probe := ParseProbe(out)
	if !probe.HasWorkspaceBlob() {
		return nil
	}
	if out, err = query(WorkspaceSQL); err != nil {
		return err
	}
	old := ParseProbe(out).Workspace
	if old == nil {
		return nil
	}
	pats := Patterns(*old, cwd)
	cellsQuery, ok := CellsSQL(probe.Columns, pats)
	if !ok {
		return nil
	}
	cells, err := query(cellsQuery)
	if err != nil {
		return err
	}
	update, n := UpdateSQL(cells, pats)
	if n == 0 {
		return nil
	}
	if out, err = s.runOnStdin(ctx, t, "sqlite3 -batch -bail "+f+" && echo "+cloneOK, []byte(update)); err != nil {
		return err
	}
	if !strings.Contains(out, cloneOK) {
		return fmt.Errorf("workspace rewrite did not finish: %s", strings.TrimSpace(out))
	}
	slog.Info("agy copy: moved the conversation's workspace to the bot's current directory", "db", dbPath, "from", *old, "to", cwd, "cells", n)
	return nil
}

func RecordCopy(ctx context.Context, q db.CoreConn, id, botID, host string, identity *string, purpose string, runID *string) error {
	_, err := q.ExecContext(ctx, "INSERT OR REPLACE INTO agy_conversation_copies (id, bot_id, host, identity, purpose, run_id, created_at) VALUES (?,?,?,?,?,?,?)",
		id, botID, host, identity, purpose, runID, db.Now())
	return err
}

type copyRow struct {
	id       string
	host     string
	identity *string
}

const sqlStaleCopies = `SELECT c.id, c.host, c.identity FROM agy_conversation_copies c LEFT JOIN bots b ON b.id = c.bot_id
          WHERE (?1 IS NULL OR c.bot_id = ?1)
            AND (b.id IS NULL OR b.deleted_at IS NOT NULL
              OR (c.purpose = 'base' AND NOT EXISTS (SELECT 1 FROM bot_base_snapshots s WHERE s.bot_id = c.bot_id AND s.session_id = c.id))
              OR (c.purpose = 'run'
                  AND c.id <> (SELECT n.id FROM agy_conversation_copies n WHERE n.bot_id = c.bot_id AND n.purpose = 'run' ORDER BY n.created_at DESC, n.rowid DESC LIMIT 1)
                  AND NOT EXISTS (SELECT 1 FROM runs r WHERE r.state = 'running' AND r.ended_at IS NULL AND (r.native_session_id = c.id OR r.resume_session_id = c.id))))`

func (s *Service) staleCopies(ctx context.Context, botID *string) ([]copyRow, error) {
	var out []copyRow
	err := s.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlStaleCopies, botID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c copyRow
			if err := rows.Scan(&c.id, &c.host, &c.identity); err != nil {
				return err
			}
			out = append(out, c)
		}
		return rows.Err()
	})
	return out, err
}

type copyGroup struct {
	host     string
	identity *string
	ids      []string
}

func groupCopies(copies []copyRow) []copyGroup {
	before := func(a, b copyRow) bool {
		switch {
		case a.host != b.host:
			return a.host < b.host
		case a.identity == nil || b.identity == nil:
			return a.identity == nil && b.identity != nil
		}
		return *a.identity < *b.identity
	}
	sort.SliceStable(copies, func(i, j int) bool { return before(copies[i], copies[j]) })
	var out []copyGroup
	for i, c := range copies {
		if i == 0 || before(copies[i-1], c) {
			out = append(out, copyGroup{host: c.host, identity: c.identity})
		}
		g := &out[len(out)-1]
		g.ids = append(g.ids, c.id)
	}
	return out
}

func (s *Service) forget(ctx context.Context, id string) error {
	return s.d.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "DELETE FROM agy_conversation_copies WHERE id = ?", id)
		return err
	})
}

func (s *Service) SweepCopies(ctx context.Context, botID *string) (int, error) {
	copies, err := s.staleCopies(ctx, botID)
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, g := range groupCopies(copies) {
		t, serr := s.site(ctx, g.host, g.identity)
		if serr != nil {
			if serr.identityFault() {
				name := ""
				if g.identity != nil {
					name = *g.identity
				}
				slog.Warn("agy copies: identity unavailable; registrations kept for a later sweep", "host", g.host, "identity", name, "copies", len(g.ids), "error", serr.cause)
			}
			continue
		}
		listed := map[string]bool{}
		for _, id := range g.ids {
			listed[id] = true
			if !transcript.AgyValidSessionID(id) {
				if err := s.forget(ctx, id); err != nil {
					return removed, err
				}
			}
		}
		out, err := s.runOn(ctx, t, RemoveScript(t.agyDir, g.ids))
		if err != nil {
			slog.Warn("agy copies: removal failed; will retry", "host", g.host, "error", err)
			continue
		}
		for _, line := range strings.Split(out, "\n") {
			rest, ok := strings.CutPrefix(line, goneMark)
			if !ok {
				continue
			}
			if id := strings.TrimSpace(rest); listed[id] {
				if err := s.forget(ctx, id); err != nil {
					return removed, err
				}
				removed++
			}
		}
	}
	if removed > 0 {
		bot := ""
		if botID != nil {
			bot = *botID
		}
		slog.Info("agy copies: removed conversation copies no longer needed", "removed", removed, "bot", bot)
	}
	return removed, nil
}
