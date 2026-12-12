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
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	RotationIntentTTLSecs int64 = 15 * 60
	MaxIntentAttempts     int64 = 5
	intentSchema          int64 = 1

	sqlRunsAfterSource = "SELECT COUNT(*) FROM runs WHERE bot_id = ? AND id != ? AND rowid > (SELECT rowid FROM runs WHERE id = ?)"
)

var recoveryDelays = [...]time.Duration{2 * time.Second, 5 * time.Second, 15 * time.Second, 30 * time.Second, 60 * time.Second}

func RecoveryRetryDelay(attempt int) time.Duration {
	if attempt < 0 {
		attempt = 0
	}
	if attempt >= len(recoveryDelays) {
		attempt = len(recoveryDelays) - 1
	}
	return recoveryDelays[attempt]
}

type Intent struct {
	ID          string
	Kind        string
	SubjectID   string
	Host        string
	PayloadJSON string
	Step        *string
	Status      string
	OwnerBoot   *string
	Attempts    int64
}

func (i Intent) String() string {
	return fmt.Sprintf("Intent{id_len=%d kind_len=%d subject_len=%d host_len=%d status_len=%d payload_len=%d}", len(i.ID), len(i.Kind), len(i.SubjectID), len(i.Host), len(i.Status), len(i.PayloadJSON))
}

func (i Intent) GoString() string { return i.String() }

func (i Intent) LogValue() slog.Value { return slog.StringValue(i.String()) }

type IntentStore interface {
	ExpireOverdue(ctx context.Context, now, boot string, knownHosts []string) ([]Intent, error)
	SweepFinished(ctx context.Context) error
	Open(ctx context.Context) ([]Intent, error)
	Claim(ctx context.Context, id, boot string) (bool, error)
	Get(ctx context.Context, id string) (*Intent, error)
	RecordFailure(ctx context.Context, id, why string) (bool, error)
	RecordFailureOnOwned(ctx context.Context, id, boot, why string) (bool, error)
	Abandon(ctx context.Context, id, why string) error
	Complete(ctx context.Context, id string) error
}

type RestartHold interface {
	RetainOpen(ids []string)
	ReleaseIntent(id string)
}

type RestartLifecycle interface {
	ResumeRestartLocked(ctx context.Context, botID string, opts ports.StartOpts, fromRun *string) error
	ResumeCredentialRotationLocked(ctx context.Context, botID string, opts ports.StartOpts, runID string) error
}

type HostNames interface {
	Names(ctx context.Context) []string
}

type IntentDeps struct {
	Store     *db.CoreStore
	Intents   IntentStore
	Hold      RestartHold
	Lifecycle RestartLifecycle
	Locks     ports.BotLock
	Hosts     HostNames
	BootID    string
}

type outcomeKind uint8

const (
	outcomeInvalid outcomeKind = iota
	outcomeFinished
	outcomeInProgress
	outcomeRetry
)

type Outcome struct {
	kind outcomeKind
	Why  string
}

func (o Outcome) Finished() bool   { return o.kind == outcomeFinished }
func (o Outcome) InProgress() bool { return o.kind == outcomeInProgress }
func (o Outcome) Retry() bool      { return o.kind == outcomeRetry }

func (o Outcome) String() string {
	switch o.kind {
	case outcomeFinished:
		return "Finished"
	case outcomeInProgress:
		return "InProgress"
	case outcomeRetry:
		return fmt.Sprintf("Retry(len=%d)", len(o.Why))
	case outcomeInvalid:
	}
	return "Invalid"
}

func (o Outcome) GoString() string { return o.String() }

func (o Outcome) LogValue() slog.Value { return slog.StringValue(o.String()) }

type IntentRecovery struct {
	deps  IntentDeps
	tasks *tasks
	delay func(attempt int) time.Duration

	mu      sync.Mutex
	driving map[string]struct{}
}

func NewIntentRecovery(deps IntentDeps) (*IntentRecovery, error) {
	if deps.Store == nil || deps.Intents == nil || deps.Hold == nil || deps.Lifecycle == nil || deps.Locks == nil || deps.Hosts == nil || deps.BootID == "" {
		return nil, ErrNotReady
	}
	return &IntentRecovery{deps: deps, tasks: newTasks(), delay: RecoveryRetryDelay, driving: map[string]struct{}{}}, nil
}

