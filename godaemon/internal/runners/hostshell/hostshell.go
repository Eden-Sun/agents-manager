package hostshell

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/dbview"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/panelive"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/reconcile"
)

const (
	MaxPerHost   = 8
	MaxTextBytes = 256 * 1024
	MaxKeys      = 64
	maxKeyLen    = 32
	shellLabel   = "shell"
	echoLines    = 200

	sqlLiveProjects = "SELECT host, path, workspace_id FROM projects WHERE deleted_at IS NULL ORDER BY position, created_at"
	sqlTrackedPane  = "SELECT kind, workspace_id, tab_id, cwd, first_seen, listen_ports FROM panes WHERE host=? AND pane_id=?"

	msgReadOnly     = "這顆 pane 有 listen port，只能看不能打字"
	msgReadOnlyFmt  = "這顆 pane 在 listen %s，只能看不能打字（送 Ctrl-C 就是把它關掉）"
	msgStateUnknown = "無法確認這顆 pane 現在的狀態（是不是在 listen、裡面有沒有 agent），請稍後再試"
	msgAgentPane    = "這顆 pane 正在跑 agent，請走 bot 對話"
)

var ErrNotReady = errors.New("hostshell: dependencies are not wired")

type Shell struct {
	Host         string
	HerdrSession string
	WorkspaceID  string
	TabID        string
	PaneID       string
	CWD          string
	CreatedAt    string
}

type Access int

const (
	View Access = iota
	Type
)

type LiveVerdict = panelive.Verdict

const (
	Typeable = panelive.Typeable
	ReadOnly = panelive.ReadOnly
	Agent    = panelive.Agent
	Gone     = panelive.Gone
)

type Hosts interface {
	ClientFor(ctx context.Context, host string) (ports.HostFence, ports.SessionID, error)
	SessionForHost(ctx context.Context, host string) (ports.SessionID, bool)
	Home(ctx context.Context, host string) (string, error)
}

type Herdr interface {
	PaneGet(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) (*ports.HerdrPaneInfo, error)
	PaneRead(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string, source ports.PaneReadSource, lines uint32) (ports.HerdrPaneRead, error)
	PaneReadANSI(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string, source ports.PaneReadSource, lines uint32) (ports.HerdrPaneRead, error)
	PaneSize(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) (ports.HerdrLayoutPane, bool, error)
	PaneShell(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) (ports.HerdrPaneShell, error)
	PaneSendText(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID, text string) error
	PaneSendKeys(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string, keys []string) error
	WorkspaceGet(ctx context.Context, fence ports.HostFence, session ports.SessionID, workspaceID string) (*ports.HerdrWorkspaceInfo, error)
	WorkspaceCreate(ctx context.Context, fence ports.HostFence, session ports.SessionID, cwd, label string, env map[string]string) (ports.HerdrWorkspaceInfo, ports.HerdrPaneInfo, error)
	TabCreate(ctx context.Context, fence ports.HostFence, session ports.SessionID, workspaceID, cwd, label string, env map[string]string) (ports.HerdrPaneInfo, error)
}

type Probe interface {
	ShellTree(ctx context.Context, host ports.HostID, shellPID int32) (string, error)
	ListenPorts(ctx context.Context, host ports.HostID, pids []int32) ([]uint16, bool, error)
}

type SpawnHints interface {
	ForHost(ctx context.Context, host ports.HostID) (map[string]ports.BotID, error)
}

type TrackedPanes interface {
	CloseTracked(ctx context.Context, host, paneID string, confirmed bool) (map[string]any, error)
	CloseAndConfirm(ctx context.Context, fence ports.HostFence, session ports.SessionID, workspace, tab *string, paneID string) error
}

type SideEffects interface {
	ClearShellDraft(ctx context.Context, host, paneID string)
	ForgetLogin(host, paneID string)
	WakeStream(host, paneID string)
}

type Deps struct {
	Store   *db.CoreStore
	Hosts   Hosts
	Herdr   Herdr
	Probe   Probe
	Hints   SpawnHints
	Tracked TrackedPanes
	Side    SideEffects
	Live    *panelive.Cache
	Now     func() time.Time

	afterQuotaCheck func(host string)
}

