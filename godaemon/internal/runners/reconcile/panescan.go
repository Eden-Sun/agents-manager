package reconcile

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/memproc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	sqlScanPrevScratch = "SELECT pane_id FROM panes WHERE host=? AND scratch=1"
	sqlScanDeleteAll   = "DELETE FROM panes WHERE host=? AND last_seen < ? RETURNING pane_id"
	sqlScanDeleteGone  = "DELETE FROM panes WHERE host=? AND pane_id NOT IN (%s) AND last_seen < ? RETURNING pane_id"
	sqlScanPrev        = "SELECT last_revision, last_output_at, first_seen, bound_project_id, owner_bot_id, owner_adopted FROM panes WHERE host=? AND pane_id=?"
	sqlScanTouch       = `UPDATE panes SET workspace_id=?, tab_id=?, cwd=?, label=?, last_revision=?, last_output_at=?, last_seen=?
                      WHERE host=? AND pane_id=?`
	sqlScanInsertBlind = `INSERT INTO panes (pane_id, host, workspace_id, tab_id, cwd, label, kind, project_id, last_revision,
                                        last_output_at, first_seen, last_seen, owned_by)
                     VALUES (?,?,?,?,?,?,'service',?,?,?,?,?,?)`
	sqlScanInsertDeferred = `INSERT INTO panes (pane_id, host, workspace_id, tab_id, cwd, label, kind, owner_bot_id, project_id,
                                                    last_revision, last_output_at, first_seen, last_seen, owned_by, bound_project_id)
                                 VALUES (?,?,?,?,?,?,'service',?,NULL,?,?,?,?,'bot',NULL)`
	sqlScanUpsert = `INSERT INTO panes (pane_id, host, workspace_id, tab_id, cwd, label, kind, owner_bot_id, project_id,
                                foreground, listen_ports, last_revision, last_output_at, first_seen, last_seen, owned_by,
                                bound_project_id, orphaned)
             VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
             ON CONFLICT(host, pane_id) DO UPDATE SET
               workspace_id=excluded.workspace_id, tab_id=excluded.tab_id, cwd=excluded.cwd, label=excluded.label,
               kind=excluded.kind,
               owner_bot_id=CASE WHEN panes.owner_adopted=1 THEN panes.owner_bot_id
                                 ELSE COALESCE(excluded.owner_bot_id, panes.owner_bot_id) END,
               project_id=excluded.project_id, bound_project_id=excluded.bound_project_id,
               foreground=excluded.foreground, listen_ports=excluded.listen_ports,
               last_revision=excluded.last_revision, last_output_at=excluded.last_output_at, last_seen=excluded.last_seen,
               owned_by=excluded.owned_by, orphaned=excluded.orphaned,
               unowned_notified_at=CASE WHEN excluded.owned_by='none' AND excluded.orphaned=0
                                        THEN panes.unowned_notified_at ELSE NULL END,
               orphan_notified_at=CASE WHEN excluded.orphaned=0 THEN NULL ELSE panes.orphan_notified_at END`
	sqlScanCandidates = "SELECT pane_id, kind, owned_by, orphaned, scratch, first_seen, label FROM panes WHERE host=?"
	sqlScanSetScratch = "UPDATE panes SET scratch = CASE WHEN pane_id = ? THEN 1 ELSE 0 END WHERE host=?"
	sqlPurposeUpsert  = `INSERT INTO panes (pane_id, host, kind, owner_bot_id, project_id, bound_project_id, purpose, last_output_at, first_seen, last_seen)
         VALUES (?,?,'shell',?,?,?,?,?,?,?)
         ON CONFLICT(host, pane_id) DO UPDATE SET
           purpose=CASE WHEN excluded.purpose IS NULL OR excluded.purpose='' THEN panes.purpose ELSE excluded.purpose END,
           owner_bot_id=CASE WHEN ? THEN COALESCE(panes.owner_bot_id, excluded.owner_bot_id) ELSE panes.owner_bot_id END,
           project_id=CASE WHEN ? THEN COALESCE(panes.project_id, excluded.project_id) ELSE panes.project_id END,
           bound_project_id=CASE WHEN ? THEN COALESCE(panes.bound_project_id, excluded.bound_project_id) ELSE panes.bound_project_id END`
	sqlPurposeClaim = "SELECT owner_bot_id, owned_by, owner_adopted, first_seen FROM panes WHERE host=? AND pane_id=?"
	sqlGCRows       = "SELECT pane_id, kind, workspace_id, tab_id, last_output_at, first_seen, gc_optin, owned_by, scratch FROM panes WHERE host=?"
	sqlNotifyRows   = `SELECT pane_id, kind, workspace_id, foreground, listen_ports, last_output_at, first_seen,
                owner_bot_id, bound_project_id, orphaned
           FROM panes
          WHERE host=? AND scratch=0
            AND ((orphaned=1 AND orphan_notified_at IS NULL)
              OR (orphaned=0 AND owned_by='none' AND unowned_notified_at IS NULL
                  AND julianday(first_seen) <= julianday(?)))`
	sqlNotifyMark = "UPDATE panes SET %s=? WHERE host=? AND pane_id=?"

	rescanInterval     = 60 * time.Second
	claimWindow        = 60 * time.Second
	unownedNotifyGrace = 60 * time.Second

	eventPaneOrphaned = "pane_orphaned"
	eventPaneUnowned  = "pane_unowned"
	msgPaneOrphaned   = "這顆 pane 綁過的專案或擁有它的 bot 已經刪掉了；service 不會自動關，要不要關由人決定"
	msgPaneUnowned    = "這顆 pane 對不到任何專案，而且不是那顆固定的 scratch"
	msgNoPanes        = "session.snapshot on host `%s` has no `panes`; skipping the pane scan"
	msgScreenUnread   = "（讀不到畫面：%v）"

	gcNotAShell         = "not_a_shell"
	gcScratch           = "scratch"
	gcUserPane          = "user_pane"
	gcRecentOutput      = "recent_output"
	gcOutputUnmeasured  = "output_unmeasured"
	ownedByBot          = "bot"
	ownedByUser         = "user"
	ownedByNone         = "none"
	kindShell           = "shell"
	paneReadForGC       = ports.PaneReadSource("recent_unwrapped")
	keyPaneID, keyLabel = "pane_id", "label"
)

