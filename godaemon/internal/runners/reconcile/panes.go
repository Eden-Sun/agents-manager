package reconcile

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/dbview"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/memproc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	sqlPaneWhere    = " FROM panes WHERE host=? AND pane_id=?"
	sqlPaneRow      = "SELECT " + dbview.PaneColumns + sqlPaneWhere
	sqlPaneDelete   = "DELETE FROM panes WHERE host=? AND pane_id=?"
	sqlAliasDelete  = "DELETE FROM pane_aliases WHERE key=?"
	sqlAliasUpsert  = "INSERT INTO pane_aliases (key, alias, updated_at) VALUES (?, ?, ?) ON CONFLICT(key) DO UPDATE SET alias=excluded.alias, updated_at=excluded.updated_at"
	sqlAdoptPane    = "UPDATE panes SET owner_bot_id=COALESCE(?, owner_bot_id), project_id=COALESCE(?, project_id), owner_adopted=CASE WHEN ? IS NULL THEN owner_adopted ELSE 1 END, purpose=COALESCE(?, purpose), gc_optin=CASE WHEN ? THEN 1 ELSE gc_optin END, orphan_notified_at=NULL WHERE host=? AND pane_id=?"
	aliasMaxChars   = 120
	msgAliasInvalid = "alias must be at most 120 characters without control characters"
	msgAgentPane    = "這顆 pane 正在跑 agent，請從 bot 停掉"
	msgPaneReused   = "這顆 pane 的編號已被重用，與紀錄中的 workspace／tab 不符，已拒絕關閉並觸發對帳"
	msgNotClosed    = "herdr 沒有把這顆 pane 關掉，紀錄保留，請再試一次"
	msgCloseUnknown = "關閉後確認不了 pane 的狀態，紀錄保留：%v"
)

type PaneHosts interface {
	ClientFor(ctx context.Context, host string) (ports.HostFence, ports.SessionID, error)
	SessionForHost(ctx context.Context, host string) string
}

type PaneHerdr interface {
	PaneGet(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) (*ports.HerdrPaneInfo, error)
	PaneShell(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) (ports.HerdrPaneShell, error)
	PaneClose(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) error
	PaneFocus(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string) error
	TabList(ctx context.Context, fence ports.HostFence, session ports.SessionID, workspaceID string) ([]ports.HerdrTabInfo, error)
	TabClose(ctx context.Context, fence ports.HostFence, session ports.SessionID, tabID string) (bool, error)
}

type PaneProbe interface {
	Dump(ctx context.Context, host ports.HostID) (string, error)
	ListenPorts(ctx context.Context, host ports.HostID, pids []int32) ([]uint16, bool, error)
}

type PaneSideEffects interface {
	ClearShellDraft(ctx context.Context, host, paneID string)
	AnnounceIfChanged(ctx context.Context, host string)
	ForgetLive(host, paneID string)
}

type PaneDeps struct {
	Store     *db.CoreStore
	Hosts     PaneHosts
	Herdr     PaneHerdr
	Probe     PaneProbe
	Side      PaneSideEffects
	Events    Events
	Reconcile func(host string)
}

type Panes struct {
	deps PaneDeps
}

func NewPanes(deps PaneDeps) (*Panes, error) {
	if deps.Store == nil || deps.Hosts == nil || deps.Herdr == nil || deps.Probe == nil || deps.Side == nil || deps.Events == nil {
		return nil, ErrNotReady
	}
	return &Panes{deps: deps}, nil
}

func (p *Panes) ready() bool { return p != nil && p.deps.Store != nil }

func upstream(err error) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error(), Cause: err}
}

func notFoundLc(what string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcNotFound, Message: what}
}

func lcOf(err error) error {
	var lc *ports.LcError
	if errors.As(err, &lc) {
		return lc
	}
	return upstream(err)
}

func paneJSON(p dbview.Pane) map[string]any {
	raw, _ := json.Marshal(p)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	delete(out, "alias")
	out["listen_ports"] = p.ListenPorts
	return out
}

func (p *Panes) row(ctx context.Context, host, paneID string) (*dbview.Pane, error) {
	var out *dbview.Pane
	err := p.deps.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlPaneRow, host, paneID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		pane, err := dbview.ScanPane(rows)
		if err != nil {
			return err
		}
		out = &pane
		return rows.Err()
	})
	return out, err
}

func (p *Panes) deleteRow(ctx context.Context, host, paneID string) error {
	return p.deps.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, sqlPaneDelete, host, paneID)
		return err
	})
}

func (p *Panes) Focus(ctx context.Context, paneID, host string) (map[string]any, error) {
	if !p.ready() {
		return nil, ErrNotReady
	}
	fence, session, err := p.deps.Hosts.ClientFor(ctx, host)
	if err != nil {
		return nil, lcOf(err)
	}
	if err := p.deps.Herdr.PaneFocus(ctx, fence, session, paneID); err != nil {
		return nil, upstream(err)
	}
	return map[string]any{"focused": true, "pane_id": paneID}, nil
}

