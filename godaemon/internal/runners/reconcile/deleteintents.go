package reconcile

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	DeleteIntentTTLSecs int64 = 60 * 60

	kindDeleteBot     = "delete_bot"
	kindDeleteProject = "delete_project"
	kindPromote       = "promote"

	whyNeverDecided = "the delete was never decided"
)

type IntentBeginner interface {
	InsertClaimed(ctx context.Context, kind, subject, host string, payload any, ttlSecs int64, boot string) (string, bool, error)
}

type DeleteWorld interface {
	ConfigHasBot(ctx context.Context, botID string) bool
	ConfigHasProject(ctx context.Context, projectID string) bool
	ScheduleRetentionAfterDelete()
	ClearDrafts(ctx context.Context, keys []string)
	RevokeBotShare(ctx context.Context, botID string) error
	RevokeProjectShares(ctx context.Context, projectID string) error
	StopForDeleteLocked(ctx context.Context, botID string) error
	SoftDeleteChild(ctx context.Context, botID string) error
	PurgeBotDir(ctx context.Context, botID, host string)
}

type DeleteDeps struct {
	Store   *db.CoreStore
	Intents IntentStore
	Begin   IntentBeginner
	World   DeleteWorld
	Locks   ports.BotLock
	Events  Events
	BootID  string
}

type intentDriver struct {
	intents       IntentStore
	boot          string
	what          string
	claim         func(context.Context, string, string) (bool, error)
	recordFailure func(context.Context, string, string) (bool, error)
}

func (d intentDriver) drive(ctx context.Context, id string, resume func(context.Context, Intent) error, fail func(context.Context, string, error) Outcome) Outcome {
	claimed, err := d.claim(ctx, id, d.boot)
	if err != nil {
		return Outcome{kind: outcomeRetry, Why: "cannot claim the intent: " + err.Error()}
	}
	if !claimed {
		cur, err := d.intents.Get(ctx, id)
		switch {
		case err != nil:
			return Outcome{kind: outcomeRetry, Why: "cannot inspect an unclaimed intent: " + err.Error()}
		case cur != nil && cur.Status == "running" && cur.OwnerBoot != nil && *cur.OwnerBoot == d.boot:
			slog.Warn(d.what+" intent was left running by this boot; resuming it", "intent", id)
		default:
			return Outcome{kind: outcomeFinished}
		}
	}
	intent, err := d.intents.Get(ctx, id)
	if err != nil {
		return fail(ctx, id, fmt.Errorf("cannot read the intent: %w", err))
	}
	if intent == nil {
		return Outcome{kind: outcomeFinished}
	}
	if err := resume(ctx, *intent); err != nil {
		return fail(ctx, id, err)
	}
	return Outcome{kind: outcomeFinished}
}

func (d intentDriver) failAttempt(ctx context.Context, id string, failure error) Outcome {
	why := failure.Error()
	gaveUp, err := d.recordFailure(ctx, id, why)
	switch {
	case err == nil && gaveUp:
		slog.Error("interrupted "+d.what+" could not be completed; gave up and told AGM", "intent", id, "error", why)
		return Outcome{kind: outcomeFinished}
	case err == nil:
		return Outcome{kind: outcomeRetry, Why: why}
	}
	if _, err2 := d.intents.RecordFailureOnOwned(ctx, id, d.boot, why); err2 != nil {
		return Outcome{kind: outcomeRetry, Why: fmt.Sprintf("%s（且記不下失敗：%v；改寫回 pending 也失敗：%v）", why, err, err2)}
	}
	return Outcome{kind: outcomeRetry, Why: fmt.Sprintf("%s（且記不下失敗：%v）", why, err)}
}

func (d intentDriver) stillOurs(ctx context.Context, id string) (bool, error) {
	cur, err := d.intents.Get(ctx, id)
	if err != nil {
		return false, fmt.Errorf("db: %w", err)
	}
	return cur != nil && cur.Status == "running", nil
}

type DeleteRecovery struct {
	deps   DeleteDeps
	driver intentDriver
	tasks  *tasks
	delay  func(attempt int) time.Duration
}

func NewDeleteRecovery(deps DeleteDeps) (*DeleteRecovery, error) {
	if deps.Store == nil || deps.Intents == nil || deps.Begin == nil || deps.World == nil || deps.Locks == nil || deps.Events == nil || deps.BootID == "" {
		return nil, ErrNotReady
	}
	return &DeleteRecovery{deps: deps, driver: intentDriver{intents: deps.Intents, boot: deps.BootID, what: "delete", claim: deps.Intents.Claim, recordFailure: deps.Intents.RecordFailure}, tasks: newTasks(), delay: RecoveryRetryDelay}, nil
}

func (r *DeleteRecovery) ready() bool { return r != nil && r.tasks != nil }

func (r *DeleteRecovery) Close() {
	if r.ready() {
		r.tasks.close()
	}
}

