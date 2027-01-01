package expertcluster

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
)

type QuotaReader interface {
	Get(key string) (qm.Quota, bool)
}

type FiveHourRules interface {
	NoFiveHour(key string) bool
}

type MenuOrder interface {
	MenuPositions(projectID string) map[string]int
}

type DeputyProbe interface {
	Acting(ctx context.Context, botID string) bool
}

type Starter interface {
	StartBot(ctx context.Context, botID string) error
}

type Deps struct {
	Store      *db.CoreStore
	Quotas     QuotaReader
	Identities qm.Identities
	FiveHour   FiveHourRules
	Menu       MenuOrder
	Deputy     DeputyProbe
	Starter    Starter
	Clock      ports.Clock
	Hold       func() (rq.HoldDeps, error)
	Rules      func(ctx context.Context) []config.ExecutorRuleCfg
	Safety     *SafetyStore
}

var errMissingDeps = errors.New("expert cluster: store, quotas, identities, five-hour rules or deputy probe not wired")

func (d *Deps) ready() error {
	if d == nil || d.Store == nil || d.Quotas == nil || d.Identities == nil || d.FiveHour == nil || d.Deputy == nil {
		return errMissingDeps
	}
	return nil
}

func (d *Deps) now() time.Time {
	if d.Clock != nil {
		return d.Clock.Now().UTC()
	}
	return time.Now().UTC()
}

func (d *Deps) read(fn func(q db.CoreConn) error) error { return d.Store.Read(fn) }

func countByBot(ctx context.Context, q db.CoreConn, stmt string, projectID string) (map[string]int, error) {
	rows, err := q.QueryContext(ctx, stmt, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var id string
		var n int64
		if err := rows.Scan(db.StrictDests(&id, &n)...); err != nil {
			return nil, err
		}
		out[id] = int(n)
	}
	return out, rows.Err()
}

func scanStrings(ctx context.Context, q db.CoreConn, stmt string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(db.StrictDests(&s)...); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func scanRow(ctx context.Context, q db.CoreConn, stmt string, args []any, dest ...any) (bool, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return false, rows.Err()
	}
	if err := rows.Scan(db.StrictDests(dest...)...); err != nil {
		return false, err
	}
	return true, rows.Close()
}

func liveBots(ctx context.Context, q db.CoreConn) ([]db.Bot, error) {
	ids, err := scanStrings(ctx, q, sqlLiveBotIDs)
	if err != nil {
		return nil, err
	}
	out := make([]db.Bot, 0, len(ids))
	for _, id := range ids {
		b, err := db.Fetch[db.Bot](ctx, q, id)
		if err != nil {
			return nil, err
		}
		if b != nil && b.DeletedAt == nil {
			out = append(out, *b)
		}
	}
	return out, nil
}

func (d *Deps) bot(ctx context.Context, id string) (*db.Bot, error) {
	var b *db.Bot
	err := d.read(func(q db.CoreConn) error {
		var err error
		b, err = db.Fetch[db.Bot](ctx, q, id)
		return err
	})
	return b, err
}

func (d *Deps) SenderScope(ctx context.Context, sender db.Bot) (*Scope, error) {
	if err := d.ready(); err != nil {
		return nil, err
	}
	if sender.DeletedAt != nil {
		return nil, nil
	}
	role := deref(sender.Role)
	top := sender.ParentBotID == nil
	if role == "manager" && top {
		s := ScopeAll()
		return &s, nil
	}
	if (role == "advisor" || role == "specialist") && top && d.Deputy.Acting(ctx, sender.ID) {
		s := ScopeAll()
		return &s, nil
	}
	if role != "specialist" || !top {
		return nil, nil
	}
	var project *db.Project
	if err := d.read(func(q db.CoreConn) error {
		var err error
		project, err = db.Fetch[db.Project](ctx, q, sender.ProjectID)
		return err
	}); err != nil {
		return nil, err
	}
	if project == nil || project.Mode != "expert" || project.SpecialistDispatch == 0 {
		return nil, nil
	}
	ids, err := d.DispatchableExecutors(ctx, *project, sender)
	if err != nil {
		return nil, err
	}
	s := ScopeSpecialist(ids)
	return &s, nil
}