type Service struct {
	deps Deps

	mu     sync.Mutex
	shells []Shell
	open   map[string]chan struct{}
}

func New(deps Deps) (*Service, error) {
	if deps.Store == nil || deps.Hosts == nil || deps.Herdr == nil || deps.Probe == nil || deps.Hints == nil || deps.Tracked == nil || deps.Side == nil {
		return nil, ErrNotReady
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	s := &Service{deps: deps, open: map[string]chan struct{}{}}
	if s.deps.Live == nil {
		s.deps.Live = panelive.New(func() time.Time { return s.deps.Now() })
	}
	return s, nil
}

func bad(msg string) *ports.LcError { return &ports.LcError{Kind: ports.LcBad, Message: msg} }

func notFound(what string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcNotFound, Message: what}
}

func up(err error) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error(), Cause: err}
}

func lcOf(err error) error {
	var lc *ports.LcError
	if errors.As(err, &lc) {
		return lc
	}
	return up(err)
}

func isNotFound(err error) bool {
	var lc *ports.LcError
	return errors.As(err, &lc) && lc.Kind == ports.LcNotFound
}

func CheckText(text string) error {
	if len(text) > MaxTextBytes {
		return bad(fmt.Sprintf("text is too long (%d bytes, max %d)", len(text), MaxTextBytes))
	}
	return nil
}

func CheckKeys(keys []string) error {
	if len(keys) == 0 {
		return bad("keys must not be empty")
	}
	if len(keys) > MaxKeys {
		return bad(fmt.Sprintf("too many keys (%d, max %d)", len(keys), MaxKeys))
	}
	for _, k := range keys {
		if k == "" || utf8.RuneCountInString(k) > maxKeyLen || strings.IndexFunc(k, func(c rune) bool { return unicode.IsControl(c) || unicode.IsSpace(c) }) >= 0 {
			return bad(fmt.Sprintf("bad key name %s", core.RustStrDebug(k)))
		}
	}
	return nil
}

func Allowed(kind string, readOnly bool, access Access) bool {
	switch kind {
	case "shell", "service":
		return access == View || !readOnly
	}
	return false
}

func readOnlyError(listen []uint16) *ports.LcError {
	if listen == nil {
		listen = []uint16{}
	}
	parts := make([]string, len(listen))
	for i, p := range listen {
		parts[i] = strconv.Itoa(int(p))
	}
	message := msgReadOnly
	if len(parts) > 0 {
		message = fmt.Sprintf(msgReadOnlyFmt, strings.Join(parts, ", "))
	}
	return &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{"error": "read_only_pane", "listen_ports": listen, "message": message}}
}

func stateUnknownError() *ports.LcError {
	return ports.NewLcConflict("pane_state_unknown", map[string]any{"retryable": true, "message": msgStateUnknown})
}

func agentPaneError() *ports.LcError {
	return &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{"error": "agent_pane", "message": msgAgentPane}}
}

func TypingDecision(live *LiveVerdict, local bool, kind string, storedPorts []uint16) error {
	if live == nil {
		return stateUnknownError()
	}
	switch *live {
	case Gone:
		return notFound("shell")
	case Agent:
		return agentPaneError()
	case ReadOnly:
		return readOnlyError(nil)
	case Typeable:
	}
	if !local && (kind == "service" || len(storedPorts) > 0) {
		return readOnlyError(storedPorts)
	}
	return nil
}

func samePane(reg Shell, now *ports.HerdrPaneInfo) bool {
	return (reg.WorkspaceID == "" || now.WorkspaceID == reg.WorkspaceID) && (reg.TabID == "" || now.TabID == reg.TabID)
}

func hasAgent(p *ports.HerdrPaneInfo) bool { return p.Agent != nil && *p.Agent != "" }

func (s *Service) find(host, paneID string) (Shell, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sh := range s.shells {
		if sh.Host == host && sh.PaneID == paneID {
			return sh, true
		}
	}
	return Shell{}, false
}

type OwnPane struct {
	WorkspaceID string
	PaneID      string
}

func (s *Service) OwnPanes(host string) []OwnPane {
	var out []OwnPane
	for _, sh := range s.forHost(host) {
		out = append(out, OwnPane{WorkspaceID: sh.WorkspaceID, PaneID: sh.PaneID})
	}
	return out
}

