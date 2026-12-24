package agycopy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/bottrash"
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
	outputLimit        = int64(4) << 30
)

type Hosts interface {
	Fence(ctx context.Context, host string) (*ports.HostFence, error)
	Connected(ctx context.Context, fence ports.HostFence) bool
	Home(ctx context.Context, fence ports.HostFence) (string, error)
	RemotePath(ctx context.Context, fence ports.HostFence) string
}

type Identities interface {
	ForHost(ctx context.Context, host, name string) *ports.IdentityInfo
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
		kind := f.Kind()
		if kind == reflect.Interface || kind == reflect.Pointer || kind == reflect.Map || kind == reflect.Func {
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

func (s *Service) site(ctx context.Context, host string, identity *string) (site, bool) {
	identityHome, hasIdentityHome := "", false
	if identity != nil {
		if name := strings.TrimSpace(*identity); name != "" {
			if id := s.d.Identities.ForHost(ctx, host, name); id != nil && id.Kind == "agy" {
				identityHome, hasIdentityHome = tools.AgyIdentityHome(id.Env)
			}
		}
	}
	fence, err := s.d.Hosts.Fence(ctx, host)
	if err != nil || fence == nil {
		return site{}, false
	}
	t := site{host: host, fence: *fence}
	home := ""
	if t.local() {
		if home = s.d.Identities.LocalHome(); home == "" {
			return site{}, false
		}
	} else {
		if !s.d.Hosts.Connected(ctx, *fence) {
			return site{}, false
		}
		if home, err = s.d.Hosts.Home(ctx, *fence); err != nil {
			slog.Debug("agy transcript: remote home unknown", "host", host, "error", err)
			return site{}, false
		}
		t.prefix = hosts.RemotePathPrefix(s.d.Hosts.RemotePath(ctx, *fence))
	}
	if hasIdentityHome {
		home = config.ExpandHome(identityHome, home)
	}
	t.agyDir = joinPath(joinPath(home, ".gemini"), "antigravity-cli")
	return t, true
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

func (s *Service) siteForCopy(ctx context.Context, host string, identity *string, src string) (site, error) {
	if !transcript.AgyValidSessionID(src) {
		return site{}, fmt.Errorf("bad conversation id `%s`", src)
	}
	t, ok := s.site(ctx, host, identity)
	if !ok {
		return site{}, fmt.Errorf("agy home on `%s` is unknown or the host is not connected", host)
	}
	return t, nil
}

func (s *Service) CloneConversation(ctx context.Context, host string, identity *string, src string, cwd *string) (string, error) {
	t, err := s.siteForCopy(ctx, host, identity, src)
	if err != nil {
		return "", err
	}
	next := NewConversationID()
	if err := s.cloneInto(ctx, t, src, next, cwd); err != nil {
		return "", err
	}
	return next, nil
}

type Owner struct {
	BotID    string
	Host     string
	Identity *string
	Purpose  string
	RunID    *string
}

var held = struct {
	sync.Mutex
	ids map[string]struct{}
}{ids: map[string]struct{}{}}

func hold(id string) func() {
	held.Lock()
	held.ids[id] = struct{}{}
	held.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			held.Lock()
			delete(held.ids, id)
			held.Unlock()
		})
	}
}

func (s *Service) CloneRegistered(ctx context.Context, o Owner, src string, cwd *string) (string, func(), error) {
	t, err := s.siteForCopy(ctx, o.Host, o.Identity, src)
	if err != nil {
		return "", func() {}, err
	}
	next := NewConversationID()
	release := hold(next)
	if err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "INSERT INTO agy_conversation_copies (id, bot_id, host, identity, purpose, run_id, created_at) VALUES (?,?,?,?,?,?,'')",
			next, o.BotID, o.Host, o.Identity, o.Purpose, o.RunID)
		return err
	}); err != nil {
		release()
		return "", func() {}, err
	}
	if err := s.cloneInto(ctx, t, src, next, cwd); err != nil {
		s.discard(ctx, t, next)
		release()
		return "", func() {}, err
	}
	return next, release, nil
}

func (s *Service) discard(ctx context.Context, t site, id string) {
	out, err := s.runOn(ctx, t, RemoveScript(t.agyDir, []string{id}))
	if err != nil {
		slog.Warn("agy copy: a failed copy could not be removed yet; the sweep will retry", "host", t.host, "id", id, "error", err)
		return
	}
	for _, line := range strings.Split(out, "\n") {
		if rest, ok := strings.CutPrefix(line, goneMark); ok && strings.TrimSpace(rest) == id {
			if err := s.forget(ctx, id); err != nil {
				slog.Warn("agy copy: a removed copy is still registered; the sweep will retry", "id", id, "error", err)
			}
			return
		}
	}
}

func (s *Service) cloneInto(ctx context.Context, t site, src, next string, cwd *string) error {
	out, err := s.runOn(ctx, t, CloneScript(t.agyDir, src, next))
	if err != nil {
		return sqlite3Missing(t.host, err)
	}
	if strings.Contains(out, sqlite3Mark) {
		return sqlite3Missing(t.host, errors.New(out))
	}
	if !strings.Contains(out, cloneOK) {
		return fmt.Errorf("conversation copy did not finish: %s", strings.TrimSpace(out))
	}
	if cwd == nil || strings.TrimSpace(*cwd) == "" {
		return nil
	}
	dir := strings.TrimSpace(*cwd)
	if err := s.retarget(ctx, t, strings.TrimRight(t.agyDir, "/")+"/conversations/"+next+".db", dir); err != nil {
		_, _ = s.runOn(ctx, t, RemoveScript(t.agyDir, []string{next}))
		return &contextError{msg: fmt.Sprintf("could not move the copied conversation `%s` to `%s`", next, dir), cause: err}
	}
	return nil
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
            AND (b.id IS NULL OR (b.deleted_at IS NOT NULL AND julianday(b.deleted_at) <= julianday(?2))
              OR c.created_at = ''
              OR (c.purpose = 'base' AND NOT EXISTS (SELECT 1 FROM bot_base_snapshots s WHERE s.bot_id = c.bot_id AND s.session_id = c.id))
              OR (c.purpose = 'run'
                  AND c.id <> (SELECT n.id FROM agy_conversation_copies n WHERE n.bot_id = c.bot_id AND n.purpose = 'run' AND n.created_at <> '' ORDER BY n.created_at DESC, n.rowid DESC LIMIT 1)
                  AND NOT EXISTS (SELECT 1 FROM runs r WHERE r.state = 'running' AND r.ended_at IS NULL AND (r.native_session_id = c.id OR r.resume_session_id = c.id))))`

func (s *Service) staleCopies(ctx context.Context, botID *string) ([]copyRow, error) {
	var out []copyRow
	held.Lock()
	defer held.Unlock()
	err := s.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlStaleCopies, botID, db.IsoIn(-int64(bottrash.KeepDuration()/time.Second)))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c copyRow
			if err := rows.Scan(db.StrictDests(&c.id, &c.host, &c.identity)...); err != nil {
				return err
			}
			if _, busy := held.ids[c.id]; !busy {
				out = append(out, c)
			}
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
		t, ok := s.site(ctx, g.host, g.identity)
		if !ok {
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
