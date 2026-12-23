package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/intents"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	localHost        = "local"
	promoteWaitLimit = 10 * time.Minute

	whyPromoteRecovered  = "promote_recovered"
	whyChildNeverStopped = "the child was never stopped"

	sqlPromoteSource  = "SELECT transcript_path FROM runs WHERE bot_id = ? AND native_session_id = ? AND transcript_path IS NOT NULL ORDER BY started_at DESC, rowid DESC LIMIT 1"
	sqlPromoteSeed    = "INSERT INTO runs (id, bot_id, state, agent_status, native_session_id, transcript_path, started_at, ended_at) VALUES (?,?,'stopped','idle',?,?,?,?)"
	sqlPromoteRuns    = "SELECT COUNT(*) FROM runs WHERE bot_id = ?"
	sqlPromoteStarted = "SELECT COUNT(*) FROM runs WHERE bot_id = ? AND (state IN ('running','stopping') OR (state <> 'starting' AND (ended_at IS NULL OR (ended_at <> started_at AND agent_status <> 'unknown'))))"
)

type FileIdentity struct {
	Dev uint64
	Ino uint64
}

type PromotedBot struct {
	Child     db.Bot
	ProjectID string
	NewID     string
	Name      string
	Model     *string
	Effort    *string
}

type PromoteWorld interface {
	RollbackPromote(ctx context.Context, id string, p map[string]any, why string) error
	FinalizeStagedTranscript(ctx context.Context, id string, p map[string]any, source, dest, sessionID string, sourceIdentity, stagedIdentity *FileIdentity) error
	ConfigHasBot(ctx context.Context, botID string) bool
	CreatePromotedBot(ctx context.Context, bot PromotedBot) error
	StartPromoted(ctx context.Context, botID string) error
	RetireChild(ctx context.Context, childID, why, intentID string) (retired bool, err error)
	ScheduleRetentionAfterDelete()
	PurgeBotDir(ctx context.Context, botID, host string)
}

type promoteIntentStore interface {
	IntentStore
	ClaimPromoteRecovery(ctx context.Context, id, boot string) (bool, error)
	RecordPromoteRecoveryFailure(ctx context.Context, id, boot, why string) (bool, error)
}

type PromoteDeps struct {
	Store   *db.CoreStore
	Intents promoteIntentStore
	World   PromoteWorld
	Locks   ports.BotLock
	Events  Events
	BootID  string
}

type PromoteRecovery struct {
	deps   PromoteDeps
	driver intentDriver
	tasks  *tasks
	delay  func(attempt int) time.Duration
	now    func() time.Time

	mu       sync.Mutex
	attempts map[string]*promoteAttempt

	beforeSeed func(childID string)
}

type promoteAttempt struct {
	active    bool
	waitUntil time.Time
}

type preserveRetry struct{ error }

type promoteWait string

func (w promoteWait) Error() string { return string(w) }

func NewPromoteRecovery(deps PromoteDeps) (*PromoteRecovery, error) {
	if deps.Store == nil || deps.Intents == nil || deps.World == nil || deps.Locks == nil || deps.Events == nil || deps.BootID == "" {
		return nil, ErrNotReady
	}
	driver := intentDriver{
		intents: deps.Intents, boot: deps.BootID, what: "promote", claim: deps.Intents.ClaimPromoteRecovery,
		recordFailure: func(ctx context.Context, id, why string) (bool, error) {
			return deps.Intents.RecordPromoteRecoveryFailure(ctx, id, deps.BootID, why)
		},
	}
	return &PromoteRecovery{deps: deps, driver: driver, tasks: newTasks(), delay: RecoveryRetryDelay, now: time.Now, attempts: make(map[string]*promoteAttempt)}, nil
}

func (r *PromoteRecovery) ready() bool { return r != nil && r.tasks != nil }

func (r *PromoteRecovery) Close() {
	if r.ready() {
		r.tasks.close()
	}
}