func (r *IntentRecovery) ready() bool { return r != nil && r.tasks != nil }

func (r *IntentRecovery) Close() {
	if r.ready() {
		r.tasks.close()
	}
}

func (r *IntentRecovery) sleep(ctx context.Context, attempt int) bool {
	t := time.NewTimer(r.delay(attempt))
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (r *IntentRecovery) RecoverHost(ctx context.Context, host string) {
	if !r.ready() {
		slog.Warn("restart intent recovery is not ready; skipping", "host", host)
		return
	}
	known := r.deps.Hosts.Names(ctx)
	expired, err := r.deps.Intents.ExpireOverdue(ctx, db.Now(), r.deps.BootID, known)
	if err != nil {
		slog.Warn("could not expire overdue intents", "error", err)
	}
	for _, i := range expired {
		slog.Error("intent expired before it could be completed; reported to AGM", "intent", i.ID, "kind", i.Kind, "subject", i.SubjectID)
	}
	if err := r.deps.Intents.SweepFinished(ctx); err != nil {
		slog.Warn("could not sweep finished intents", "error", err)
	}
	open, err := r.deps.Intents.Open(ctx)
	if err != nil {
		slog.Warn("cannot list open intents yet; will retry", "error", err, "host", host)
		r.tasks.spawn(func(ctx context.Context) {
			for attempt := 0; ; {
				if !r.sleep(ctx, attempt) {
					return
				}
				open, err := r.deps.Intents.Open(ctx)
				if err == nil {
					r.recoverOpen(ctx, host, open)
					return
				}
				attempt++
				slog.Warn("open intents are still unreadable; discovery remains scheduled", "error", err, "host", host, "attempt", attempt)
			}
		})
		return
	}
	r.recoverOpen(ctx, host, open)
}

func (r *IntentRecovery) recoverOpen(ctx context.Context, host string, open []Intent) {
	ids := make([]string, 0, len(open))
	for _, i := range open {
		ids = append(ids, i.ID)
	}
	r.deps.Hold.RetainOpen(ids)
	for _, i := range open {
		if i.Kind != "restart" || i.Host != host {
			continue
		}
		out := r.DriveOnce(ctx, i.ID)
		switch {
		case out.Finished():
			r.deps.Hold.ReleaseIntent(i.ID)
		case out.InProgress():
			slog.Debug("restart intent is already being recovered by this daemon boot", "intent", i.ID, "bot", i.SubjectID)
		default:
			slog.Warn("interrupted restart could not be completed yet; retrying in the background", "intent", i.ID, "bot", i.SubjectID, "error", out.Why)
			id := i.ID
			r.tasks.spawn(func(ctx context.Context) { r.retryLoop(ctx, id) })
		}
	}
}

func (r *IntentRecovery) retryLoop(ctx context.Context, id string) {
	var inProgress int64
	for attempt := 0; ; attempt++ {
		if !r.sleep(ctx, attempt) {
			return
		}
		out := r.DriveOnce(ctx, id)
		switch {
		case out.Finished():
			r.deps.Hold.ReleaseIntent(id)
			return
		case out.InProgress():
			inProgress++
			if inProgress > MaxIntentAttempts {
				slog.Error("restart intent has been in progress for too long; releasing its boot hold", "intent", id, "rounds", inProgress)
				r.deps.Hold.ReleaseIntent(id)
				return
			}
		default:
			inProgress = 0
		}
	}
}

func (r *IntentRecovery) RetryLater(id string) {
	if !r.ready() {
		return
	}
	r.tasks.spawn(func(ctx context.Context) { r.retryLoop(ctx, id) })
}

func (r *IntentRecovery) enter(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, busy := r.driving[id]; busy {
		return false
	}
	r.driving[id] = struct{}{}
	return true
}

func (r *IntentRecovery) leave(id string) {
	r.mu.Lock()
	delete(r.driving, id)
	r.mu.Unlock()
}

func (r *IntentRecovery) ownedBy(i *Intent, status string) bool {
	return i != nil && i.Status == status && i.OwnerBoot != nil && *i.OwnerBoot == r.deps.BootID
}

func (r *IntentRecovery) DriveOnce(ctx context.Context, id string) Outcome {
	if !r.ready() {
		return Outcome{kind: outcomeRetry, Why: ErrNotReady.Error()}
	}
	if !r.enter(id) {
		return Outcome{kind: outcomeInProgress}
	}
	defer r.leave(id)
	claimed, err := r.deps.Intents.Claim(ctx, id, r.deps.BootID)
	if err != nil {
		return Outcome{kind: outcomeRetry, Why: "cannot claim the intent: " + err.Error()}
	}
	var intent *Intent
	if claimed {
		intent, err = r.deps.Intents.Get(ctx, id)
		if err != nil {
			return r.failAttempt(ctx, id, "cannot read the intent: "+err.Error())
		}
		if intent == nil {
			return Outcome{kind: outcomeFinished}
		}
	} else {
		intent, err = r.deps.Intents.Get(ctx, id)
		switch {
		case err != nil:
			return Outcome{kind: outcomeRetry, Why: "cannot inspect an unclaimed intent: " + err.Error()}
		case r.ownedBy(intent, "running"):
			slog.Warn("restart intent was left running by an earlier attempt of this boot; resuming it", "intent", id)
		case r.ownedBy(intent, "pending"):
			return Outcome{kind: outcomeRetry, Why: "restart recovery on this boot just returned the intent for retry"}
		default:
			return Outcome{kind: outcomeFinished}
		}
	}
	if why, err := r.resume(ctx, *intent); err != nil {
		return r.failAttempt(ctx, id, why)
	}
	return Outcome{kind: outcomeFinished}
}

func (r *IntentRecovery) failAttempt(ctx context.Context, id, why string) Outcome {
	gaveUp, err := r.deps.Intents.RecordFailure(ctx, id, why)
	switch {
	case err == nil && gaveUp:
		slog.Error("interrupted restart could not be completed; gave up and told AGM", "intent", id, "error", why)
		return Outcome{kind: outcomeFinished}
	case err == nil:
		return Outcome{kind: outcomeRetry, Why: why}
	}
	if _, err2 := r.deps.Intents.RecordFailureOnOwned(ctx, id, r.deps.BootID, why); err2 != nil {
		return Outcome{kind: outcomeRetry, Why: fmt.Sprintf("%s（且記不下失敗：%v；補記也失敗：%v）", why, err, err2)}
	}
	return Outcome{kind: outcomeRetry, Why: fmt.Sprintf("%s（記失敗時出錯：%v，已補記為 pending）", why, err)}
}

type decodedPayload struct {
	opts               ports.StartOpts
	fromRun            *string
	credentialRotation bool
}

func decodePayload(raw string) (decodedPayload, error) {
	var top map[string]any
	if err := serdejson.UnmarshalString(raw, &top); err != nil || top == nil {
		return decodedPayload{}, errors.New("缺少 opts")
	}
	if v, ok := top["schema"]; ok {
		if n, isInt := jsonInt(v); !isInt || n != intentSchema {
			text, _ := serdejson.MarshalString(v)
			return decodedPayload{}, fmt.Errorf("未知的內容版本 %s（這顆 daemon 認得的是 %d）", text, intentSchema)
		}
	}
	rawOpts, ok := top["opts"]
	if !ok {
		return decodedPayload{}, errors.New("缺少 opts")
	}
	if _, isObject := rawOpts.(map[string]any); !isObject {
		return decodedPayload{}, errors.New("opts 解不開：不是物件")
	}
	optsJSON, err := serdejson.Marshal(rawOpts)
	if err != nil {
		return decodedPayload{}, fmt.Errorf("opts 解不開：%v", err)
	}
	var out decodedPayload
	if err := serdejson.UnmarshalWithOptions(optsJSON, &out.opts, serdejson.UnmarshalOptions{DefaultMissingFields: true}); err != nil {
		return decodedPayload{}, fmt.Errorf("opts 解不開：%v", err)
	}
	switch v := top["from_run_id"].(type) {
	case string:
		out.fromRun = &v
	case nil:
		if _, present := top["from_run_id"]; !present {
			return decodedPayload{}, errors.New("from_run_id 不是字串或 null")
		}
	default:
		return decodedPayload{}, errors.New("from_run_id 不是字串或 null")
	}
	if v, ok := top["credential_rotation"]; ok {
		b, isBool := v.(bool)
		if !isBool {
			return decodedPayload{}, errors.New("credential_rotation 不是布林值")
		}
		out.credentialRotation = b
	}
	return out, nil
}

func jsonInt(v any) (int64, bool) {
	switch x := v.(type) {
	case json.Number:
		n, err := strconv.ParseInt(x.String(), 10, 64)
		return n, err == nil
	case int64:
		return x, true
	case int:
		return int64(x), true
	}
	return 0, false
}

func (r *IntentRecovery) resume(ctx context.Context, claimed Intent) (string, error) {
	botID := claimed.SubjectID
	guard, err := r.deps.Locks.LockBot(ctx, botID)
	if err != nil {
		return "bot lock: " + err.Error(), err
	}
	defer guard.Unlock()
	fail := func(prefix string, err error) (string, error) { return prefix + err.Error(), err }
	cur, err := r.deps.Intents.Get(ctx, claimed.ID)
	if err != nil {
		return fail("db: ", err)
	}
	if !r.ownedBy(cur, "running") {
		return "", nil
	}
	p, err := decodePayload(cur.PayloadJSON)
	if err != nil {
		return "intent 內容解不開：" + err.Error(), err
	}
	var bot *db.Bot
	var run *db.Run
	if err := r.deps.Store.Read(func(q db.CoreConn) error {
		var err error
		if bot, err = db.Fetch[db.Bot](ctx, q, botID); err != nil {
			return err
		}
		if bot == nil || bot.DeletedAt != nil {
			return nil
		}
		run, err = db.ActiveRun(ctx, q, botID)
		return err
	}); err != nil {
		return fail("db: ", err)
	}
	finish := func(err error) (string, error) {
		if err != nil {
			return err.Error(), err
		}
		return "", nil
	}
	if bot == nil || bot.DeletedAt != nil {
		return finish(r.deps.Intents.Abandon(ctx, cur.ID, "bot is gone"))
	}
	sameRun := run != nil && p.fromRun != nil && run.ID == *p.fromRun
	switch {
	case run != nil && !sameRun:
		return finish(r.deps.Intents.Complete(ctx, cur.ID))
	case run != nil && p.credentialRotation && run.State != "stopping":
		if err := r.deps.Lifecycle.ResumeCredentialRotationLocked(ctx, botID, p.opts, run.ID); err != nil && !committedStart(err) {
			return lcDebug(err), err
		}
		return finish(r.deps.Intents.Complete(ctx, cur.ID))
	case run == nil && p.credentialRotation:
		return finish(r.deps.Intents.Complete(ctx, cur.ID))
	case run != nil && run.State != "stopping":
		return finish(r.deps.Intents.Abandon(ctx, cur.ID, "the stop never began"))
	}
	if p.fromRun != nil {
		var later int64
		if err := r.deps.Store.Read(func(q db.CoreConn) error {
			var err error
			later, err = scanCount(ctx, q, sqlRunsAfterSource, botID, *p.fromRun, *p.fromRun)
			return err
		}); err != nil {
			return fail("db: ", err)
		}
		if later > 0 {
			return finish(r.deps.Intents.Complete(ctx, cur.ID))
		}
	}
	if err := r.deps.Lifecycle.ResumeRestartLocked(ctx, botID, p.opts, p.fromRun); err != nil && !committedStart(err) {
		return lcDebug(err), err
	}
	return finish(r.deps.Intents.Complete(ctx, cur.ID))
}

func committedStart(err error) bool {
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcUncommitted {
		return false
	}
	_, hasStartError := lc.Body["start_error"]
	return !hasStartError
}

func lcDebug(err error) string {
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		return err.Error()
	}
	if lc.Message != "" {
		return fmt.Sprintf("%s(%q)", lc.Kind, lc.Message)
	}
	body, _ := serdejson.MarshalSortedString(lc.Body)
	return fmt.Sprintf("%s(%s)", lc.Kind, body)
}
