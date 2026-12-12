//go:build unix

package promote

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Request struct {
	Name   *string
	Model  *string
	Effort *string
}

type ChildBot struct {
	ID           string
	ProjectID    string
	Name         string
	Kind         string
	ManagedBy    string
	HerdrSession *string
	Model        *string
	Effort       *string
	Identity     *string
	Persona      *string
	AutoApprove  bool
	Env          map[string]string
	Deleted      bool
}

type Project struct {
	ID   string
	Host string
	Path string
}

type ActiveRun struct {
	ID     string
	PaneID string
}

type Intent struct {
	ID string
}

type Deps interface {
	LockBot(ctx context.Context, botID string) (ports.BotLockGuard, error)
	Bot(ctx context.Context, botID string) (*ChildBot, error)
	RefuseDefaultSession(c *ChildBot) error
	Project(ctx context.Context, projectID string) (*Project, error)
	HasDescendants(ctx context.Context, botID string) (bool, error)
	TakenNames(ctx context.Context, projectID string) (func(string) bool, error)
	RemapDeprecatedModel(kind, model string) (string, bool)
	CanonicalModel(kind, model string) string
	NormalizeEffort(kind string, effort *string) (*string, error)
	ActiveRun(ctx context.Context, botID string) (*ActiveRun, error)
	LocateLive(ctx context.Context, run *ActiveRun) (Located, error)
	LocateRecorded(ctx context.Context, botID string) (Located, error)
	IdentityConfigDir(ctx context.Context, identity *string) (string, error)
	NewID() string
	BeginIntent(ctx context.Context, botID, recordedRunID string, payload map[string]any) (Intent, error)
	SavePromote(ctx context.Context, in Intent, step string, payload map[string]any) error
	NotifyPreserved(ctx context.Context, in Intent, paths []string) error
	AbandonIntent(ctx context.Context, in Intent, why string) error
	CompleteIntent(ctx context.Context, in Intent)
	SpawnRetry(in Intent, why string)
	Checkpoint(ctx context.Context, runID string, l Located) error
	StopBotLocked(ctx context.Context, guard ports.BotLockGuard) error
	StopChildForPromoteLocked(ctx context.Context, guard ports.BotLockGuard, runID string, intent Intent) error
	AdmitIdentity(ctx context.Context, identity *string) (release func())
	IdentityStillExists(ctx context.Context, identity *string) error
	AddBotToConfig(ctx context.Context, projectID string, b config.BotCfg) error
	SeedSessionRun(ctx context.Context, childID, newID, sessionID, transcript string) error
	StartResume(ctx context.Context, botID string) (string, error)
	TryLockBot(botID string) (ports.BotLockGuard, bool)
	DeleteBotFromConfig(ctx context.Context, botID string) error
	InsertSystemNote(ctx context.Context, botID, text string)
	RetireChild(ctx context.Context, botID string, intent Intent) (retired bool, err error)
	ScheduleRetention()
	PurgeBotDir(ctx context.Context, botID string)
	Emit(ctx context.Context, kind string, payload map[string]any)
	Hit(ctx context.Context, point, botID string)
}

type Service struct {
	D       Deps
	Allow   func(path string) error
	Halting func() bool
	Sleep   func(time.Duration)
}

func (s *Service) allow(path string) error {
	err := errors.New("promote has no transcript write gate wired")
	if s.Allow != nil {
		err = s.Allow(path)
	}
	if err != nil {
		return copyErr(err)
	}
	return nil
}

func (s *Service) leaveToRecovery(in Intent, why string) bool {
	if s.Halting == nil || !s.Halting() {
		return false
	}
	slog.Warn("promote interrupted by shutdown; leaving the intent for boot recovery", "intent", in.ID, "reason", why)
	return true
}

func (s *Service) giveUp(ctx context.Context, in Intent, st *Staged, why string) bool {
	if s.leaveToRecovery(in, why) {
		return false
	}
	if err := s.Rollback(ctx, in, st, why); err != nil {
		s.D.SpawnRetry(in, err.Error())
		return false
	}
	return true
}

func (s *Service) giveUpNewBot(ctx context.Context, in Intent, newID string, st *Staged, why string) bool {
	st.Payload["rollback_bot"] = true
	st.Payload["new_id"] = newID
	return s.giveUp(ctx, in, st, why)
}