func (s *Service) forHost(host string) []Shell {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Shell
	for _, sh := range s.shells {
		if sh.Host == host {
			out = append(out, sh)
		}
	}
	return out
}

func (s *Service) drop(host string, panes ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := s.shells[:0]
	for _, sh := range s.shells {
		gone := false
		if sh.Host == host {
			for _, p := range panes {
				if sh.PaneID == p {
					gone = true
					break
				}
			}
		}
		if !gone {
			kept = append(kept, sh)
		}
	}
	s.shells = kept
}

func (s *Service) Register(sh Shell) {
	s.mu.Lock()
	s.shells = append(s.shells, sh)
	s.mu.Unlock()
}

func (s *Service) IsLive(host, paneID, createdAt string) bool {
	sh, ok := s.find(host, paneID)
	return ok && sh.CreatedAt == createdAt
}

func (s *Service) ForgetLive(host, paneID string) {
	s.deps.Live.Forget(host, paneID)
}

type project struct {
	host, path string
	workspace  sql.NullString
}

func (s *Service) liveProjects(ctx context.Context) ([]project, error) {
	var out []project
	err := s.deps.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlLiveProjects)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p project
			if err := rows.Scan(db.StrictDests(&p.host, &p.path, &p.workspace)...); err != nil {
				return err
			}
			out = append(out, p)
		}
		return rows.Err()
	})
	return out, err
}

func (s *Service) defaultCWD(ctx context.Context, host string) (string, error) {
	projects, err := s.liveProjects(ctx)
	if err != nil {
		return "", up(err)
	}
	for _, p := range projects {
		if p.host == host {
			return p.path, nil
		}
	}
	home, err := s.deps.Hosts.Home(ctx, host)
	if err != nil {
		return "", lcOf(err)
	}
	return home, nil
}

func (s *Service) acquirePane(ctx context.Context, fence ports.HostFence, session ports.SessionID, host, cwd string) (ports.HerdrPaneInfo, error) {
	projects, err := s.liveProjects(ctx)
	if err != nil {
		return ports.HerdrPaneInfo{}, up(err)
	}
	for _, p := range projects {
		if p.host != host || !p.workspace.Valid || strings.TrimSpace(p.workspace.String) == "" {
			continue
		}
		ws, err := s.deps.Herdr.WorkspaceGet(ctx, fence, session, p.workspace.String)
		if err != nil {
			return ports.HerdrPaneInfo{}, up(err)
		}
		if ws != nil {
			pane, err := s.deps.Herdr.TabCreate(ctx, fence, session, p.workspace.String, cwd, shellLabel, map[string]string{})
			if err != nil {
				return ports.HerdrPaneInfo{}, up(err)
			}
			return pane, nil
		}
	}
	_, root, err := s.deps.Herdr.WorkspaceCreate(ctx, fence, session, cwd, shellLabel, map[string]string{})
	if err != nil {
		return ports.HerdrPaneInfo{}, up(err)
	}
	return root, nil
}

func (s *Service) lockOpen(ctx context.Context, host string) (func(), error) {
	s.mu.Lock()
	ch, ok := s.open[host]
	if !ok {
		ch = make(chan struct{}, 1)
		s.open[host] = ch
	}
	s.mu.Unlock()
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, up(ctx.Err())
	}
}

func (s *Service) Open(ctx context.Context, host string, cwd *string) (Shell, error) {
	fence, session, err := s.deps.Hosts.ClientFor(ctx, host)
	if err != nil {
		return Shell{}, lcOf(err)
	}
	unlock, err := s.lockOpen(ctx, host)
	if err != nil {
		return Shell{}, err
	}
	defer unlock()
	if len(s.forHost(host)) >= MaxPerHost {
		return Shell{}, ports.NewLcConflict("too_many_shells", map[string]any{"host": host, "max": MaxPerHost})
	}
	if s.deps.afterQuotaCheck != nil {
		s.deps.afterQuotaCheck(host)
	}
	dir := ""
	if cwd != nil {
		dir = strings.TrimFunc(*cwd, unicode.IsSpace)
	}
	if dir == "" {
		if dir, err = s.defaultCWD(ctx, host); err != nil {
			return Shell{}, err
		}
	}
	pane, err := s.acquirePane(ctx, fence, session, host, dir)
	if err != nil {
		return Shell{}, err
	}
	if pane.Cwd != "" {
		dir = pane.Cwd
	}
	sh := Shell{
		Host: host, HerdrSession: string(session), WorkspaceID: pane.WorkspaceID, TabID: pane.TabID,
		PaneID: pane.ID, CWD: dir, CreatedAt: db.Now(),
	}
	s.Register(sh)
	slog.Info("opened a host shell", "host", host, "pane_id", sh.PaneID, "cwd", sh.CWD)
	return sh, nil
}