type PaneCover interface {
	CoversPane(pane map[string]any) bool
}

type ScanHerdr interface {
	SessionSnapshot(ctx context.Context, fence ports.HostFence, session ports.SessionID) (json.RawMessage, error)
	PaneRename(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID, label string) error
	PaneRead(ctx context.Context, fence ports.HostFence, session ports.SessionID, paneID string, source ports.PaneReadSource, lines uint32) (ports.HerdrPaneRead, error)
}

type ScanHosts interface {
	SessionForHost(ctx context.Context, host string) (string, bool)
	Names(ctx context.Context) []string
	Connected(ctx context.Context, host string) bool
}

type PaneInbox interface {
	PushPaneInbox(ctx context.Context, key, event string, payload map[string]any) (bool, error)
}

type StoreInbox struct {
	Store *db.CoreStore
}

func (i StoreInbox) PushPaneInbox(ctx context.Context, key, event string, payload map[string]any) (bool, error) {
	if i.Store == nil {
		return false, ErrNotReady
	}
	_, inserted, err := supervisorinbox.PushInbox(ctx, i.Store, key, event, nil, nil, nil, payload)
	return inserted, err
}

type PaneSettings struct {
	IdleCloseSecs int64
	ScratchName   string
	CloseLogLines uint32
}

type ScanDeps struct {
	Panes     *Panes
	Herdr     ScanHerdr
	Hosts     ScanHosts
	Footprint func(ctx context.Context, host, session string) (PaneCover, error)
	Owned     func(ctx context.Context, host string) (PaneCover, bool, error)
	IsOurs    func(ctx context.Context, host, session, workspaceID string) bool
	Inbox     PaneInbox
	Settings  func(ctx context.Context) PaneSettings
	Clock     ports.Clock
}

type PaneScan struct {
	deps     ScanDeps
	scan     sync.Mutex
	mu       sync.Mutex
	reserved map[string]string
}

func NewPaneScan(deps ScanDeps) (*PaneScan, error) {
	if !deps.Panes.ready() || deps.Herdr == nil || deps.Hosts == nil || deps.Footprint == nil || deps.Owned == nil || deps.IsOurs == nil ||
		deps.Inbox == nil || deps.Settings == nil || deps.Clock == nil {
		return nil, ErrNotReady
	}
	return &PaneScan{deps: deps, reserved: map[string]string{}}, nil
}

func (s *PaneScan) ready() bool { return s != nil && s.deps.Panes != nil }

func (s *PaneScan) store() *db.CoreStore { return s.deps.Panes.deps.Store }

type paneObserved struct {
	Facts memproc.PaneFacts
	Ports []uint16
}

type ScanOutcome struct {
	Panes         int
	Complete      bool
	RenameScratch *string
}

func paneStr(p map[string]any, key string) (string, bool) {
	v, ok := p[key].(string)
	return v, ok
}

func paneOpt(p map[string]any, key string) any {
	if v, ok := paneStr(p, key); ok {
		return v
	}
	return nil
}

func isAgentPane(p map[string]any) bool {
	a, ok := paneStr(p, "agent")
	return ok && a != ""
}

func labelOf(p map[string]any) any {
	if l, ok := paneStr(p, keyLabel); ok && l != "" {
		return l
	}
	return nil
}