func (r *DeleteRecovery) Begin(ctx context.Context, kind, subject, host string, payload any) (string, error) {
	if !r.ready() {
		return "", ErrNotReady
	}
	id, claimed, err := r.deps.Begin.InsertClaimed(ctx, kind, subject, host, payload, DeleteIntentTTLSecs, r.deps.BootID)
	if err != nil {
		return "", &ports.LcError{Kind: ports.LcUpstream, Message: fmt.Sprintf("cannot record the %s intent: %v", kind, err)}
	}
	if !claimed {
		slog.Warn("the delete intent was already held by this boot", "intent", id)
	}
	return id, nil
}

func (r *DeleteRecovery) Abandon(ctx context.Context, id, why string) {
	if !r.ready() {
		return
	}
	if err := r.deps.Intents.Abandon(ctx, id, why); err != nil {
		slog.Warn("could not abandon the delete intent", "intent", id, "error", err)
	}
}

func (r *DeleteRecovery) Complete(ctx context.Context, id string) {
	if !r.ready() {
		return
	}
	if err := r.deps.Intents.Complete(ctx, id); err != nil {
		slog.Warn("could not complete the delete intent; boot recovery will verify it", "intent", id, "error", err)
	}
}

func (r *DeleteRecovery) SpawnRetry(id, why string) {
	if !r.ready() {
		return
	}
	r.tasks.spawn(func(ctx context.Context) {
		gaveUp, err := r.deps.Intents.RecordFailure(ctx, id, why)
		switch {
		case err == nil && gaveUp:
			return
		case err != nil:
			slog.Warn("could not record the delete failure; retrying anyway", "intent", id, "error", err)
			if _, err2 := r.deps.Intents.RecordFailureOnOwned(ctx, id, r.deps.BootID, why); err2 != nil {
				slog.Warn("could not hand the delete intent back to pending either", "intent", id, "error", err2)
			}
		}
		r.retryLoop(ctx, id)
	})
}

func (r *DeleteRecovery) retryLoop(ctx context.Context, id string) {
	for attempt := 0; ; attempt++ {
		if !sleepCtx(ctx, r.delay(attempt)) {
			return
		}
		if r.DriveOnce(ctx, id).Finished() {
			return
		}
	}
}

func (r *DeleteRecovery) RecoverHost(ctx context.Context, host string) {
	if !r.ready() {
		slog.Warn("delete intent recovery is not ready; skipping", "host", host)
		return
	}
	open, err := r.deps.Intents.Open(ctx)
	if err != nil {
		slog.Warn("cannot list open delete intents yet", "error", err, "host", host)
		return
	}
	for _, i := range open {
		if (i.Kind != kindDeleteBot && i.Kind != kindDeleteProject) || i.Host != host {
			continue
		}
		if out := r.DriveOnce(ctx, i.ID); out.Retry() {
			slog.Warn("interrupted delete could not be completed yet; retrying in the background", "intent", i.ID, "subject", i.SubjectID, "error", out.Why)
			id := i.ID
			r.tasks.spawn(func(ctx context.Context) { r.retryLoop(ctx, id) })
		}
	}
}

func (r *DeleteRecovery) DriveOnce(ctx context.Context, id string) Outcome {
	if !r.ready() {
		return Outcome{kind: outcomeRetry, Why: ErrNotReady.Error()}
	}
	return r.driver.drive(ctx, id, func(ctx context.Context, intent Intent) error {
		switch intent.Kind {
		case kindDeleteBot:
			return r.resumeBot(ctx, intent)
		case kindDeleteProject:
			return r.resumeProject(ctx, intent)
		}
		return fmt.Errorf("unknown delete intent kind %s", intent.Kind)
	}, r.driver.failAttempt)
}

type snapshotBot struct {
	id, managedBy string
}

func deleteSnapshot(intent Intent) ([]snapshotBot, error) {
	var top any
	if err := serdejson.UnmarshalString(intent.PayloadJSON, &top); err != nil {
		return nil, fmt.Errorf("invalid delete intent payload: %v", err)
	}
	obj, _ := top.(map[string]any)
	bots, ok := obj["bots"].([]any)
	if !ok {
		return nil, errors.New("delete intent has no bot snapshot array")
	}
	out := make([]snapshotBot, 0, len(bots))
	for _, b := range bots {
		m, _ := b.(map[string]any)
		id, ok := m["id"].(string)
		if !ok {
			return nil, errors.New("delete intent bot snapshot has no string id")
		}
		managedBy, ok := m["managed_by"].(string)
		if !ok {
			return nil, errors.New("delete intent bot snapshot has no string managed_by")
		}
		out = append(out, snapshotBot{id: id, managedBy: managedBy})
	}
	return out, nil
}