func (s *Service) Rollback(ctx context.Context, in Intent, st *Staged, why string) error {
	if err := st.record("preserve"); err != nil {
		return err
	}
	if rollback, _ := st.Payload["rollback_bot"].(bool); rollback {
		id, _ := st.Payload["new_id"].(string)
		if id == "" || id == st.Payload["child_id"] {
			return errors.New("invalid promote rollback target")
		}
		guard, ok := s.D.TryLockBot(id)
		if !ok {
			return errors.New("promoted bot is locked; retry rollback")
		}
		defer guard.Unlock()
		if err := s.removePromoted(ctx, guard); err != nil {
			return err
		}
	}
	paths, err := st.preserve(s.allow)
	if len(paths) > 0 {
		err = errors.Join(err, s.D.NotifyPreserved(ctx, in, paths))
	}
	if err != nil {
		return err
	}
	return s.D.AbandonIntent(ctx, in, why)
}

func (s *Service) removePromoted(ctx context.Context, guard ports.BotLockGuard) error {
	id := guard.BotID()
	active, err := s.D.ActiveRun(ctx, id)
	if err != nil {
		return err
	}
	if active != nil {
		if err = s.D.StopBotLocked(ctx, guard); err != nil {
			return err
		}
		if active, err = s.D.ActiveRun(ctx, id); err != nil {
			return err
		}
		if active != nil {
			return errors.New("promoted bot still active after stop")
		}
	}
	if err = s.D.DeleteBotFromConfig(ctx, id); err != nil {
		return err
	}
	s.D.Emit(ctx, "bot_changed", map[string]any{"bot_id": id})
	return nil
}

func notFound(what string) error {
	return &ports.LcError{Kind: ports.LcNotFound, Message: what}
}

func up(err error) error {
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error()}
}