func (d *Deps) DispatchableExecutors(ctx context.Context, project db.Project, specialist db.Bot) (map[string]struct{}, error) {
	if err := d.ready(); err != nil {
		return nil, err
	}
	ok := project.Mode == "expert" && project.SpecialistDispatch != 0 && project.DeletedAt == nil && project.HandedOffTo == nil &&
		specialist.ProjectID == project.ID && specialist.DeletedAt == nil && specialist.ParentBotID == nil && deref(specialist.Role) == "specialist"
	out := map[string]struct{}{}
	if !ok {
		return out, nil
	}
	var ids []string
	if err := d.read(func(q db.CoreConn) error {
		var err error
		ids, err = scanStrings(ctx, q, sqlDispatchable, project.ID)
		return err
	}); err != nil {
		return nil, err
	}
	for _, id := range ids {
		out[id] = struct{}{}
	}
	return out, nil
}

func (d *Deps) ProjectClusters(ctx context.Context, projectID string) ([]Cluster, error) {
	members, err := d.ProjectExecutors(ctx, projectID)
	if err != nil {
		return nil, err
	}
	return Group(members), nil
}

func (d *Deps) ProjectExecutors(ctx context.Context, projectID string) ([]Member, error) {
	if err := d.ready(); err != nil {
		return nil, err
	}
	var members []Member
	var judged []judgeInput
	err := d.read(func(q db.CoreConn) error {
		project, err := db.Fetch[db.Project](ctx, q, projectID)
		if err != nil || project == nil {
			return err
		}
		bots, err := liveBots(ctx, q)
		if err != nil {
			return err
		}
		runs, err := rq.ActiveRunsByBot(ctx, q)
		if err != nil {
			return err
		}
		queued, err := countByBot(ctx, q, sqlQueuedTurnsByBot, projectID)
		if err != nil {
			return err
		}
		pending, err := countByBot(ctx, q, sqlPendingRelayByBot, projectID)
		if err != nil {
			return err
		}
		var menu map[string]int
		if d.Menu != nil {
			menu = d.Menu.MenuPositions(projectID)
		}
		for _, b := range bots {
			if !isExecutorBot(b, projectID) {
				continue
			}
			var run *db.Run
			if r, ok := runs[b.ID]; ok {
				run = &r
			}
			m := memberOf(b, run)
			m.Queue = queued[m.ID] + pending[m.ID]
			if pos, ok := menu[m.ID]; ok {
				p := pos
				m.MenuPos = &p
			}
			if m.Idle {
				var busy int64
				if _, err := scanRow(ctx, q, sqlMemberBusy, []any{m.ID}, &busy); err != nil {
					return err
				}
				if busy != 0 {
					m.Idle = false
				}
			}
			members = append(members, m)
			judged = append(judged, judgeInput{host: project.Host, bot: b, run: run})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	rules, safety := d.rules(ctx), d.Safety.snapshot()
	for i := range members {
		v := d.judge(ctx, judged[i], rules, safety)
		members[i].QuotaKey, members[i].BlockDrop, members[i].RunModel = v.key, v.drop, v.model
		members[i].First = v.first && !members[i].OffTier()
		members[i].QuotaBlocked = v.drop != ""
	}
	return members, nil
}

func (d *Deps) MemberIdle(ctx context.Context, botID string) bool {
	if d.ready() != nil {
		return false
	}
	b, err := d.bot(ctx, botID)
	if err != nil || b == nil || b.DeletedAt != nil {
		return false
	}
	members, err := d.ProjectExecutors(ctx, b.ProjectID)
	if err != nil {
		return false
	}
	for _, m := range members {
		if m.ID == botID {
			return m.ManagerUse && m.Running && m.Idle && !m.QuotaBlocked
		}
	}
	return false
}

func (d *Deps) StartOneIfNeeded(ctx context.Context, projectID, cluster string) *string {
	id, _ := d.startOne(ctx, projectID, cluster)
	return id
}

func (d *Deps) startOne(ctx context.Context, projectID, cluster string) (*string, <-chan struct{}) {
	clusters, err := d.ProjectClusters(ctx, projectID)
	if err != nil {
		return nil, nil
	}
	for _, c := range clusters {
		if c.Name != cluster {
			continue
		}
		if c.PickBest(nil) != nil {
			return nil, nil
		}
		return d.spawnMemberStart(ctx, c.Members)
	}
	return nil, nil
}

func (d *Deps) StartMemberIfNeeded(ctx context.Context, members []Member) *string {
	id, _ := d.spawnMemberStart(ctx, members)
	return id
}

func (d *Deps) spawnMemberStart(ctx context.Context, members []Member) (*string, <-chan struct{}) {
	pick := PickToStartMember(members)
	if pick == nil {
		return nil, nil
	}
	id := pick.ID
	done := make(chan struct{})
	starter := d.Starter
	go func() {
		defer gosafe.Recover("expertcluster.Deps.spawnMemberStart")
		defer close(done)
		if starter == nil {
			slog.Warn("cluster auto-start failed", "bot", id, "error", "starter not wired")
			return
		}
		if err := starter.StartBot(context.WithoutCancel(ctx), id); err != nil {
			slog.Warn("cluster auto-start failed", "bot", id, "error", err)
		}
	}()
	return &id, done
}

func (d *Deps) ClaimTarget(ctx context.Context, requestID, projectBot, cluster string) (*string, error) {
	if err := d.ready(); err != nil {
		return nil, err
	}
	gone := func(why string) (*string, error) {
		return nil, d.Store.Write(ctx, func(q db.CoreConn) error {
			_, err := q.ExecContext(ctx, sqlRequestGone, why, requestID)
			return err
		})
	}
	auto, isAuto := ParseAutoTarget(cluster)
	var from string
	var track, rawKey sql.NullString
	var found bool
	if err := d.read(func(q db.CoreConn) error {
		var err error
		found, err = scanRow(ctx, q, sqlRequestRow, []any{requestID}, &from, &track, &rawKey)
		return err
	}); err != nil {
		return nil, err
	}
	var sender *db.Bot
	if found {
		var err error
		if sender, err = d.bot(ctx, from); err != nil {
			return nil, err
		}
	}
	if sender == nil {
		return gone(fmt.Sprintf("cluster %s: sender not found", cluster))
	}
	var members []Member
	if isAuto {
		all, err := d.ProjectExecutors(ctx, sender.ProjectID)
		if err != nil {
			return nil, err
		}
		for _, m := range all {
			if TierOf(m.Kind, m.Model) == auto.Tier {
				members = append(members, m)
			}
		}
	} else {
		key, ok := ClusterKey{}, false
		if rawKey.Valid {
			key, ok = ParseClusterKey(rawKey.String)
		}
		if !ok || key.ProjectID != sender.ProjectID {
			return gone(fmt.Sprintf("cluster %s: original cluster identity unavailable; please resubmit", cluster))
		}
		all, err := d.ProjectExecutors(ctx, key.ProjectID)
		if err != nil {
			return nil, err
		}
		for _, m := range all {
			if key.matches(m) {
				members = append(members, m)
			}
		}
	}
	scope, err := d.SenderScope(ctx, *sender)
	if err != nil {
		return nil, err
	}
	if scope == nil {
		return gone(fmt.Sprintf("cluster %s: sender may no longer dispatch to clusters", cluster))
	}
	kept := members[:0]
	for _, m := range members {
		if scope.Allows(m.ID) {
			kept = append(kept, m)
		}
	}
	members = kept
	if len(members) == 0 {
		return gone(fmt.Sprintf("cluster %s: no member the sender may dispatch to", cluster))
	}
	var wantTrack *string
	if isAuto && auto.Track != nil {
		wantTrack = auto.Track
	} else if track.Valid {
		t := track.String
		wantTrack = &t
	}
	choose := PickBestMember
	if isAuto {
		choose = PickAutoMember
	}
	pick := choose(d.notRefused(requestID, members), wantTrack)
	if pick == nil {
		pick = choose(members, wantTrack)
	}
	if pick == nil {
		d.StartMemberIfNeeded(ctx, members)
		return nil, nil
	}
	id := pick.ID
	if id == projectBot {
		return &id, nil
	}
	var moved int64
	if err := d.Store.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, sqlMoveRequestTarget, id, requestID, projectBot, projectBot)
		if err != nil {
			return err
		}
		moved, err = res.RowsAffected()
		return err
	}); err != nil {
		return nil, err
	}
	if moved == 1 {
		return &id, nil
	}
	var curTo, curState string
	var stillThere bool
	if err := d.read(func(q db.CoreConn) error {
		var err error
		stillThere, err = scanRow(ctx, q, sqlRequestTargetRow, []any{requestID}, &curTo, &curState)
		return err
	}); err != nil || !stillThere {
		return nil, err
	}
	if curTo != projectBot {
		return &curTo, nil
	}
	var turnExists int64
	if err := d.read(func(q db.CoreConn) error {
		var err error
		_, err = scanRow(ctx, q, sqlRequestTurnExists, []any{projectBot, requestID}, &turnExists)
		return err
	}); err != nil {
		return nil, err
	}
	if turnExists == 1 {
		return &projectBot, nil
	}
	return nil, ports.ErrClaimCollision
}