func (r *PromoteRecovery) RecoverHost(ctx context.Context, host string) {
	if host != localHost {
		return
	}
	if !r.ready() {
		slog.Warn("promote intent recovery is not ready; skipping", "host", host)
		return
	}
	open, err := r.deps.Intents.Open(ctx)
	if err != nil {
		slog.Warn("cannot list open promote intents yet", "error", err)
		return
	}
	for _, i := range open {
		if i.Kind != kindPromote {
			continue
		}
		if out := r.DriveOnce(ctx, i.ID); out.Retry() {
			slog.Warn("interrupted promote could not be completed yet; retrying in the background", "intent", i.ID, "child", i.SubjectID, "error", out.Why)
			id := i.ID
			r.tasks.spawn(func(ctx context.Context) { r.retryLoop(ctx, id) })
		}
	}
}

func (r *PromoteRecovery) retryLoop(ctx context.Context, id string) {
	for attempt := 0; ; attempt++ {
		if !sleepCtx(ctx, r.delay(attempt)) {
			return
		}
		if r.DriveOnce(ctx, id).Finished() {
			return
		}
	}
}

func (r *PromoteRecovery) SpawnRetry(id, why string) {
	if !r.ready() {
		return
	}
	slog.Warn("retrying promote recovery in the background", "intent", id, "error", why)
	r.tasks.spawn(func(ctx context.Context) { r.retryLoop(ctx, id) })
}

func (r *PromoteRecovery) DriveOnce(ctx context.Context, id string) Outcome {
	if !r.ready() {
		return Outcome{kind: outcomeRetry, Why: ErrNotReady.Error()}
	}
	r.mu.Lock()
	attempt := r.attempts[id]
	if attempt == nil {
		attempt = &promoteAttempt{}
		r.attempts[id] = attempt
	}
	if attempt.active {
		r.mu.Unlock()
		return Outcome{kind: outcomeInProgress}
	}
	attempt.active = true
	r.mu.Unlock()

	var continuedWait bool
	out := r.driver.drive(ctx, id, r.resume, func(ctx context.Context, id string, err error) Outcome {
		var pending preserveRetry
		if errors.As(err, &pending) {
			return Outcome{kind: outcomeRetry, Why: err.Error()}
		}
		var waiting promoteWait
		if errors.As(err, &waiting) {
			now := r.now()
			if attempt.waitUntil.IsZero() {
				attempt.waitUntil = now.Add(promoteWaitLimit)
			}
			if now.Before(attempt.waitUntil) {
				continuedWait = true
				return Outcome{kind: outcomeRetry, Why: waiting.Error()}
			}
			err = fmt.Errorf("promote recovery waited %s: %w", promoteWaitLimit, waiting)
		}
		return r.driver.failAttempt(ctx, id, err)
	})

	r.mu.Lock()
	attempt.active = false
	if !continuedWait {
		delete(r.attempts, id)
	}
	r.mu.Unlock()
	return out
}

func payloadString(p map[string]any, key string) (string, bool) {
	s, ok := p[key].(string)
	return s, ok
}

func payloadOptString(p map[string]any, key string) *string {
	if s, ok := p[key].(string); ok {
		return &s
	}
	return nil
}

func payloadU64(v any) (uint64, bool) {
	switch x := v.(type) {
	case json.Number:
		n, err := strconv.ParseUint(x.String(), 10, 64)
		return n, err == nil
	case float64:
		if x < 0 || x != float64(uint64(x)) {
			return 0, false
		}
		return uint64(x), true
	case int64:
		return uint64(x), x >= 0
	case uint64:
		return x, true
	}
	return 0, false
}

func parseFileIdentity(p map[string]any, key string) (*FileIdentity, error) {
	v, ok := p[key]
	if !ok || v == nil {
		return nil, nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("the promote intent has invalid %s: expected an object", key)
	}
	var out FileIdentity
	for _, f := range []struct {
		field string
		dst   *uint64
	}{{"dev", &out.Dev}, {"ino", &out.Ino}} {
		field, dst := f.field, f.dst
		raw, present := m[field]
		if !present {
			return nil, fmt.Errorf("the promote intent has invalid %s: missing field `%s`", key, field)
		}
		n, ok := payloadU64(raw)
		if !ok {
			return nil, fmt.Errorf("the promote intent has invalid %s: `%s` is not a u64", key, field)
		}
		*dst = n
	}
	return &out, nil
}