func paneRevision(p map[string]any) any {
	n, ok := p["revision"].(json.Number)
	if !ok {
		return nil
	}
	u, err := strconv.ParseUint(n.String(), 10, 64)
	if err != nil {
		return nil
	}
	return int64(u)
}

func paneCwd(p map[string]any) string {
	v, has := p["foreground_cwd"]
	if !has {
		v = p["cwd"]
	}
	out, _ := v.(string)
	return out
}

func snapshotPanes(raw json.RawMessage) ([]map[string]any, bool) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, false
	}
	list, ok := top[panesKey]
	if !ok {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(list))
	dec.UseNumber()
	var items []any
	if err := dec.Decode(&items); err != nil || items == nil {
		return nil, false
	}
	out := make([]map[string]any, 0, len(items))
	for _, it := range items {
		m, _ := it.(map[string]any)
		if m == nil {
			m = map[string]any{}
		}
		out = append(out, m)
	}
	return out, true
}

func ProjectForCwd(cwd string, projects [][2]string) (string, bool) {
	cwd = strings.TrimRight(cwd, "/")
	if cwd == "" {
		return "", false
	}
	best, bestLen, found := "", -1, false
	for _, pr := range projects {
		p := strings.TrimRight(pr[1], "/")
		if p == "" || (cwd != p && !strings.HasPrefix(cwd, p+"/")) {
			continue
		}
		if len(p) >= bestLen {
			best, bestLen, found = pr[0], len(p), true
		}
	}
	return best, found
}

func (s *PaneScan) ScanPanesSnapshot(ctx context.Context, host string, snapshot json.RawMessage) (bool, int, error) {
	out, err := s.ScanSnapshot(ctx, host, snapshot)
	return out.Complete, out.Panes, err
}

func (s *PaneScan) ScanSnapshot(ctx context.Context, host string, snapshot json.RawMessage) (ScanOutcome, error) {
	if !s.ready() {
		return ScanOutcome{}, ErrNotReady
	}
	session, ok := s.deps.Hosts.SessionForHost(ctx, host)
	if !ok {
		return ScanOutcome{}, fmt.Errorf(errUnknownHost, host)
	}
	handedOff, err := s.deps.Footprint(ctx, host, session)
	if err != nil {
		return ScanOutcome{}, err
	}
	owned, shared, err := s.deps.Owned(ctx, host)
	if err != nil {
		return ScanOutcome{}, err
	}
	all, _ := snapshotPanes(snapshot)
	panes := make([]map[string]any, 0, len(all))
	for _, p := range all {
		if ws, ok := paneStr(p, "workspace_id"); ok && s.deps.IsOurs(ctx, host, session, ws) {
			continue
		}
		if handedOff != nil && handedOff.CoversPane(p) {
			continue
		}
		if shared && !owned.CoversPane(p) {
			continue
		}
		panes = append(panes, p)
	}
	return s.scanHost(ctx, host, panes)
}

func (s *PaneScan) readFacts(ctx context.Context, fence ports.HostFence, session ports.SessionID, dump, paneID string) (memproc.PaneFacts, bool) {
	shell, err := s.deps.Panes.deps.Herdr.PaneShell(ctx, fence, session, paneID)
	if err != nil {
		slog.Debug("pane.process_info failed", "pane_id", paneID, "error", err)
		return memproc.PaneFacts{}, false
	}
	return factsFrom(shell, dump, paneID)
}

func (s *PaneScan) listenPorts(ctx context.Context, host string, pids []int32) ([]uint16, bool) {
	got, ok, err := s.deps.Panes.deps.Probe.ListenPorts(ctx, ports.HostID(host), pids)
	if err != nil || !ok {
		return nil, false
	}
	return got, true
}

func (s *PaneScan) scanHost(ctx context.Context, host string, panes []map[string]any) (ScanOutcome, error) {
	s.scan.Lock()
	defer s.scan.Unlock()
	scannedAt := db.Now()
	dump, dumpErr := s.deps.Panes.deps.Probe.Dump(ctx, ports.HostID(host))
	if dumpErr != nil {
		slog.Warn("讀不到行程環境，這一輪不更新 pane 歸屬", "host", host, "error", dumpErr)
	}
	fence, session, clientErr := s.deps.Panes.deps.Hosts.ClientFor(ctx, host)
	observed := map[string]*paneObserved{}
	for _, p := range panes {
		if isAgentPane(p) {
			continue
		}
		paneID, ok := paneStr(p, keyPaneID)
		if !ok {
			continue
		}
		observed[paneID] = nil
		if dumpErr != nil || clientErr != nil {
			continue
		}
		facts, ok := s.readFacts(ctx, fence, session, dump, paneID)
		if !ok {
			continue
		}
		if listen, ok := s.listenPorts(ctx, host, facts.ListenPIDs); ok {
			observed[paneID] = &paneObserved{Facts: facts, Ports: listen}
		}
	}
	out, gone, err := s.RecordScan(ctx, host, panes, observed, scannedAt)
	if err != nil {
		return ScanOutcome{}, err
	}
	for _, paneID := range gone {
		s.deps.Panes.deps.Side.ClearShellDraft(ctx, host, paneID)
	}
	s.deps.Panes.deps.Side.AnnounceIfChanged(ctx, host)
	if out.RenameScratch != nil && clientErr == nil {
		name := s.deps.Settings(ctx).ScratchName
		if err := s.deps.Herdr.PaneRename(ctx, fence, session, *out.RenameScratch, name); err != nil {
			slog.Warn("could not rename the scratch pane", "host", host, "pane_id", *out.RenameScratch, "error", err)
		} else {
			slog.Info("scratch pane renamed", "host", host, "pane_id", *out.RenameScratch, "name", name)
		}
	}
	return out, nil
}