func (s *Service) Promote(ctx context.Context, id string, req Request) (map[string]any, error) {
	d := s.D
	ctx = context.WithoutCancel(ctx)
	guard, err := d.LockBot(ctx, id)
	if err != nil {
		return nil, up(err)
	}
	defer guard.Unlock()

	child, err := d.Bot(ctx, id)
	if err != nil {
		return nil, up(err)
	}
	if child == nil || child.Deleted {
		return nil, notFound("bot")
	}
	if child.ManagedBy != "child" {
		return nil, refuse("not_child", map[string]any{"message": "只有子 agent 需要升級；這顆本來就是頂層 bot。"})
	}
	if child.Kind != "claude" {
		return nil, refuse("unsupported_kind", map[string]any{"kind": child.Kind})
	}
	if err := d.RefuseDefaultSession(child); err != nil {
		return nil, err
	}
	project, err := d.Project(ctx, child.ProjectID)
	if err != nil {
		return nil, up(err)
	}
	if project == nil {
		return nil, notFound("project")
	}
	if project.Host != "local" {
		return nil, refuse("remote_not_supported", map[string]any{"host": project.Host})
	}
	hasKids, err := d.HasDescendants(ctx, id)
	if err != nil {
		return nil, up(err)
	}
	if hasKids {
		return nil, refuse("has_children", map[string]any{"message": "它自己還有子 agent；先處理掉孫 agent 再升級。"})
	}

	taken, err := d.TakenNames(ctx, child.ProjectID)
	if err != nil {
		return nil, err
	}
	name, err := PickName(child.Name, req.Name, taken)
	if err != nil {
		return nil, err
	}
	requested := RequestedModel(req.Model, child.Model)
	var remapped map[string]any
	var model *string
	if requested != nil {
		if to, ok := d.RemapDeprecatedModel("claude", *requested); ok {
			remapped = map[string]any{"model": map[string]any{"from": *requested, "to": to}}
		}
		m := d.CanonicalModel("claude", *requested)
		model = &m
	}
	effortIn := req.Effort
	if effortIn == nil {
		effortIn = child.Effort
	}
	effort, err := d.NormalizeEffort("claude", effortIn)
	if err != nil {
		return nil, &ports.LcError{Kind: ports.LcBad, Message: err.Error()}
	}

	run, err := d.ActiveRun(ctx, id)
	if err != nil {
		return nil, up(err)
	}
	var located Located
	if run != nil {
		located, err = d.LocateLive(ctx, run)
	} else {
		located, err = d.LocateRecorded(ctx, id)
	}
	if err != nil {
		return nil, err
	}
	cfgDir, err := d.IdentityConfigDir(ctx, child.Identity)
	if err != nil {
		return nil, up(err)
	}
	destDir := filepath.Join(cfgDir, "projects", CwdKey(project.Path))
	if err := s.allow(destDir); err != nil {
		return nil, err
	}

	dest := filepath.Join(destDir, located.SessionID+".jsonl")
	newID := d.NewID()
	payload := map[string]any{
		"child_id": id, "new_id": newID, "project_id": child.ProjectID, "name": name, "model": model, "effort": effort,
		"session_id": located.SessionID, "source": located.Src, "dest": dest,
	}
	intent, err := d.BeginIntent(ctx, id, located.RecordedRunID, payload)
	if err != nil {
		return nil, err
	}
	staged := &Staged{Source: located.Src, Dest: dest, Payload: payload, Save: func(step string, p map[string]any) error { return d.SavePromote(ctx, intent, step, p) }}
	if err = staged.stage(located.SessionID); err == nil {
		err = staged.record("ready")
	}
	if err != nil {
		s.giveUp(ctx, intent, staged, "staging failed")
		return nil, err
	}
	d.Hit(ctx, "promote_after_intent", id)

	if run != nil {
		if err := d.Checkpoint(ctx, run.ID, located); err != nil {
			s.giveUp(ctx, intent, staged, "checkpoint failed; rolled back")
			return nil, refuse("promote_checkpoint_failed", map[string]any{"message": err.Error(), "child_stopped": false})
		}
		stopErr := d.StopChildForPromoteLocked(ctx, guard, run.ID, intent)
		still, stillErr := d.ActiveRun(ctx, id)
		if stopErr != nil || stillErr != nil || still != nil {
			s.giveUp(ctx, intent, staged, "stop failed; rolled back")
			return nil, refuse("stop_failed", map[string]any{"message": "子 agent 停不掉，什麼都沒動。"})
		}
	}
	d.Hit(ctx, "promote_before_final_transcript", id)

	if err := staged.Finalize(located.SessionID); err != nil {
		d.SpawnRetry(intent, fmt.Sprintf("final transcript sync failed: %v", err))
		return nil, err
	}
	d.Hit(ctx, "promote_after_stop", id)

	release := d.AdmitIdentity(ctx, child.Identity)
	created := d.IdentityStillExists(ctx, child.Identity)
	if created == nil {
		created = d.AddBotToConfig(ctx, child.ProjectID, UserBotCfg(ChildSettings{
			Persona: child.Persona, AutoApprove: child.AutoApprove, Identity: child.Identity, Env: child.Env,
		}, newID, name, model, effort))
	}
	if release != nil {
		release()
	}
	if created != nil {
		s.giveUp(ctx, intent, staged, "create failed; rolled back")
		return nil, refuse("promote_create_failed", map[string]any{"message": created.Error(), "child_stopped": run != nil})
	}
	d.Hit(ctx, "promote_after_create", id)

	failure := d.SeedSessionRun(ctx, id, newID, located.SessionID, staged.Dest)
	var runID *string
	if failure == nil {
		r, err := d.StartResume(ctx, newID)
		if err != nil {
			failure = err
		} else {
			runID = &r
		}
	}
	if failure != nil {
		rolledBack := s.giveUpNewBot(ctx, intent, newID, staged, "start failed; rolled back")
		return nil, refuse("promote_start_failed", map[string]any{"message": failure.Error(), "child_stopped": run != nil, "rolled_back": rolledBack})
	}
	d.Hit(ctx, "promote_after_start", id)

	d.InsertSystemNote(ctx, newID, fmt.Sprintf("從子 agent %s 升級成頂層 bot：接續它的 claude session `%s`。", child.Name, located.SessionID))

	var retireErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			if s.Sleep != nil {
				s.Sleep(100 * time.Millisecond)
			} else {
				time.Sleep(100 * time.Millisecond)
			}
		}
		retired, err := d.RetireChild(ctx, id, intent)
		retireErr = err
		if err == nil {
			if retired {
				d.ScheduleRetention()
			}
			break
		}
	}
	if retireErr != nil {
		rolledBack := s.giveUpNewBot(ctx, intent, newID, staged, "child not removed; rolled back")
		return nil, refuse("promote_child_not_removed", map[string]any{"message": retireErr.Error(), "child_id": id, "rolled_back": rolledBack})
	}
	d.PurgeBotDir(ctx, id)
	d.CompleteIntent(ctx, intent)
	d.Emit(ctx, "bot_changed", map[string]any{"bot_id": id})
	d.Emit(ctx, "bot_changed", map[string]any{"bot_id": newID})
	d.Emit(ctx, "project_changed", map[string]any{"project_id": child.ProjectID})

	resp := map[string]any{
		"bot_id":          newID,
		"name":            name,
		"promoted_from":   map[string]any{"bot_id": id, "session_id": located.SessionID},
		"transcript_path": staged.Dest,
		"run_id":          runID,
	}
	if remapped != nil {
		resp["remapped"] = remapped
	}
	return resp, nil
}