func (r *PromoteRecovery) seedSessionRun(ctx context.Context, childID, newID, sessionID, dest string) error {
	at := db.Now()
	if r.beforeSeed != nil {
		r.beforeSeed(childID)
	}
	return r.deps.Store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, sqlPromoteSeed, db.NewULID(), newID, sessionID, dest, at, at)
		return err
	})
}

func (r *PromoteRecovery) count(ctx context.Context, stmt, botID string) (int64, error) {
	var n int64
	err := r.deps.Store.Read(func(q db.CoreConn) error {
		var err error
		n, err = scanCount(ctx, q, stmt, botID)
		return err
	})
	return n, err
}

func (r *PromoteRecovery) preparePromoted(ctx context.Context, id string, p map[string]any, botID, source, dest, sessionID string, sourceIdentity, stagedIdentity *FileIdentity) (int64, error) {
	guard, ok := r.deps.Locks.TryLockBot(botID)
	if !ok {
		return 0, promoteWait("the promoted bot is locked; retry later")
	}
	defer guard.Unlock()
	var started int64
	err := r.deps.Store.Write(ctx, func(q db.CoreConn) error {
		active, err := db.ActiveRun(ctx, q, botID)
		if err != nil {
			return err
		}
		if active != nil && active.State == "starting" {
			if active.PaneID != nil && *active.PaneID != "" {
				return promoteWait("the promoted bot is still starting with a pane")
			}
			res, err := q.ExecContext(ctx, "UPDATE runs SET state='exited', ended_at=?, agent_status='unknown' WHERE id=? AND state='starting' AND (pane_id IS NULL OR pane_id='')", db.Now(), active.ID)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n != 1 {
				return errors.New("the promoted run changed while recovering")
			}
		}
		started, err = scanCount(ctx, q, sqlPromoteStarted, botID)
		return err
	})
	if err != nil {
		return 0, err
	}
	if started == 0 {
		if err := r.deps.World.FinalizeStagedTranscript(ctx, id, p, source, dest, sessionID, sourceIdentity, stagedIdentity); err != nil {
			return 0, fmt.Errorf("cannot finalize the promoted transcript: %v", err)
		}
	}
	return started, nil
}