func (r *DeleteRecovery) bot(ctx context.Context, id string) (*db.Bot, error) {
	var bot *db.Bot
	err := r.deps.Store.Read(func(q db.CoreConn) error {
		var err error
		bot, err = db.Fetch[db.Bot](ctx, q, id)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("db: %w", err)
	}
	return bot, nil
}

func (r *DeleteRecovery) resumeBot(ctx context.Context, intent Intent) error {
	parent := intent.SubjectID
	children, err := deleteSnapshot(intent)
	if err != nil {
		return err
	}
	ids := make([]ports.BotID, 0, len(children)+1)
	for _, c := range children {
		ids = append(ids, c.id)
	}
	ids = append(ids, parent)
	locks, err := r.deps.Locks.LockBotsInOrder(ctx, ids)
	if err != nil {
		return fmt.Errorf("bot lock: %w", err)
	}
	defer locks.Unlock()
	if ours, err := r.driver.stillOurs(ctx, intent.ID); err != nil || !ours {
		return err
	}
	p, err := r.bot(ctx, parent)
	if err != nil {
		return err
	}
	if p != nil && p.DeletedAt == nil {
		if p.ManagedBy != managedChild && !r.deps.World.ConfigHasBot(ctx, parent) {
			return errors.New("the bot is gone from config.toml but its soft delete is not projected yet")
		}
		return r.deps.Intents.Abandon(ctx, intent.ID, whyNeverDecided)
	}
	r.deps.World.ScheduleRetentionAfterDelete()
	keys := make([]string, 0, len(children)+1)
	keys = append(keys, "bot:"+parent)
	for _, c := range children {
		keys = append(keys, "bot:"+c.id)
	}
	r.deps.World.ClearDrafts(ctx, keys)
	if err := r.deps.World.RevokeBotShare(ctx, parent); err != nil {
		return fmt.Errorf("cannot revoke bot share %s: %v", parent, err)
	}
	host := intent.Host
	for _, c := range children {
		if err := r.deps.World.RevokeBotShare(ctx, c.id); err != nil {
			return fmt.Errorf("cannot revoke child share %s: %v", c.id, err)
		}
		child, err := r.bot(ctx, c.id)
		if err != nil {
			return err
		}
		if child == nil {
			continue
		}
		settled := r.deps.World.StopForDeleteLocked(ctx, c.id)
		if child.DeletedAt == nil {
			if err := r.deps.World.SoftDeleteChild(ctx, c.id); err != nil {
				return fmt.Errorf("cannot soft-delete child %s: %v", c.id, err)
			}
		}
		if settled == nil {
			childHost := host
			if err := r.deps.Store.Read(func(q db.CoreConn) error {
				h, err := db.BotHost(ctx, q, c.id)
				if err == nil {
					childHost = h
				}
				return err
			}); err != nil {
				childHost = host
			}
			r.deps.World.PurgeBotDir(ctx, c.id, childHost)
		}
		emit(ctx, r.deps.Events, "bot_changed", map[string]any{"bot_id": c.id})
	}
	if r.deps.World.StopForDeleteLocked(ctx, parent) == nil {
		r.deps.World.PurgeBotDir(ctx, parent, host)
	}
	emit(ctx, r.deps.Events, "bot_changed", map[string]any{"bot_id": parent})
	return r.deps.Intents.Complete(ctx, intent.ID)
}

func (r *DeleteRecovery) resumeProject(ctx context.Context, intent Intent) error {
	projectID := intent.SubjectID
	bots, err := deleteSnapshot(intent)
	if err != nil {
		return err
	}
	ids := make([]ports.BotID, 0, len(bots))
	for _, b := range bots {
		ids = append(ids, b.id)
	}
	locks, err := r.deps.Locks.LockBotsInOrder(ctx, ids)
	if err != nil {
		return fmt.Errorf("bot lock: %w", err)
	}
	defer locks.Unlock()
	if ours, err := r.driver.stillOurs(ctx, intent.ID); err != nil || !ours {
		return err
	}
	var project *db.Project
	if err := r.deps.Store.Read(func(q db.CoreConn) error {
		var err error
		project, err = db.ProjectByID(ctx, q, projectID)
		return err
	}); err != nil {
		return fmt.Errorf("db: %w", err)
	}
	if project != nil && project.DeletedAt == nil {
		if r.deps.World.ConfigHasProject(ctx, projectID) {
			return r.deps.Intents.Abandon(ctx, intent.ID, whyNeverDecided)
		}
		return errors.New("the project is gone from config.toml but its soft delete is not projected yet")
	}
	r.deps.World.ScheduleRetentionAfterDelete()
	keys := make([]string, 0, len(bots)+1)
	keys = append(keys, "group:"+projectID)
	for _, b := range bots {
		keys = append(keys, "bot:"+b.id)
	}
	r.deps.World.ClearDrafts(ctx, keys)
	if err := r.deps.World.RevokeProjectShares(ctx, projectID); err != nil {
		return fmt.Errorf("cannot revoke project shares: %v", err)
	}
	host := intent.Host
	for _, b := range bots {
		bot, err := r.bot(ctx, b.id)
		if err != nil {
			return err
		}
		if bot == nil {
			continue
		}
		if bot.DeletedAt == nil {
			if b.managedBy == "user" {
				return fmt.Errorf("user bot %s is not soft-deleted yet (projection pending)", b.id)
			}
			if err := r.deps.World.SoftDeleteChild(ctx, b.id); err != nil {
				return fmt.Errorf("cannot soft-delete child %s: %v", b.id, err)
			}
		}
		r.deps.World.PurgeBotDir(ctx, b.id, host)
	}
	emit(ctx, r.deps.Events, "project_changed", map[string]any{"project_id": projectID})
	return r.deps.Intents.Complete(ctx, intent.ID)
}
