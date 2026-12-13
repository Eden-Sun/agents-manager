package quota

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/runaux"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	kickKind           = "agy"
	kickDefaultAccount = "@default"
	kickProbeLockTail  = "#agy"
)

type ProbeFail struct {
	Auth    bool
	Reason  string
	Message string
}

func (p ProbeFail) Error() string {
	if p.Auth {
		return "agy 未登入"
	}
	return p.Message
}

type KickTools interface {
	CachedPath(ctx context.Context, host, kind string) (string, bool)
	Identities(ctx context.Context, host string) []qm.IdentityCfg
	LoggedOut(host, identity string) bool
}

type KickProbes interface {
	IdentityProbe(ctx context.Context, host string, fence ports.HostFence, exe, home string, idn qm.IdentityCfg) ([]KeyedQuota, error)
	LocalKick(ctx context.Context, exe string, env map[string]string, model *string) error
	PaneKick(ctx context.Context, host string, fence ports.HostFence, exe string, env map[string]string, model *string) error
}

type KickQuotas interface {
	Get(key string) (qm.Quota, bool)
	SetFenced(host, base string, q qm.Quota, fence *qm.Fence) error
}

type KickNotifier interface {
	Emit(ctx context.Context, data map[string]any)
	Push(ctx context.Context, title, body, tag string)
	FlushQueued(botID string)
}

type ModelSnapshots interface {
	Get(key string) (map[string]any, bool)
}

type ProbeLocks interface {
	Lock(key string) (unlock func())
}

type KickDone struct {
	Mode string
	Next *Mark
}

type KickStore interface {
	Read(fn func(db.CoreConn) error) error
	Write(ctx context.Context, fn func(db.CoreConn) error) error
}

type AgyKickstart struct {
	DB     KickStore
	Fences HostFences
	Tools  KickTools
	Probes KickProbes
	Quotas KickQuotas
	Notify KickNotifier
	Models ModelSnapshots
	Locks  ProbeLocks
	Ids    qm.Identities
	Clock  ports.Clock

	mu    sync.Mutex
	armed map[string]Mark
}

func (k *AgyKickstart) armedGet(key string) (Mark, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	m, ok := k.armed[key]
	return m, ok
}

func (k *AgyKickstart) armedSet(key string, m Mark) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.armed == nil {
		k.armed = map[string]Mark{}
	}
	k.armed[key] = m
}

func (k *AgyKickstart) armedRemove(key string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.armed, key)
}

type kickPrefs struct {
	kindOff bool
	off     map[string]bool
	kickOff map[string]bool
}

func (k *AgyKickstart) loadPrefs(ctx context.Context, host string) (kickPrefs, error) {
	p := kickPrefs{off: map[string]bool{}, kickOff: map[string]bool{}}
	err := k.DB.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, `SELECT disabled FROM kind_prefs WHERE host = ? AND kind = ?`, host, kickKind)
		if err != nil {
			return err
		}
		if rows.Next() {
			var disabled int64
			if err := rows.Scan(db.StrictDests(&disabled)...); err != nil {
				rows.Close()
				return err
			}
			p.kindOff = disabled != 0
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if err := scanIdentities(ctx, q, p.off, `SELECT identity FROM identity_prefs WHERE host = ? AND kind = ? AND disabled = 1`, host, kickKind); err != nil {
			return err
		}
		return scanIdentities(ctx, q, p.kickOff, `SELECT identity FROM identity_prefs WHERE host = ? AND kind = 'agy' AND agy_kickstart_disabled = 1`, host)
	})
	return p, err
}

func scanIdentities(ctx context.Context, q db.CoreConn, into map[string]bool, stmt string, args ...any) error {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(db.StrictDests(&name)...); err != nil {
			return err
		}
		into[name] = true
	}
	return rows.Err()
}