func (s *PaneScan) Rescan(ctx context.Context, host string) (ScanOutcome, error) {
	if !s.ready() {
		return ScanOutcome{}, ErrNotReady
	}
	fence, session, err := s.deps.Panes.deps.Hosts.ClientFor(ctx, host)
	if err != nil {
		return ScanOutcome{}, err
	}
	snapshot, err := s.deps.Herdr.SessionSnapshot(ctx, fence, session)
	if err != nil {
		return ScanOutcome{}, err
	}
	if _, ok := snapshotPanes(snapshot); !ok {
		return ScanOutcome{}, fmt.Errorf(msgNoPanes, host)
	}
	return s.ScanSnapshot(ctx, host, snapshot)
}

func (s *PaneScan) Run(ctx context.Context) {
	if !s.ready() {
		return
	}
	for {
		if err := s.deps.Clock.Sleep(ctx, rescanInterval); err != nil {
			return
		}
		for _, host := range s.deps.Hosts.Names(ctx) {
			if ctx.Err() != nil {
				return
			}
			if !s.deps.Hosts.Connected(ctx, host) {
				continue
			}
			if _, err := s.Rescan(ctx, host); err != nil {
				slog.Debug("periodic pane scan skipped", "host", host, "error", err)
			}
		}
	}
}

type scanPrev struct {
	lastRevision sql.NullInt64
	lastOutputAt string
	firstSeen    string
	bound        *string
	owner        *string
	adopted      int64
}

type ScratchCandidate struct {
	PaneID    string
	Kind      string
	OwnedBy   string
	Orphaned  bool
	Scratch   bool
	FirstSeen string
	Label     *string
}