func (s *Service) List(ctx context.Context, host string) ([]Shell, error) {
	fence, session, err := s.deps.Hosts.ClientFor(ctx, host)
	if err != nil {
		return nil, lcOf(err)
	}
	var alive []Shell
	var dead []string
	for _, sh := range s.forHost(host) {
		p, err := s.deps.Herdr.PaneGet(ctx, fence, session, sh.PaneID)
		if err == nil && (p == nil || !samePane(sh, p)) {
			dead = append(dead, sh.PaneID)
			continue
		}
		alive = append(alive, sh)
	}
	if len(dead) > 0 {
		s.drop(host, dead...)
		for _, paneID := range dead {
			s.deps.Side.ClearShellDraft(ctx, host, paneID)
		}
	}
	return alive, nil
}

func (s *Service) botManaged(ctx context.Context, host, paneID string) (bool, error) {
	session, _ := s.deps.Hosts.SessionForHost(ctx, host)
	var active []db.Run
	if err := s.deps.Store.Read(func(q db.CoreConn) error {
		var err error
		active, err = db.ActiveRunsForPane(ctx, q, host, paneID, string(session), string(session))
		return err
	}); err != nil {
		return false, err
	}
	if len(active) > 0 {
		return true, nil
	}
	hints, err := s.deps.Hints.ForHost(ctx, ports.HostID(host))
	if err != nil {
		return false, err
	}
	_, hinted := hints[paneID]
	return hinted, nil
}

func (s *Service) agentOwnsPane(ctx context.Context, host, paneID string, p *ports.HerdrPaneInfo) bool {
	if !hasAgent(p) {
		return false
	}
	managed, err := s.botManaged(ctx, host, paneID)
	return err != nil || managed
}

func (s *Service) LiveVerdict(ctx context.Context, host, paneID, workspace, tab string) *LiveVerdict {
	verdict := func(v LiveVerdict) *LiveVerdict { return &v }
	fence, session, err := s.deps.Hosts.ClientFor(ctx, host)
	if err != nil {
		return nil
	}
	pane, err := s.deps.Herdr.PaneGet(ctx, fence, session, paneID)
	if err != nil {
		return nil
	}
	if pane == nil {
		return verdict(Gone)
	}
	if (workspace != "" && pane.WorkspaceID != workspace) || (tab != "" && pane.TabID != tab) {
		return verdict(Gone)
	}
	if s.agentOwnsPane(ctx, host, paneID, pane) {
		return verdict(Agent)
	}
	if host != dbview.LocalHost {
		return verdict(Typeable)
	}
	if s.deps.Live.FreshReadOnly(host, paneID) {
		return verdict(ReadOnly)
	}
	shell, err := s.deps.Herdr.PaneShell(ctx, fence, session, paneID)
	if err != nil || shell.ShellPID == nil || *shell.ShellPID < math.MinInt32 || *shell.ShellPID > math.MaxInt32 {
		return nil
	}
	dump, err := s.deps.Probe.ShellTree(ctx, ports.HostID(host), int32(*shell.ShellPID))
	if err != nil {
		return nil
	}
	facts, ok := reconcile.FactsFrom(shell, dump, paneID)
	if !ok {
		return nil
	}
	listen, ok, err := s.deps.Probe.ListenPorts(ctx, ports.HostID(host), facts.ListenPIDs)
	if err != nil || !ok {
		return nil
	}
	out := Typeable
	if len(listen) > 0 {
		out = ReadOnly
	}
	s.deps.Live.Record(host, paneID, out)
	return verdict(out)
}

type trackedRow struct {
	kind                string
	workspace, tab, cwd sql.NullString
	firstSeen           string
	listen              sql.NullString
}