func (k *AgyKickstart) loadRow(ctx context.Context, key, resetsAt string) (*KickRow, error) {
	var row *KickRow
	err := k.DB.Read(func(q db.CoreConn) error {
		r, err := LoadKickRow(ctx, q, key, resetsAt)
		row = r
		return err
	})
	return row, err
}

func (k *AgyKickstart) claim(ctx context.Context, key, resetsAt string, prev int64) (bool, error) {
	var ok bool
	err := k.DB.Write(ctx, func(q db.CoreConn) error {
		v, err := ClaimKickstart(ctx, q, key, resetsAt, prev, k.Clock.Now())
		ok = v
		return err
	})
	return ok, err
}

func (k *AgyKickstart) settle(ctx context.Context, key, resetsAt, state string, errMsg *string) error {
	return k.DB.Write(ctx, func(q db.CoreConn) error {
		return SettleKickstart(ctx, q, key, resetsAt, state, errMsg, k.Clock.Now())
	})
}

func (k *AgyKickstart) prune(ctx context.Context) error {
	return k.DB.Write(ctx, func(q db.CoreConn) error {
		return PruneKickstarts(ctx, q, k.Clock.Now())
	})
}

func (k *AgyKickstart) Tick(ctx context.Context, hostList []string) {
	if err := k.prune(ctx); err != nil {
		slog.Warn("agy kickstart: pruning old rows failed", "error", err)
	}
	for _, host := range hostList {
		k.TickHost(ctx, host)
	}
}

func (k *AgyKickstart) TickHost(ctx context.Context, host string) {
	fence, err := k.Fences.Fence(ctx, host)
	if err != nil || fence == nil {
		return
	}
	prefs, err := k.loadPrefs(ctx, host)
	if err != nil {
		slog.Warn("agy kickstart: reading the identity prefs failed; skipping this host", "host", host, "error", err)
		return
	}
	if prefs.kindOff {
		return
	}
	exe, ok := k.Tools.CachedPath(ctx, host, kickKind)
	if !ok {
		return
	}
	home, err := k.Fences.Home(ctx, *fence)
	if err != nil {
		return
	}
	for _, idn := range k.Tools.Identities(ctx, host) {
		if idn.Kind != kickKind {
			continue
		}
		if cur, err := k.Fences.IsCurrent(ctx, *fence); err != nil || !cur {
			return
		}
		shares := qm.IdentitySharesDefault(kickKind, idn.Env)
		name := idn.Name
		base := qm.QuotaBaseDefaultAware(kickKind, &name, shares)
		key := qm.QuotaKey(host, base)
		if k.Tools.LoggedOut(host, idn.Name) {
			k.armedRemove(key)
			continue
		}
		enabled := !prefs.off[name] && !(shares && prefs.off[kickDefaultAccount]) && !prefs.kickOff[name]

		var reading *Mark
		if q, ok := k.Quotas.Get(key); ok {
			if m, ok := MarkOf(q.SevenDay); ok {
				reading = &m
			}
		}
		var armed *Mark
		if m, ok := k.armedGet(key); ok {
			armed = &m
		}
		candidate := armed
		if candidate == nil {
			candidate = reading
		}
		var row *KickRow
		if candidate != nil {
			r, err := k.loadRow(ctx, key, candidate.Raw)
			if err != nil {
				slog.Warn("agy kickstart: reading the row failed; skipping this round", "host", host, "identity", idn.Name, "error", err)
				continue
			}
			row = r
		}
		step := StepKickstart(enabled, reading, armed, k.Clock.Now(), row)
		switch step.Kind {
		case StepIdle:
		case StepArm:
			k.armedSet(key, step.Mark)
		case StepAttempt:
			k.runOne(ctx, host, *fence, exe, home, idn, base, key, step.Mark, step.Attempt)
		}
	}
}

