package relaypolicy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

const (
	sqlRequesterLive   = "SELECT EXISTS(SELECT 1 FROM bots WHERE id=? AND deleted_at IS NULL)"
	sqlParticipants    = "SELECT EXISTS(SELECT 1 FROM bots WHERE id=? AND deleted_at IS NULL) AND EXISTS(SELECT 1 FROM bots b JOIN projects p ON p.id=b.project_id WHERE b.id=? AND b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.handed_off_to IS NULL)"
	sqlSharedBot       = "SELECT EXISTS(SELECT 1 FROM shared_bots WHERE bot_id=?)"
	sqlProjectManager  = "SELECT name FROM bots WHERE project_id=? AND role='manager' AND managed_by='user' AND deleted_at IS NULL LIMIT 1"
	sqlSpecialistReply = "SELECT EXISTS(SELECT 1 FROM relay_requests WHERE from_bot_id=? AND to_bot_id=? AND (state IN ('pending','delivered') OR answered_at >= ? OR notified_at >= ?))"

	SharedBotNotDispatchable = "shared_bot_not_dispatchable"
)

type Deputy interface {
	RedirectedOpen(ctx context.Context, from, to string) (bool, error)
	Acting(ctx context.Context, botID string) bool
}

type Policy struct {
	Store  *db.CoreStore
	Deputy Deputy
}

var _ relay.Policy = Policy{}

var errMissingDeps = errors.New("relaypolicy: missing dependency")

func denied(reason string) error {
	return &relay.PolicyError{Kind: relay.DenyDenied, Reason: reason}
}

func unavailable(err error) error {
	return &relay.PolicyError{Kind: relay.DenyUnavailable, Reason: err.Error()}
}

func MemberDisabledBody(message string) map[string]any {
	return map[string]any{"error": "forbidden", "reason": "member_disabled", "message": message}
}

func (p Policy) PromptAllowed(ctx context.Context, from, to string, a relay.Admission) error {
	_, err := p.PromptBasis(ctx, from, to, a)
	return err
}

func (p Policy) scalarBool(ctx context.Context, stmt string, args ...any) (bool, error) {
	var v bool
	err := p.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, stmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			if err := rows.Err(); err != nil {
				return err
			}
			return sql.ErrNoRows
		}
		return rows.Scan(db.StrictDests(&v)...)
	})
	return v, err
}

func (p Policy) managerName(ctx context.Context, project string) (*string, error) {
	var name *string
	err := p.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlProjectManager, project)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			var n string
			if err := rows.Scan(db.StrictDests(&n)...); err != nil {
				return err
			}
			name = &n
		}
		return rows.Err()
	})
	return name, err
}

type snapshot struct {
	from, to               *db.Bot
	project, targetProject *db.Project
}

func (p Policy) load(ctx context.Context, fromID, toID string) (snapshot, error) {
	var s snapshot
	err := p.Store.Read(func(q db.CoreConn) error {
		var err error
		if s.from, err = db.Fetch[db.Bot](ctx, q, fromID); err != nil || s.from == nil {
			return err
		}
		if s.to, err = db.Fetch[db.Bot](ctx, q, toID); err != nil || s.to == nil {
			return err
		}
		if s.project, err = db.ProjectByID(ctx, q, s.from.ProjectID); err != nil || s.project == nil {
			return err
		}
		s.targetProject, err = db.ProjectByID(ctx, q, s.to.ProjectID)
		return err
	})
	return s, err
}

func role(b *db.Bot) string {
	if b.Role == nil {
		return ""
	}
	return *b.Role
}

func isMember(r string) bool { return r == "executor" || r == "advisor" || r == "specialist" }