func (s *Service) trackedRow(ctx context.Context, host, paneID string) (*trackedRow, error) {
	var out *trackedRow
	err := s.deps.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlTrackedPane, host, paneID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		var r trackedRow
		if err := rows.Scan(db.StrictDests(&r.kind, &r.workspace, &r.tab, &r.cwd, &r.firstSeen, &r.listen)...); err != nil {
			return err
		}
		out = &r
		return rows.Err()
	})
	return out, err
}

func (s *Service) Registered(ctx context.Context, host, paneID string, access Access) (Shell, error) {
	local := host == dbview.LocalHost
	if mine, ok := s.find(host, paneID); ok {
		session, known := s.deps.Hosts.SessionForHost(ctx, host)
		if !known || string(session) != mine.HerdrSession {
			return Shell{}, notFound("shell")
		}
		if access == Type {
			if err := TypingDecision(s.LiveVerdict(ctx, host, paneID, mine.WorkspaceID, mine.TabID), local, "shell", nil); err != nil {
				return Shell{}, err
			}
		}
		return mine, nil
	}
	row, err := s.trackedRow(ctx, host, paneID)
	if err != nil {
		return Shell{}, up(err)
	}
	if row == nil {
		return Shell{}, notFound("shell")
	}
	listen := dbview.ParsePorts(row.listen)
	if !Allowed(row.kind, false, access) {
		return Shell{}, readOnlyError(listen)
	}
	session, _ := s.deps.Hosts.SessionForHost(ctx, host)
	var active []db.Run
	if err := s.deps.Store.Read(func(q db.CoreConn) error {
		var err error
		active, err = db.ActiveRunsForPane(ctx, q, host, paneID, string(session), string(session))
		return err
	}); err != nil {
		return Shell{}, up(err)
	}
	if len(active) > 0 {
		return Shell{}, agentPaneError()
	}
	if access == Type {
		if err := TypingDecision(s.LiveVerdict(ctx, host, paneID, row.workspace.String, row.tab.String), local, row.kind, listen); err != nil {
			return Shell{}, err
		}
	}
	return Shell{
		Host: host, HerdrSession: string(session), WorkspaceID: row.workspace.String, TabID: row.tab.String,
		PaneID: paneID, CWD: row.cwd.String, CreatedAt: row.firstSeen,
	}, nil
}

func (s *Service) pinned(ctx context.Context, host, paneID string, access Access) (Shell, ports.HostFence, ports.SessionID, error) {
	shell, err := s.Registered(ctx, host, paneID, access)
	if err != nil {
		return Shell{}, ports.HostFence{}, "", err
	}
	fence, session, err := s.deps.Hosts.ClientFor(ctx, host)
	if err != nil {
		return Shell{}, ports.HostFence{}, "", lcOf(err)
	}
	if string(session) != shell.HerdrSession {
		return Shell{}, ports.HostFence{}, "", notFound("shell")
	}
	return shell, fence, session, nil
}

func (s *Service) size(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) (any, any) {
	lp, ok, err := s.deps.Herdr.PaneSize(ctx, fence, session, paneID)
	if err != nil || !ok {
		return nil, nil
	}
	return lp.Cols, lp.Rows
}

func terminalJSON(host, paneID, cwd string, read ports.HerdrPaneRead, columns, rows any, ansi bool) map[string]any {
	v := map[string]any{
		"host": host, "pane_id": paneID, "cwd": cwd,
		"source": read.Source, "text": read.Text, "revision": read.Revision, "truncated": read.Truncated,
		"columns": columns, "rows": rows,
	}
	if ansi {
		v["format"] = "ansi"
	}
	return v
}

func validSource(source string) bool {
	switch source {
	case "visible", "recent", "recent_unwrapped", "detection":
		return true
	}
	return false
}