func (k *AgyKickstart) runOne(ctx context.Context, host string, fence ports.HostFence, exe, home string, idn qm.IdentityCfg, base, key string, old Mark, attempt int64) {
	claimed, err := k.claim(ctx, key, old.Raw, attempt-1)
	if err != nil {
		slog.Warn("agy kickstart: claiming the reset point failed", "host", host, "identity", idn.Name, "error", err)
		return
	}
	if !claimed {
		return
	}
	done, err := k.attemptOnce(ctx, host, fence, exe, home, idn, base, old)
	if err == nil {
		if err := k.settle(ctx, key, old.Raw, "done", nil); err != nil {
			slog.Warn("agy kickstart: marking the reset point done failed", "error", err)
		}
		k.armedRemove(key)
		k.announceDone(ctx, host, idn.Name, key, old, done)
		return
	}
	var miss Miss
	if !errors.As(err, &miss) {
		miss = Miss{Kind: MissFailed, Message: err.Error()}
	}
	auth, message := miss.Describe()
	failed := auth || attempt >= KickMaxTry
	state := "pending"
	if failed {
		state = "failed"
	}
	slog.Warn("agy 7d kickstart attempt failed", "host", host, "identity", idn.Name, "attempt", attempt, "failed", failed, "reason", message)
	if err := k.settle(ctx, key, old.Raw, state, &message); err != nil {
		slog.Warn("agy kickstart: recording the failed attempt failed", "error", err)
	}
	if failed {
		k.announceFailed(ctx, host, idn.Name, key, old, message)
	}
}

func missOf(err error) error {
	var pf ProbeFail
	if errors.As(err, &pf) {
		if pf.Auth {
			return Miss{Kind: MissAuth}
		}
		return Miss{Kind: MissFailed, Message: pf.Message}
	}
	return Miss{Kind: MissFailed, Message: err.Error()}
}

func (k *AgyKickstart) attemptOnce(ctx context.Context, host string, fence ports.HostFence, exe, home string, idn qm.IdentityCfg, base string, old Mark) (KickDone, error) {
	unlock := k.Locks.Lock(host + kickProbeLockTail)
	defer unlock()
	rows, err := k.Probes.IdentityProbe(ctx, host, fence, exe, home, idn)
	if err != nil {
		return KickDone{}, missOf(err)
	}
	if err := k.storeReading(host, fence, base, rows); err != nil {
		return KickDone{}, err
	}
	fresh, ok := FirstMark(rows)
	if !ok || !ConfirmedReset(old, &fresh) {
		return KickDone{}, Miss{Kind: MissNotReset}
	}
	holds := k.heldBots(ctx, host, base)
	if AfterConfirm(len(holds)) == "released" {
		for _, bot := range holds {
			k.Notify.FlushQueued(bot)
		}
		return KickDone{Mode: "released", Next: &fresh}, nil
	}
	shares := qm.IdentitySharesDefault(kickKind, idn.Env)
	model := k.pickModel(host, idn.Name, shares)
	env := identityEnv(idn, home)
	var kickErr error
	if fence.HostID == hosts.LocalHost {
		kickErr = k.Probes.LocalKick(ctx, exe, env, model)
	} else {
		kickErr = k.Probes.PaneKick(ctx, host, fence, exe, env, model)
	}
	if kickErr != nil {
		return KickDone{}, missOf(kickErr)
	}
	var next *Mark
	if rows2, err := k.Probes.IdentityProbe(ctx, host, fence, exe, home, idn); err == nil {
		_ = k.storeReading(host, fence, base, rows2)
		if m, ok := FirstMark(rows2); ok {
			next = &m
		}
	}
	return KickDone{Mode: "kicked", Next: next}, nil
}

func (k *AgyKickstart) storeReading(host string, fence ports.HostFence, base string, rows []KeyedQuota) error {
	if len(rows) == 0 {
		return nil
	}
	if err := k.Quotas.SetFenced(host, base, rows[0].Quota, &qm.Fence{Host: fence.HostID, Generation: fence.Generation}); err != nil {
		return Miss{Kind: MissFailed, Message: err.Error()}
	}
	return nil
}