func queryStrings(ctx context.Context, q db.CoreConn, stmt string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(db.StrictDests(&v)...); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func scanPrevRow(ctx context.Context, q db.CoreConn, host, paneID string) (*scanPrev, error) {
	rows, err := q.QueryContext(ctx, sqlScanPrev, host, paneID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	var p scanPrev
	var bound, owner sql.NullString
	if err := rows.Scan(db.StrictDests(&p.lastRevision, &p.lastOutputAt, &p.firstSeen, &bound, &owner, &p.adopted)...); err != nil {
		return nil, err
	}
	if bound.Valid {
		p.bound = &bound.String
	}
	if owner.Valid {
		p.owner = &owner.String
	}
	return &p, rows.Err()
}

func optArg(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func joinPorts(listen []uint16) any {
	if len(listen) == 0 {
		return nil
	}
	parts := make([]string, len(listen))
	for i, p := range listen {
		parts[i] = strconv.FormatUint(uint64(p), 10)
	}
	return strings.Join(parts, ",")
}

func botGone(ctx context.Context, q db.CoreConn, id string) bool {
	bot, err := db.Fetch[db.Bot](ctx, q, id)
	return err == nil && (bot == nil || bot.DeletedAt != nil)
}

func (s *PaneScan) RecordScan(ctx context.Context, host string, panes []map[string]any, observed map[string]*paneObserved, scannedAt string) (ScanOutcome, []string, error) {
	var out ScanOutcome
	var gone []string
	scratchName := s.deps.Settings(ctx).ScratchName
	err := s.store().Write(ctx, func(q db.CoreConn) error {
		var err error
		out, gone, err = s.recordScan(ctx, q, host, panes, observed, scannedAt, scratchName)
		return err
	})
	if err != nil {
		return ScanOutcome{}, nil, err
	}
	return out, gone, nil
}

func (s *PaneScan) recordScan(ctx context.Context, q db.CoreConn, host string, panes []map[string]any, observed map[string]*paneObserved, scannedAt, scratchName string) (ScanOutcome, []string, error) {
	var nonAgent []map[string]any
	for _, p := range panes {
		if !isAgentPane(p) {
			nonAgent = append(nonAgent, p)
		}
	}
	if len(nonAgent) == 0 {
		prevScratch, err := queryStrings(ctx, q, sqlScanPrevScratch, host)
		if err != nil {
			return ScanOutcome{}, nil, err
		}
		gone, err := queryStrings(ctx, q, sqlScanDeleteAll, host, scannedAt)
		if err != nil {
			return ScanOutcome{}, nil, err
		}
		s.trackReservedScratch(host, prevScratch, nil, panes)
		return ScanOutcome{Complete: true}, gone, nil
	}
	now := db.Now()
	live, err := db.LiveProjects(ctx, q)
	if err != nil {
		return ScanOutcome{}, nil, err
	}
	var projectPaths [][2]string
	for _, p := range live {
		if p.Host == host {
			projectPaths = append(projectPaths, [2]string{p.ID, p.Path})
		}
	}
	isLive := func(id string) bool {
		for _, p := range projectPaths {
			if p[0] == id {
				return true
			}
		}
		return false
	}
	var seen []string
	complete := true
	for _, p := range nonAgent {
		paneID, ok := paneStr(p, keyPaneID)
		if !ok {
			continue
		}
		seen = append(seen, paneID)
		revision := paneRevision(p)
		label := labelOf(p)
		prev, err := scanPrevRow(ctx, q, host, paneID)
		if err != nil {
			return ScanOutcome{}, nil, err
		}
		lastOutputAt, firstSeen := now, now
		if prev != nil {
			lastOutputAt, firstSeen = prev.lastOutputAt, prev.firstSeen
			if rev, ok := revision.(int64); ok && (!prev.lastRevision.Valid || prev.lastRevision.Int64 != rev) {
				lastOutputAt = now
			}
		}
		cwd := paneCwd(p)
		ws, tab, rawCwd := paneOpt(p, "workspace_id"), paneOpt(p, "tab_id"), paneOpt(p, "cwd")
		touch := func() error {
			_, err := q.ExecContext(ctx, sqlScanTouch, ws, tab, rawCwd, label, revision, lastOutputAt, now, host, paneID)
			return err
		}
		ob := observed[paneID]
		if ob == nil {
			complete = false
			if prev != nil {
				if err := touch(); err != nil {
					return ScanOutcome{}, nil, err
				}
				continue
			}
			var project any
			ownedBy := ownedByNone
			if id, ok := ProjectForCwd(cwd, projectPaths); ok {
				project, ownedBy = id, ownedByUser
			}
			if _, err := q.ExecContext(ctx, sqlScanInsertBlind, paneID, host, ws, tab, rawCwd, label, project, revision, lastOutputAt, firstSeen, now, ownedBy); err != nil {
				return ScanOutcome{}, nil, err
			}
			continue
		}
		f := ob.Facts
		var prevBound, prevOwner *string
		if prev != nil {
			prevBound, prevOwner = prev.bound, prev.owner
		}
		var envBot *string
		if len(f.BotIDs) > 0 {
			envBot = &f.BotIDs[0]
		}
		var envProject *string
		if f.EnvSeen {
			for i := range f.ProjectIDs {
				if strings.TrimSpace(f.ProjectIDs[i]) != "" {
					envProject = &f.ProjectIDs[i]
					break
				}
			}
		}
		var botProject *string
		if f.EnvSeen && envProject == nil && envBot != nil {
			bot, err := db.Fetch[db.Bot](ctx, q, *envBot)
			if err != nil {
				complete = false
				slog.Warn("pane bot project lookup failed; deferring classification", "host", host, "pane_id", paneID, "bot_id", *envBot, "error", err)
				if prev != nil {
					err = touch()
				} else {
					_, err = q.ExecContext(ctx, sqlScanInsertDeferred, paneID, host, ws, tab, rawCwd, label, *envBot, revision, lastOutputAt, firstSeen, now)
				}
				if err != nil {
					return ScanOutcome{}, nil, err
				}
				continue
			}
			if bot != nil {
				botProject = &bot.ProjectID
			}
		}
		bound := prevBound
		if f.EnvSeen {
			bound = envProject
			if bound == nil {
				bound = botProject
			}
		}
		kind := classify(f.Foreground, ob.Ports)
		var adoptedBot, adoptedProject *string
		if prev != nil && prev.adopted == 1 && prev.owner != nil {
			bot, err := db.Fetch[db.Bot](ctx, q, *prev.owner)
			if err != nil {
				complete = false
				slog.Warn("adopted owner lookup failed; deferring classification", "host", host, "pane_id", paneID, "bot_id", *prev.owner, "error", err)
				if err := touch(); err != nil {
					return ScanOutcome{}, nil, err
				}
				continue
			}
			if bot != nil && bot.DeletedAt == nil {
				adoptedBot = prev.owner
				if isLive(bot.ProjectID) {
					adoptedProject = &bot.ProjectID
				}
			}
		}
		ownerBot := prevOwner
		switch {
		case adoptedBot != nil:
			ownerBot = adoptedBot
		case f.EnvSeen:
			ownerBot = envBot
		}
		gone := ownerBot != nil && botGone(ctx, q, *ownerBot)
		var project *string
		ownedBy, orphaned := ownedByNone, false
		switch {
		case bound != nil && isLive(*bound):
			project, ownedBy, orphaned = bound, ownedByBot, gone
		case bound != nil:
			if adoptedProject != nil {
				project, ownedBy = adoptedProject, ownedByBot
			} else {
				orphaned = true
			}
		default:
			if id, ok := ProjectForCwd(cwd, projectPaths); ok {
				project = &id
				if envBot != nil {
					ownedBy, orphaned = ownedByBot, gone
				} else {
					ownedBy = ownedByUser
				}
			} else if adoptedProject != nil {
				project, ownedBy = adoptedProject, ownedByBot
			} else {
				orphaned = envBot != nil && gone
			}
		}
		if _, err := q.ExecContext(ctx, sqlScanUpsert, paneID, host, ws, tab, rawCwd, label, kind, optArg(envBot), optArg(project),
			optArg(f.Foreground), joinPorts(ob.Ports), revision, lastOutputAt, firstSeen, now, ownedBy, optArg(bound), orphaned); err != nil {
			return ScanOutcome{}, nil, err
		}
	}
	keep := make([]string, len(seen))
	for i, id := range seen {
		keep[i] = "'" + strings.ReplaceAll(id, "'", "''") + "'"
	}
	prevScratch, err := queryStrings(ctx, q, sqlScanPrevScratch, host)
	if err != nil {
		return ScanOutcome{}, nil, err
	}
	gone, err := queryStrings(ctx, q, fmt.Sprintf(sqlScanDeleteGone, strings.Join(keep, ",")), host, scannedAt)
	if err != nil {
		return ScanOutcome{}, nil, err
	}
	out := ScanOutcome{Panes: len(seen), Complete: complete}
	reserved, hasReserved := s.trackReservedScratch(host, prevScratch, seen, panes)
	if !complete {
		return out, gone, nil
	}
	cands, err := scratchCandidates(ctx, q, host)
	if err != nil {
		return ScanOutcome{}, nil, err
	}
	pick := PickScratch(cands, reserved, hasReserved)
	if pick != nil || !hasReserved {
		id := ""
		if pick != nil {
			id = pick.PaneID
		}
		if _, err := q.ExecContext(ctx, sqlScanSetScratch, id, host); err != nil {
			return ScanOutcome{}, nil, err
		}
	}
	if pick != nil {
		s.clearReservedScratch(host)
		if scratchName != "" && (pick.Label == nil || *pick.Label != scratchName) {
			out.RenameScratch = &pick.PaneID
		}
	}
	return out, gone, nil
}

func scratchCandidates(ctx context.Context, q db.CoreConn, host string) ([]ScratchCandidate, error) {
	rows, err := q.QueryContext(ctx, sqlScanCandidates, host)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ScratchCandidate
	for rows.Next() {
		var c ScratchCandidate
		var label sql.NullString
		if err := rows.Scan(db.StrictDests(&c.PaneID, &c.Kind, &c.OwnedBy, &c.Orphaned, &c.Scratch, &c.FirstSeen, &label)...); err != nil {
			return nil, err
		}
		if label.Valid {
			c.Label = &label.String
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *PaneScan) clearReservedScratch(host string) {
	s.mu.Lock()
	delete(s.reserved, host)
	s.mu.Unlock()
}

func (s *PaneScan) trackReservedScratch(host string, prevScratch, seen []string, panes []map[string]any) (string, bool) {
	alive := func(id string) bool {
		for _, p := range panes {
			if got, ok := paneStr(p, keyPaneID); ok && got == id {
				return true
			}
		}
		return false
	}
	inSeen := func(id string) bool {
		for _, v := range seen {
			if v == id {
				return true
			}
		}
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range prevScratch {
		if !inSeen(id) && alive(id) {
			s.reserved[host] = id
			break
		}
	}
	if id, ok := s.reserved[host]; ok && !alive(id) {
		delete(s.reserved, host)
	}
	id, ok := s.reserved[host]
	return id, ok
}

func PickScratch(cands []ScratchCandidate, reserved string, hasReserved bool) *ScratchCandidate {
	earliest := func(keep func(c *ScratchCandidate) bool) *ScratchCandidate {
		var best *ScratchCandidate
		for i := range cands {
			c := &cands[i]
			if c.OwnedBy != ownedByNone || c.Orphaned || !keep(c) {
				continue
			}
			if best == nil || c.FirstSeen < best.FirstSeen || (c.FirstSeen == best.FirstSeen && c.PaneID < best.PaneID) {
				best = c
			}
		}
		return best
	}
	if c := earliest(func(c *ScratchCandidate) bool { return c.Scratch || (hasReserved && c.PaneID == reserved) }); c != nil {
		return c
	}
	if hasReserved {
		return nil
	}
	return earliest(func(c *ScratchCandidate) bool { return c.Kind == kindShell })
}

func parseStamp(at string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339Nano, at)
	return t, err == nil
}

func (s *PaneScan) mayClaimOwner(ctx context.Context, q db.CoreConn, host, paneID, reporter string) (bool, error) {
	rows, err := q.QueryContext(ctx, sqlPurposeClaim, host, paneID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return true, rows.Err()
	}
	var owner, firstSeen sql.NullString
	var ownedBy string
	var adopted int64
	if err := rows.Scan(db.StrictDests(&owner, &ownedBy, &adopted, &firstSeen)...); err != nil {
		return false, err
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	if adopted != 0 || ownedBy == ownedByUser || (owner.Valid && owner.String != reporter) {
		return false, nil
	}
	if !firstSeen.Valid {
		return false, nil
	}
	t, ok := parseStamp(firstSeen.String)
	return ok && s.deps.Clock.Now().Sub(t) <= claimWindow, nil
}

func (s *PaneScan) NotePurpose(ctx context.Context, host, paneID string, bot db.Bot, purpose string) error {
	if !s.ready() {
		return ErrNotReady
	}
	if strings.TrimSpace(paneID) == "" {
		return nil
	}
	now := db.Now()
	var claim bool
	if err := s.store().Write(ctx, func(q db.CoreConn) error {
		var err error
		if claim, err = s.mayClaimOwner(ctx, q, host, paneID, bot.ID); err != nil {
			return err
		}
		var purposeArg any
		if purpose != "" {
			purposeArg = purpose
		}
		_, err = q.ExecContext(ctx, sqlPurposeUpsert, paneID, host, bot.ID, bot.ProjectID, bot.ProjectID, purposeArg, now, now, now, claim, claim, claim)
		return err
	}); err != nil {
		return err
	}
	if !claim {
		slog.Warn("pane purpose reported for a pane this bot does not own; only the purpose was recorded", "host", host, "pane_id", paneID, "bot", bot.ID)
	}
	slog.Info("pane purpose reported by the shim", "host", host, "pane_id", paneID, "bot", bot.ID, "has_purpose", purpose != "")
	s.deps.Panes.deps.Side.AnnounceIfChanged(ctx, host)
	return nil
}

func (s *PaneScan) secondsSince(at string) int64 {
	t, ok := parseStamp(at)
	if !ok {
		return 0
	}
	return int64(s.deps.Clock.Now().Sub(t) / time.Second)
}

func (s *PaneScan) gcSkip(kind string, scratch bool, ownedBy *string, gcOptin int64, lastOutputAt, firstSeen string, idleLimit int64) string {
	switch {
	case kind != kindShell:
		return gcNotAShell
	case scratch:
		return gcScratch
	case ownedBy != nil && *ownedBy == ownedByUser && gcOptin == 0:
		return gcUserPane
	case s.secondsSince(lastOutputAt) < idleLimit:
		return gcRecentOutput
	case lastOutputAt == firstSeen:
		return gcOutputUnmeasured
	}
	return ""
}

type gcRow struct {
	paneID, kind, lastOutputAt, firstSeen string
	workspace, tab, ownedBy               *string
	gcOptin                               int64
	scratch                               bool
}

func (s *PaneScan) gcRows(ctx context.Context, host string) ([]gcRow, error) {
	var out []gcRow
	err := s.store().Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlGCRows, host)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r gcRow
			var ws, tab, ownedBy sql.NullString
			if err := rows.Scan(db.StrictDests(&r.paneID, &r.kind, &ws, &tab, &r.lastOutputAt, &r.firstSeen, &r.gcOptin, &ownedBy, &r.scratch)...); err != nil {
				return err
			}
			for _, pair := range []struct {
				from sql.NullString
				to   **string
			}{{ws, &r.workspace}, {tab, &r.tab}, {ownedBy, &r.ownedBy}} {
				if pair.from.Valid {
					v := pair.from.String
					*pair.to = &v
				}
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}

func (s *PaneScan) GCPanes(ctx context.Context, host string) (int, error) {
	if !s.ready() {
		return 0, ErrNotReady
	}
	cfg := s.deps.Settings(ctx)
	rows, err := s.gcRows(ctx, host)
	if err != nil {
		return 0, err
	}
	closed := 0
	for _, r := range rows {
		if why := s.gcSkip(r.kind, r.scratch, r.ownedBy, r.gcOptin, r.lastOutputAt, r.firstSeen, cfg.IdleCloseSecs); why != "" {
			if why == gcOutputUnmeasured {
				slog.Debug("pane GC 跳過：輸出訊號從沒動過，量不到閒置多久", "host", host, "pane_id", r.paneID)
			}
			continue
		}
		ok, err := s.closeIfStillIdle(ctx, host, r, cfg.CloseLogLines)
		switch {
		case err != nil:
			slog.Warn("pane GC 放棄這一顆", "host", host, "pane_id", r.paneID, "error", err)
		case ok:
			closed++
		}
	}
	if closed > 0 {
		s.deps.Panes.deps.Side.AnnounceIfChanged(ctx, host)
	}
	return closed, nil
}

func tailLines(text string, n uint32) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if uint32(len(lines)) > n {
		lines = lines[uint32(len(lines))-n:]
	}
	return strings.Join(lines, "\n")
}

func (s *PaneScan) closeIfStillIdle(ctx context.Context, host string, r gcRow, logLines uint32) (bool, error) {
	p := s.deps.Panes
	dump, err := p.deps.Probe.Dump(ctx, ports.HostID(host))
	if err != nil {
		return false, err
	}
	fence, session, err := p.deps.Hosts.ClientFor(ctx, host)
	if err != nil {
		return false, err
	}
	f, ok := s.readFacts(ctx, fence, session, dump, r.paneID)
	if !ok {
		slog.Info("GC 前讀不到這顆 pane 的行程樹，這一輪不關", "host", host, "pane_id", r.paneID)
		return false, nil
	}
	if !f.ShellOnly {
		return false, nil
	}
	if listen, ok := s.listenPorts(ctx, host, f.ListenPIDs); !ok || len(listen) > 0 {
		return false, nil
	}
	tail := ""
	if read, err := s.deps.Herdr.PaneRead(ctx, fence, session, r.paneID, paneReadForGC, logLines); err != nil {
		tail = fmt.Sprintf(msgScreenUnread, err)
	} else {
		tail = tailLines(read.Text, logLines)
	}
	slog.Info("pane GC：閒置太久，關掉這顆 shell pane", "host", host, "pane_id", r.paneID, "workspace_id", r.workspace, "tab_id", r.tab, "screen_tail_lines", strings.Count(tail, "\n")+1)
	if err := p.closeAndConfirm(ctx, fence, session, r.workspace, r.tab, r.paneID); err != nil {
		return false, err
	}
	if err := p.deleteRow(ctx, host, r.paneID); err != nil {
		return false, err
	}
	p.deps.Side.ClearShellDraft(ctx, host, r.paneID)
	return true, nil
}

type notifyRow struct {
	paneID, kind, lastOutputAt, firstSeen       string
	workspace, foreground, listen, owner, bound sql.NullString
	orphaned                                    bool
}

func nullJSON(v sql.NullString) any {
	if v.Valid {
		return v.String
	}
	return nil
}

func (s *PaneScan) NotifyUnownedAndOrphans(ctx context.Context, host string) error {
	_, err := s.NotifyCount(ctx, host)
	return err
}

func (s *PaneScan) NotifyCount(ctx context.Context, host string) (int, error) {
	if !s.ready() {
		return 0, ErrNotReady
	}
	cutoff := s.deps.Clock.Now().Add(-unownedNotifyGrace).UTC().Format("2006-01-02T15:04:05.000Z")
	var list []notifyRow
	if err := s.store().Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlNotifyRows, host, cutoff)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r notifyRow
			if err := rows.Scan(db.StrictDests(&r.paneID, &r.kind, &r.workspace, &r.foreground, &r.listen, &r.lastOutputAt, &r.firstSeen, &r.owner, &r.bound, &r.orphaned)...); err != nil {
				return err
			}
			list = append(list, r)
		}
		return rows.Err()
	}); err != nil {
		return 0, err
	}
	sent := 0
	for _, r := range list {
		event, column, message := eventPaneUnowned, "unowned_notified_at", msgPaneUnowned
		if r.orphaned {
			event, column, message = eventPaneOrphaned, "orphan_notified_at", msgPaneOrphaned
		}
		payload := map[string]any{
			"host": host, "pane_id": r.paneID, "kind": r.kind, "workspace_id": nullJSON(r.workspace),
			"foreground": nullJSON(r.foreground), "listen_ports": nullJSON(r.listen), "last_output_at": r.lastOutputAt,
			"owner_bot_id": nullJSON(r.owner), "project_id": nullJSON(r.bound),
			"message": message,
		}
		key := fmt.Sprintf("%s:%s:%s:%s", event, host, r.paneID, r.firstSeen)
		pushed, err := s.deps.Inbox.PushPaneInbox(ctx, key, event, payload)
		if err != nil {
			return sent, err
		}
		if pushed {
			sent++
		}
		if err := s.store().Write(ctx, func(q db.CoreConn) error {
			_, err := q.ExecContext(ctx, fmt.Sprintf(sqlNotifyMark, column), db.Now(), host, r.paneID)
			return err
		}); err != nil {
			return sent, err
		}
	}
	return sent, nil
}