func (s *Service) Read(ctx context.Context, host, paneID, source string, lines uint32, ansi bool) (map[string]any, error) {
	shell, err := s.Registered(ctx, host, paneID, View)
	if err != nil {
		return nil, err
	}
	if !validSource(source) {
		return nil, bad("bad source")
	}
	fence, session, err := s.deps.Hosts.ClientFor(ctx, host)
	if err != nil {
		return nil, lcOf(err)
	}
	if string(session) != shell.HerdrSession {
		return nil, notFound("shell")
	}
	current, err := s.deps.Herdr.PaneGet(ctx, fence, session, paneID)
	if err != nil {
		return nil, up(err)
	}
	if current == nil || !samePane(shell, current) {
		return nil, notFound("shell")
	}
	var read ports.HerdrPaneRead
	if ansi {
		read, err = s.deps.Herdr.PaneReadANSI(ctx, fence, session, paneID, ports.PaneReadSource(source), lines)
	} else {
		read, err = s.deps.Herdr.PaneRead(ctx, fence, session, paneID, ports.PaneReadSource(source), lines)
	}
	if err != nil {
		return nil, up(err)
	}
	columns, rows := s.size(ctx, fence, session, paneID)
	return terminalJSON(host, paneID, shell.CWD, read, columns, rows, ansi), nil
}

func (s *Service) EchoTerminal(ctx context.Context, host, paneID string) (map[string]any, error) {
	cwd, read, err := s.readQuick(ctx, host, paneID, echoLines)
	if err != nil {
		return nil, err
	}
	var columns, rows any
	if f, sess, err := s.deps.Hosts.ClientFor(ctx, host); err == nil {
		columns, rows = s.size(ctx, f, sess, paneID)
	}
	return terminalJSON(host, paneID, cwd, read, columns, rows, true), nil
}

func (s *Service) SendText(ctx context.Context, host, paneID, text string, enter bool) error {
	if err := CheckText(text); err != nil {
		return err
	}
	_, fence, session, err := s.pinned(ctx, host, paneID, Type)
	if err != nil {
		return err
	}
	if text != "" {
		if err := s.deps.Herdr.PaneSendText(ctx, fence, session, paneID, text); err != nil {
			return up(err)
		}
	}
	if enter {
		if err := s.deps.Herdr.PaneSendKeys(ctx, fence, session, paneID, []string{"enter"}); err != nil {
			return up(err)
		}
	}
	s.deps.Side.WakeStream(host, paneID)
	return nil
}

func (s *Service) SendKeys(ctx context.Context, host, paneID string, keys []string) error {
	if err := CheckKeys(keys); err != nil {
		return err
	}
	_, fence, session, err := s.pinned(ctx, host, paneID, Type)
	if err != nil {
		return err
	}
	if err := s.deps.Herdr.PaneSendKeys(ctx, fence, session, paneID, keys); err != nil {
		return up(err)
	}
	s.deps.Side.WakeStream(host, paneID)
	return nil
}

func (s *Service) closeTracked(ctx context.Context, host, paneID string, confirmed bool) error {
	_, err := s.deps.Tracked.CloseTracked(ctx, host, paneID, confirmed)
	if isNotFound(err) {
		return notFound("shell")
	}
	return err
}

func (s *Service) Close(ctx context.Context, host, paneID string) error {
	return s.CloseConfirmed(ctx, host, paneID, false)
}

func (s *Service) CloseConfirmed(ctx context.Context, host, paneID string, confirmed bool) error {
	fence, session, err := s.deps.Hosts.ClientFor(ctx, host)
	if err != nil {
		return lcOf(err)
	}
	shell, ok := s.find(host, paneID)
	if !ok {
		return s.closeTracked(ctx, host, paneID, confirmed)
	}
	p, err := s.deps.Herdr.PaneGet(ctx, fence, session, paneID)
	if err != nil {
		return up(err)
	}
	if p != nil {
		if !samePane(shell, p) {
			s.drop(host, paneID)
			s.deps.Side.ForgetLogin(host, paneID)
			return s.closeTracked(ctx, host, paneID, confirmed)
		}
		if s.agentOwnsPane(ctx, host, paneID, p) {
			return agentPaneError()
		}
	}
	if err := s.deps.Tracked.CloseAndConfirm(ctx, fence, session, &shell.WorkspaceID, &shell.TabID, paneID); err != nil {
		return err
	}
	s.drop(host, paneID)
	s.deps.Side.ForgetLogin(host, paneID)
	slog.Info("closed a host shell", "host", host, "pane_id", paneID)
	return nil
}

func (s *Service) ClearDraft(ctx context.Context, host, paneID string) {
	s.deps.Side.ClearShellDraft(ctx, host, paneID)
}