func (r *PromoteRecovery) resume(ctx context.Context, intent Intent) error {
	childID := intent.SubjectID
	guard, err := r.deps.Locks.LockBot(ctx, childID)
	if err != nil {
		return fmt.Errorf("bot lock: %w", err)
	}
	defer guard.Unlock()
	current, err := r.deps.Intents.Get(ctx, intent.ID)
	if err != nil || current == nil || current.Status != "running" || current.OwnerBoot == nil || *current.OwnerBoot != r.deps.BootID {
		return err
	}
	intent = *current
	var top any
	_ = serdejson.UnmarshalString(intent.PayloadJSON, &top)
	p, _ := top.(map[string]any)
	newID, ok1 := payloadString(p, "new_id")
	name, ok2 := payloadString(p, "name")
	sessionID, ok3 := payloadString(p, "session_id")
	dest, ok4 := payloadString(p, "dest")
	projectID, ok5 := payloadString(p, "project_id")
	if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 {
		return errors.New("the promote intent payload is unreadable")
	}
	source, hasSource := payloadString(p, "source")
	if !hasSource {
		if err := r.deps.Store.Read(func(q db.CoreConn) error {
			rows, err := q.QueryContext(ctx, sqlPromoteSource, childID, sessionID)
			if err != nil {
				return err
			}
			defer rows.Close()
			if rows.Next() {
				if err := rows.Scan(db.StrictDests(&source)...); err != nil {
					return err
				}
				hasSource = true
			}
			return rows.Err()
		}); err != nil {
			return err
		}
	}
	if !hasSource {
		return errors.New("the promote intent has no recorded source transcript")
	}
	sourceIdentity, err := parseFileIdentity(p, "source_identity")
	if err != nil {
		return err
	}
	stagedIdentity, err := parseFileIdentity(p, "staged_identity")
	if err != nil {
		return err
	}
	model, effort := payloadOptString(p, "model"), payloadOptString(p, "effort")
	p["source"] = source
	var child, row *db.Bot
	var childActive *db.Run
	if err := r.deps.Store.Read(func(q db.CoreConn) error {
		var err error
		if err := intents.CheckPromoteNoteOwnerOn(ctx, q, childID, intent.ID); err != nil {
			return err
		}
		if child, err = db.Fetch[db.Bot](ctx, q, childID); err != nil {
			return err
		}
		if child != nil && child.DeletedAt == nil {
			childActive, err = db.ActiveRun(ctx, q, childID)
		}
		return err
	}); err != nil {
		if errors.Is(err, intents.ErrPromoteSuperseded) {
			return r.deps.Intents.Abandon(ctx, intent.ID, err.Error())
		}
		return fmt.Errorf("db: %w", err)
	}
	childLive := child != nil && child.DeletedAt == nil
	if childLive && childActive != nil || intent.Step != nil && (*intent.Step == "staging" || *intent.Step == "preserve") {
		p["child_id"] = childID
		why := whyChildNeverStopped
		if childActive == nil {
			why = "promote rolled back; staged copies preserved"
		}
		if err := r.deps.World.RollbackPromote(ctx, intent.ID, p, why); err != nil {
			return preserveRetry{err}
		}
		return nil
	}

	startedBefore, err := r.preparePromoted(ctx, intent.ID, p, newID, source, dest, sessionID, sourceIdentity, stagedIdentity)
	if err != nil {
		return err
	}

	inCfg := r.deps.World.ConfigHasBot(ctx, newID)
	if err := r.deps.Store.Read(func(q db.CoreConn) error {
		var err error
		row, err = db.Fetch[db.Bot](ctx, q, newID)
		return err
	}); err != nil {
		return fmt.Errorf("db: %w", err)
	}
	if !inCfg && row == nil {
		if child == nil {
			return errors.New("the child is gone and the target bot was never created")
		}
		if err := r.deps.World.CreatePromotedBot(ctx, PromotedBot{Child: *child, ProjectID: projectID, NewID: newID, Name: name, Model: model, Effort: effort}); err != nil {
			return fmt.Errorf("cannot create the promoted bot: %v", err)
		}
	}
	runs, err := r.count(ctx, sqlPromoteRuns, newID)
	if err != nil {
		return err
	}
	if runs == 0 {
		if err := r.seedSessionRun(ctx, childID, newID, sessionID, dest); err != nil {
			return fmt.Errorf("cannot seed the session: %v", err)
		}
	}
	if startedBefore == 0 {
		if err := r.deps.World.StartPromoted(ctx, newID); err != nil {
			return fmt.Errorf("cannot start the promoted bot: %s", ports.LcDebug(err))
		}
	}
	if childLive {
		retired, err := r.deps.World.RetireChild(ctx, childID, whyPromoteRecovered, intent.ID)
		if err != nil {
			return fmt.Errorf("cannot retire the child: %v", err)
		}
		if retired {
			r.deps.World.ScheduleRetentionAfterDelete()
		}
		r.deps.World.PurgeBotDir(ctx, childID, localHost)
	}
	emit(ctx, r.deps.Events, "bot_changed", map[string]any{"bot_id": childID})
	emit(ctx, r.deps.Events, "bot_changed", map[string]any{"bot_id": newID})
	emit(ctx, r.deps.Events, "project_changed", map[string]any{"project_id": projectID})
	return r.deps.Intents.Complete(ctx, intent.ID)
}