type AdoptIn struct {
	OwnerBotID *string `json:"owner_bot_id"`
	Purpose    *string `json:"purpose"`
	AllowGC    bool    `json:"allow_gc"`
}

func (p *Panes) Adopt(ctx context.Context, paneID, host string, in AdoptIn) (map[string]any, error) {
	if !p.ready() {
		return nil, ErrNotReady
	}
	var project *string
	if in.OwnerBotID != nil {
		var bot *db.Bot
		if err := p.deps.Store.Read(func(q db.CoreConn) error {
			var err error
			bot, err = db.Fetch[db.Bot](ctx, q, *in.OwnerBotID)
			return err
		}); err != nil {
			return nil, upstream(err)
		}
		if bot == nil {
			return nil, notFoundLc("bot")
		}
		project = &bot.ProjectID
	}
	var n int64
	if err := p.deps.Store.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, sqlAdoptPane, in.OwnerBotID, project, in.OwnerBotID, in.Purpose, in.AllowGC, host, paneID)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	}); err != nil {
		return nil, upstream(err)
	}
	if n == 0 {
		return nil, notFoundLc("pane")
	}
	row, err := p.row(ctx, host, paneID)
	if err != nil {
		return nil, upstream(err)
	}
	if row == nil {
		return nil, upstream(sql.ErrNoRows)
	}
	slog.Info("pane adopted", "host", host, "pane_id", paneID, "has_owner", in.OwnerBotID != nil, "has_purpose", in.Purpose != nil, "allow_gc", in.AllowGC)
	p.deps.Side.AnnounceIfChanged(ctx, host)
	return paneJSON(*row), nil
}

func classify(foreground *string, listen []uint16) string {
	if foreground != nil || len(listen) > 0 {
		return "service"
	}
	return "shell"
}

func factsFrom(shell ports.HerdrPaneShell, dump, paneID string) (memproc.PaneFacts, bool) {
	if shell.ShellPID == nil || *shell.ShellPID < math.MinInt32 || *shell.ShellPID > math.MaxInt32 {
		return memproc.PaneFacts{}, false
	}
	pid := int32(*shell.ShellPID)
	f, ok := memproc.PaneFactsForShell(dump, paneID, pid)
	if !ok {
		return memproc.PaneFacts{}, false
	}
	for _, fp := range shell.ForegroundProcesses {
		if fp.PID != nil && *fp.PID == int64(pid) {
			continue
		}
		f.ShellOnly = false
		if f.Foreground == nil {
			argv := fp.Command()
			f.Foreground = &argv
		}
		break
	}
	return f, true
}

func FactsFrom(shell ports.HerdrPaneShell, dump, paneID string) (memproc.PaneFacts, bool) {
	return factsFrom(shell, dump, paneID)
}

func (p *Panes) CloseAndConfirm(ctx context.Context, fence ports.HostFence, session ports.SessionID, workspace, tab *string, paneID string) error {
	if !p.ready() {
		return ErrNotReady
	}
	return p.closeAndConfirm(ctx, fence, session, workspace, tab, paneID)
}

func (p *Panes) closeAndConfirm(ctx context.Context, fence ports.HostFence, session ports.SessionID, workspace, tab *string, paneID string) error {
	_ = p.deps.Herdr.PaneClose(ctx, fence, session, paneID)
	if workspace != nil && tab != nil && strings.TrimSpace(*workspace) != "" && strings.TrimSpace(*tab) != "" {
		p.closeTabIfEmpty(ctx, fence, session, *workspace, *tab)
	}
	got, err := p.deps.Herdr.PaneGet(ctx, fence, session, paneID)
	switch {
	case err != nil:
		return &ports.LcError{Kind: ports.LcUpstream, Message: fmt.Sprintf(msgCloseUnknown, err), Cause: err}
	case got != nil:
		return &ports.LcError{Kind: ports.LcUpstream, Message: msgNotClosed}
	}
	return nil
}

func (p *Panes) closeTabIfEmpty(ctx context.Context, fence ports.HostFence, session ports.SessionID, workspace, tab string) {
	tabs, err := p.deps.Herdr.TabList(ctx, fence, session, workspace)
	if err != nil {
		slog.Debug("tab.list failed; leaving the tab alone", "error", err)
		return
	}
	for _, t := range tabs {
		if t.ID != tab {
			continue
		}
		if t.PaneCount == 0 {
			if _, err := p.deps.Herdr.TabClose(ctx, fence, session, tab); err != nil {
				slog.Debug("tab.close failed", "error", err)
			}
		}
		return
	}
}

func sameTrackedPane(row dbview.Pane, now *ports.HerdrPaneInfo) bool {
	if row.WorkspaceID != nil && *row.WorkspaceID != "" && now.WorkspaceID != *row.WorkspaceID {
		return false
	}
	if row.TabID != nil && *row.TabID != "" && now.TabID != *row.TabID {
		return false
	}
	return true
}

func agentPaneErr() *ports.LcError {
	return &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{"error": "agent_pane", "message": msgAgentPane}}
}