func (p Policy) PromptBasis(ctx context.Context, fromID, toID string, a relay.Admission) (*string, error) {
	if p.Store == nil || p.Deputy == nil {
		return nil, unavailable(errMissingDeps)
	}
	if a == relay.AdmitResultNotice {
		live, err := p.scalarBool(ctx, sqlRequesterLive, fromID)
		if err != nil {
			return nil, unavailable(err)
		}
		if !live {
			return nil, denied("requester unavailable")
		}
		return nil, nil
	}
	if fromID == toID {
		return nil, denied("relay_self")
	}
	live, err := p.scalarBool(ctx, sqlParticipants, fromID, toID)
	if err != nil {
		return nil, unavailable(err)
	}
	if !live {
		return nil, denied("relay participant or project unavailable")
	}
	if a == relay.AdmitDeliver {
		open, err := p.Deputy.RedirectedOpen(ctx, fromID, toID)
		if err != nil {
			return nil, unavailable(err)
		}
		if open {
			return nil, nil
		}
	}
	s, err := p.load(ctx, fromID, toID)
	switch {
	case err != nil:
		return nil, unavailable(err)
	case s.from == nil:
		return nil, denied("source_missing")
	case s.to == nil:
		return nil, denied("target_missing")
	case s.project == nil || s.targetProject == nil:
		return nil, denied("project_missing")
	}
	from, to, project, target := s.from, s.to, s.project, s.targetProject
	shared, err := p.scalarBool(ctx, sqlSharedBot, to.ID)
	if err != nil {
		return nil, unavailable(err)
	}
	if shared {
		return nil, denied(SharedBotNotDispatchable)
	}
	agmRole, err := store.RoleOfBot(ctx, p.Store, from.ID)
	if err != nil {
		return nil, unavailable(err)
	}
	isAGM := agmRole != nil
	if !isAGM && isMember(role(to)) && to.ManagerUse == 0 {
		return nil, &relay.PolicyError{Kind: relay.DenyMemberDisabled, Reason: fmt.Sprintf("%s 已被使用者停用（側欄『停用』鈕／manager_use=false），管理者無法派工；請使用者在 AG Man 側欄重新啟用", to.Name)}
	}
	if isAGM {
		return nil, nil
	}
	if role(to) == "scheduler" {
		return nil, denied("schedule_bot_not_dispatchable")
	}
	fromIsFront := from.ParentBotID == nil && (role(from) == "manager" || (project.Mode == "expert" && project.DeputyBotID != nil && *project.DeputyBotID == from.ID))
	if from.ProjectID != to.ProjectID && (project.Mode == "expert" || target.Mode == "expert") {
		toFront := role(to) == "manager" && to.ParentBotID == nil
		allowed := fromIsFront
		if target.Mode == "expert" {
			allowed = toFront && (project.Mode != "expert" || fromIsFront)
		}
		if !allowed {
			return nil, denied("expert_cross_project")
		}
	}
	if project.Mode != "expert" {
		return nil, nil
	}
	directFamily := from.ParentBotID != nil && *from.ParentBotID == to.ID
	if !directFamily && a == relay.AdmitNewRequest {
		var run *db.Run
		if err := p.Store.Read(func(q db.CoreConn) (err error) {
			run, err = db.ActiveRun(ctx, q, from.ID)
			return err
		}); err != nil {
			return nil, unavailable(err)
		}
		expected := fmt.Sprintf("%s:%s:%s:%s", project.ID, project.Host, project.Mode, role(from))
		if run == nil || run.RuntimeRolePolicy == nil || *run.RuntimeRolePolicy != expected {
			return nil, denied("role_not_applied")
		}
	}
	if directFamily || role(to) == "manager" || role(to) == "advisor" || role(from) == "manager" || from.ProjectID != to.ProjectID {
		return nil, nil
	}
	var bases []string
	if SpecialistDispatchAllows(project, from, to) {
		bases = append(bases, "specialist:"+project.ID)
	}
	if DeputyDispatchAllows(project, from, to) || p.Deputy.Acting(ctx, from.ID) {
		bases = append(bases, "deputy:"+project.ID)
	}
	if SpecialistReplyAllows(project, from, to) {
		open, err := p.specialistReplyOpen(ctx, to.ID, from.ID, time.Now())
		if err != nil {
			return nil, unavailable(err)
		}
		if open {
			bases = append(bases, "reply:"+project.ID)
		}
	}
	if len(bases) > 0 {
		joined := strings.Join(bases, ",")
		return &joined, nil
	}
	manager, err := p.managerName(ctx, project.ID)
	if err != nil {
		return nil, unavailable(err)
	}
	name := "（未指定）"
	if manager != nil {
		name = *manager
	}
	targetRole := role(to)
	if targetRole == "" {
		targetRole = "沒有角色的成員"
	}
	hint := "請改送給管理者 " + name
	if role(from) == "specialist" && role(to) == "executor" {
		hint = "本專案的「專家可直接派工給執行者」開關已關閉，請改送給管理者 " + name
	}
	return nil, denied(targetRole + " 只接受 manager 派工，" + hint)
}

func APIBotConsultable(project *db.Project, to *db.Bot, from *db.Bot) bool {
	if role(to) == "advisor" {
		return true
	}
	return project.Mode == "parent_child" && project.ID == to.ProjectID && to.Role == nil && to.ParentBotID == nil &&
		from != nil && from.ProjectID == to.ProjectID && from.ParentBotID == nil && from.DeletedAt == nil
}

func (p Policy) specialistReplyOpen(ctx context.Context, specialist, member string, now time.Time) (bool, error) {
	cutoff := rstime.Time{Instant: now.Add(-24 * time.Hour)}.ISOMillis()
	return p.scalarBool(ctx, sqlSpecialistReply, specialist, member, cutoff, cutoff)
}

func DeputyDispatchAllows(project *db.Project, from, to *db.Bot) bool {
	return project.Mode == "expert" && project.DeputyBotID != nil && *project.DeputyBotID == from.ID &&
		project.DeletedAt == nil && project.HandedOffTo == nil &&
		from.ProjectID == project.ID && to.ProjectID == project.ID &&
		from.ParentBotID == nil && to.ParentBotID == nil &&
		from.DeletedAt == nil && to.DeletedAt == nil &&
		(role(to) == "specialist" || role(to) == "executor")
}

func SpecialistReplyAllows(project *db.Project, from, to *db.Bot) bool {
	return project.Mode == "expert" && project.DeletedAt == nil && project.HandedOffTo == nil &&
		from.ProjectID == project.ID && to.ProjectID == project.ID &&
		from.ParentBotID == nil && to.ParentBotID == nil &&
		from.DeletedAt == nil && to.DeletedAt == nil &&
		(role(from) == "executor" || role(from) == "advisor") && role(to) == "specialist"
}

func SpecialistDispatchAllows(project *db.Project, from, to *db.Bot) bool {
	return project.Mode == "expert" && project.SpecialistDispatch != 0 &&
		project.DeletedAt == nil && project.HandedOffTo == nil &&
		from.ProjectID == project.ID && to.ProjectID == project.ID &&
		from.ParentBotID == nil && to.ParentBotID == nil &&
		from.DeletedAt == nil && to.DeletedAt == nil &&
		role(from) == "specialist" && role(to) == "executor"
}