func (k *AgyKickstart) heldBots(ctx context.Context, host, base string) []string {
	type held struct{ botID, raw string }
	var rows []held
	err := k.DB.Read(func(q db.CoreConn) error {
		r, err := q.QueryContext(ctx, `SELECT c.bot_id, t.quota_hold FROM turns t JOIN conversations c ON c.id = t.conversation_id WHERE t.status = 'queued' AND t.quota_hold IS NOT NULL`)
		if err != nil {
			return err
		}
		defer r.Close()
		for r.Next() {
			var h held
			if err := r.Scan(db.StrictDests(&h.botID, &h.raw)...); err != nil {
				return err
			}
			rows = append(rows, h)
		}
		return r.Err()
	})
	if err != nil {
		slog.Warn("agy kickstart: reading the held prompts failed", "host", host, "error", err)
		return nil
	}
	var out []string
	for _, h := range rows {
		var bot *db.Bot
		var botHost string
		var identity *string
		err := k.DB.Read(func(q db.CoreConn) error {
			b, err := db.Fetch[db.Bot](ctx, q, h.botID)
			if err != nil || b == nil {
				return err
			}
			bot = b
			botHost, err = db.BotHost(ctx, q, b.ID)
			return err
		})
		if err != nil || bot == nil || bot.Kind != kickKind || botHost != host {
			continue
		}
		var raw map[string]any
		if json.Unmarshal([]byte(h.raw), &raw) == nil {
			if s, ok := raw["identity"].(string); ok {
				identity = &s
			}
		}
		if qm.QuotaBaseForHost(k.Ids, host, kickKind, identity) == base {
			out = append(out, bot.ID)
		}
	}
	return out
}

func (k *AgyKickstart) pickModel(host, identity string, sharesDefault bool) *string {
	id := identity
	snap, ok := k.Models.Get(runaux.CacheKey(host, kickKind, &id))
	if !ok && sharesDefault {
		snap, ok = k.Models.Get(runaux.CacheKey(host, kickKind, nil))
	}
	if !ok {
		return nil
	}
	m, ok := LightestFlash(snap)
	if !ok {
		return nil
	}
	return &m
}

func identityEnv(idn qm.IdentityCfg, home string) map[string]string {
	out := map[string]string{}
	for k, v := range idn.Env {
		if tools.ValidEnvName(k) {
			out[k] = config.ExpandHome(v, home)
		}
	}
	return out
}

func (k *AgyKickstart) announceDone(ctx context.Context, host, identity, key string, old Mark, done KickDone) {
	var nextReset any
	action := "已自動開始使用"
	if done.Mode == "released" {
		action = "已叫醒排隊中的工作"
	}
	when := ""
	if done.Next != nil {
		nextReset = done.Next.Raw
		when = fmt.Sprintf("（下次重置 %s）", KickTaipei(done.Next.At))
	}
	k.Notify.Emit(ctx, map[string]any{"host": host, "identity": identity, "quota_key": key, "mode": done.Mode, "next_reset": nextReset})
	body := fmt.Sprintf("AGY（%s@%s）7d 額度已重置，%s%s", identity, KickPlace(host), action, when)
	k.Notify.Push(ctx, "AGY 7d 額度已重置", body, KickPushTag(key, old))
}

func (k *AgyKickstart) announceFailed(ctx context.Context, host, identity, key string, old Mark, message string) {
	k.Notify.Emit(ctx, map[string]any{"host": host, "identity": identity, "quota_key": key, "mode": "failed", "error": message})
	body := fmt.Sprintf("AGY（%s@%s）7d 額度已重置，自動開窗失敗：%s", identity, KickPlace(host), message)
	k.Notify.Push(ctx, "AGY 7d 額度開窗失敗", body, KickPushTag(key, old))
}