func (p *Panes) CloseTracked(ctx context.Context, host, paneID string, confirmed bool) (map[string]any, error) {
	if !p.ready() {
		return nil, ErrNotReady
	}
	row, err := p.row(ctx, host, paneID)
	if err != nil {
		return nil, upstream(err)
	}
	if row == nil {
		return nil, notFoundLc("pane")
	}
	info := paneJSON(*row)
	session := p.deps.Hosts.SessionForHost(ctx, host)
	var active []db.Run
	if err := p.deps.Store.Read(func(q db.CoreConn) error {
		var err error
		active, err = db.ActiveRunsForPane(ctx, q, host, paneID, session, session)
		return err
	}); err != nil {
		return nil, upstream(err)
	}
	if len(active) > 0 {
		return nil, agentPaneErr()
	}
	fence, sess, err := p.deps.Hosts.ClientFor(ctx, host)
	if err != nil {
		return nil, lcOf(err)
	}
	got, err := p.deps.Herdr.PaneGet(ctx, fence, sess, paneID)
	if err != nil {
		return nil, upstream(err)
	}
	if got == nil {
		if err := p.deleteRow(ctx, host, paneID); err != nil {
			return nil, upstream(err)
		}
		p.deps.Side.ClearShellDraft(ctx, host, paneID)
		p.deps.Side.AnnounceIfChanged(ctx, host)
		return nil, notFoundLc("pane")
	}
	if !sameTrackedPane(*row, got) {
		if p.deps.Reconcile != nil {
			p.deps.Reconcile(host)
		}
		return nil, ports.NewLcConflict("pane_reused", map[string]any{
			"host":    host,
			"pane_id": paneID,
			"message": msgPaneReused,
		})
	}
	if got.Agent != nil && *got.Agent != "" {
		return nil, agentPaneErr()
	}
	var facts *memproc.PaneFacts
	var listen []uint16
	dump, dumpErr := p.deps.Probe.Dump(ctx, ports.HostID(host))
	shell, shellErr := p.deps.Herdr.PaneShell(ctx, fence, sess, paneID)
	if dumpErr == nil && shellErr == nil {
		if f, ok := factsFrom(shell, dump, paneID); ok {
			if got, ok, err := p.deps.Probe.ListenPorts(ctx, ports.HostID(host), f.ListenPIDs); err == nil && ok {
				facts, listen = &f, got
			}
		}
	}
	needsConfirm := true
	if facts != nil {
		if listen == nil {
			listen = []uint16{}
		}
		kind := classify(facts.Foreground, listen)
		info["kind"] = kind
		info["foreground"] = facts.Foreground
		info["read_only"] = len(listen) > 0
		info["listen_ports"] = listen
		needsConfirm = kind == "service"
	}
	if needsConfirm && !confirmed {
		return nil, ports.NewLcConflict("service pane needs confirm=true", map[string]any{"reason": "service_pane", "pane": info, "unverified": facts == nil})
	}
	if err := ctx.Err(); err != nil {
		return nil, upstream(err)
	}
	detached := context.WithoutCancel(ctx)
	if deadline, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		detached, cancel = context.WithDeadline(detached, deadline)
		defer cancel()
	}
	ctx = detached
	if err := p.closeAndConfirm(ctx, fence, sess, row.WorkspaceID, row.TabID, paneID); err != nil {
		return nil, err
	}
	if err := p.deleteRow(ctx, host, paneID); err != nil {
		return nil, upstream(err)
	}
	p.deps.Side.ClearShellDraft(ctx, host, paneID)
	p.deps.Side.ForgetLive(host, paneID)
	p.deps.Side.AnnounceIfChanged(ctx, host)
	slog.Info("pane closed by request", "host", host, "pane_id", paneID, "kind", info["kind"])
	return map[string]any{"closed": true, "pane": info}, nil
}

func validAlias(alias string) bool {
	if len([]rune(alias)) > aliasMaxChars {
		return false
	}
	for _, r := range alias {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func (p *Panes) SetAlias(ctx context.Context, paneID, host, alias string) (map[string]any, error) {
	if !p.ready() {
		return nil, ErrNotReady
	}
	alias = strings.TrimFunc(alias, unicode.IsSpace)
	if !validAlias(alias) {
		return nil, &ports.LcError{Kind: ports.LcBad, Message: msgAliasInvalid}
	}
	row, err := p.row(ctx, host, paneID)
	if err != nil {
		return nil, upstream(err)
	}
	if row == nil {
		return nil, notFoundLc("pane")
	}
	key, err := dbview.AliasKey(*row)
	if err != nil {
		return nil, upstream(err)
	}
	if err := p.deps.Store.Write(ctx, func(q db.CoreConn) error {
		if alias == "" {
			_, err := q.ExecContext(ctx, sqlAliasDelete, key)
			return err
		}
		_, err := q.ExecContext(ctx, sqlAliasUpsert, key, alias, db.Now())
		return err
	}); err != nil {
		return nil, upstream(err)
	}
	pane := paneJSON(*row)
	if alias == "" {
		pane["alias"] = nil
	} else {
		pane["alias"] = alias
	}
	emit(ctx, p.deps.Events, "panes_changed", map[string]any{"host": host})
	return pane, nil
}
