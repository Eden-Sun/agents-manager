package deploywait

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deploynow"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/maint"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	LoopName               = "deploy-wait-ticker"
	StartupStep            = "deploy_wait startup"
	tickEvery              = 15 * time.Second
	phoneEvery             = 2 * time.Second
	phoneKickGapSecs int64 = 5
)

type Service struct {
	Store       *db.CoreStore
	FS          ports.LocalFS
	Emit        func(kind string, payload map[string]any)
	DataDir     string
	RunningSHA  string
	PhoneBlocks func() bool
	Kick        func(ctx context.Context) error

	mu        sync.Mutex
	cur       *Wait
	kickedFor string
}

type outgoing struct {
	kind announcement
	wait Wait
}

func (s *Service) path() string { return filepath.Join(s.DataDir, File) }

func (s *Service) save(ctx context.Context, w *Wait) {
	ctx = context.WithoutCancel(ctx)
	p := s.path()
	var err error
	if w == nil {
		if err = s.FS.Remove(ctx, p); errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
	} else {
		state := *w
		if state.Blockers == nil {
			state.Blockers = []Blocker{}
		}
		var raw []byte
		if raw, err = serdejson.Marshal(&state); err == nil {
			err = s.FS.WriteFileAtomic(ctx, p, raw, 0o600)
		}
	}
	if err != nil {
		slog.Warn("could not persist the deploy wait", "error", err, "file", p)
	}
}

func (s *Service) load(ctx context.Context) *Wait {
	p := s.path()
	raw, err := s.FS.ReadFile(ctx, p, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		slog.Error("deploy wait state unreadable; keeping it for inspection", "path", p, "error", err)
		return nil
	}
	var w Wait
	if err := decodeWait(raw, &w); err != nil {
		aside := filepath.Join(filepath.Dir(p), File+".corrupt-"+strings.ReplaceAll(db.Now(), ":", ""))
		if re := s.FS.Rename(ctx, p, aside); re != nil {
			slog.Error("deploy wait state is corrupt and could not be moved aside", "path", p, "error", err, "rename_error", re)
		} else {
			slog.Error("deploy wait state is corrupt; moved aside", "path", p, "aside", aside, "error", err)
		}
		return nil
	}
	if w.SwapAnnouncedAt == nil {
		w.SwapAnnouncedAt = map[string]string{}
	}
	return &w
}

func decodeWait(raw []byte, w *Wait) error {
	stored := struct {
		*Wait
		Blockers json.RawMessage `json:"blockers"`
	}{Wait: w}
	if err := serdejson.Unmarshal(raw, &stored); err != nil {
		return err
	}
	if bytes.Equal(stored.Blockers, []byte("null")) {
		w.Blockers = []Blocker{}
		return nil
	}
	return serdejson.Unmarshal(stored.Blockers, &w.Blockers)
}

type refusal struct {
	blockers    []Blocker
	escalatesAt *string
	escalated   bool
	callLive    bool
}

func lookup(v map[string]any, key string) (any, bool) {
	if x, ok := v[key]; ok {
		return x, true
	}
	inner, _ := v["detail"].(map[string]any)
	x, ok := inner[key]
	return x, ok
}

func objects(v map[string]any, key string) []map[string]any {
	list, _ := v[key].([]any)
	out := make([]map[string]any, 0, len(list))
	for _, item := range list {
		m, _ := item.(map[string]any)
		out = append(out, m)
	}
	return out
}

func strOf(v map[string]any, key string) *string {
	if s, ok := v[key].(string); ok {
		return &s
	}
	return nil
}

func nameOf(v map[string]any, key string) string {
	if s := strOf(v, key); s != nil {
		return *s
	}
	return unknownBlocker
}

func sameID(a, b *string) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

func blockersOf(err error) *refusal {
	var lc *ports.LcError
	if !errors.As(err, &lc) || lc.Kind != ports.LcConflict {
		return nil
	}
	raw, err := serdejson.Marshal(lc.Body)
	if err != nil {
		return nil
	}
	decoded, err := serdejson.DecodeAny(string(raw))
	if err != nil {
		return nil
	}
	v, _ := decoded.(map[string]any)
	found, ok := lookup(v, "safety")
	if !ok {
		return nil
	}
	safety, _ := found.(map[string]any)
	out := &refusal{blockers: []Blocker{}}
	out.escalated, _ = safety["escalated"].(bool)
	if phone, _ := safety["phone_blocks"].(bool); phone {
		out.blockers = append(out.blockers, Blocker{Name: phoneBlockerName, Why: whyPhone})
	}
	for _, why := range []string{whyWorking, whyDelivering, whyUnreadable} {
		if why == whyWorking && out.escalated {
			continue
		}
		for _, b := range objects(safety, why) {
			id := strOf(b, "bot_id")
			if !slices.ContainsFunc(out.blockers, func(x Blocker) bool { return sameID(x.BotID, id) && x.Why == why }) {
				out.blockers = append(out.blockers, Blocker{BotID: id, Name: nameOf(b, "name"), Why: why})
			}
		}
	}
	mayInterrupt, _ := safety["call_interrupt_allowed"].(bool)
	for _, b := range objects(safety, "calls") {
		out.callLive = true
		if !mayInterrupt {
			out.blockers = append(out.blockers, Blocker{BotID: strOf(b, "bot_id"), Name: nameOf(b, "name"), Why: whyCall})
		}
	}
	for _, l := range objects(safety, "held_leases") {
		if own, _ := l["own"].(bool); !own {
			out.blockers = append(out.blockers, Blocker{Name: nameOf(l, "owner"), Why: whyLease})
		}
	}
	if eta, ok := lookup(v, "escalates_at"); ok {
		if at, ok := eta.(string); ok {
			out.escalatesAt = &at
		}
	}
	return out
}

func blockerKeys(list []Blocker) []string {
	keys := make([]string, len(list))
	for i, b := range list {
		id := "None"
		if b.BotID != nil {
			id = fmt.Sprintf("Some(%q)", *b.BotID)
		}
		keys[i] = b.Why + "|" + id + "|" + b.Name
	}
	slices.Sort(keys)
	return keys
}

func (s *Service) Observe(ctx context.Context, owner, approvalID, commit string, autoEscalated bool, refused error) {
	var since string
	if a, err := store.ApprovalByID(ctx, s.Store, approvalID); err == nil && a != nil {
		since, _ = a.WaitingSince()
	}
	now := db.Now()
	if since == "" {
		since = now
	}
	out, quiet := s.observe(ctx, owner, approvalID, commit, since, now, autoEscalated, refused)
	if quiet != nil {
		s.Emit(eventKind, map[string]any{"wait": viewOf(quiet, now), "first": false})
	}
	for _, o := range out {
		s.announce(ctx, o.kind, &o.wait, now)
	}
}

func (s *Service) observe(ctx context.Context, owner, approvalID, commit, since, now string, autoEscalated bool, refused error) (out []outgoing, quiet *Wait) {
	s.mu.Lock()
	defer s.mu.Unlock()
	continuing := s.cur != nil && s.cur.Owner == owner && (s.cur.Phase == PhaseWaiting || s.cur.Phase == PhaseSwapping) &&
		maint.WaitedSecs(s.cur.LastAttemptAt, now) < StaleSecs
	if !continuing {
		var carried []PendingEvent
		if old := s.cur; old != nil {
			carried = carryPending(old)
			if old.Phase == PhaseWaiting && old.NotifiedAt != nil {
				old.Phase = PhaseAbandoned
				old.EndedAt = &now
				old.Rev++
				out = append(out, outgoing{announceAbandoned, *old})
			}
		}
		s.cur = &Wait{
			ID: db.NewULID(), Owner: owner, ApprovalID: approvalID, Commit: commit, Since: since, LastAttemptAt: now,
			Blockers: []Blocker{}, PendingEvents: carried, Phase: PhaseWaiting, SwapAnnouncedAt: map[string]string{},
		}
	}
	w := s.cur
	if store.CmpTS(since, w.Since) < 0 {
		w.Since = since
	}
	w.ApprovalID = approvalID
	w.Commit = commit
	w.LastAttemptAt = now
	var transition announcement
	var emitWS bool
	if refused == nil {
		transition, emitWS = w.granted(commit, now, autoEscalated)
	} else {
		phoneWas := w.phoneBlocks()
		transition, emitWS = w.refused(refused)
		if phoneWas || w.phoneBlocks() {
			w.PhoneUntil = &now
		}
	}
	if a := evaluate(w, transition, now); a != announceNone {
		out = append(out, outgoing{a, w.clone()})
	}
	if len(out) == 0 && emitWS && w.visible() {
		c := w.clone()
		quiet = &c
	}
	s.save(ctx, w)
	return out, quiet
}

func (w *Wait) granted(commit, now string, autoEscalated bool) (announcement, bool) {
	entering := w.Phase != PhaseSwapping
	w.Phase = PhaseSwapping
	w.Blockers = []Blocker{}
	if autoEscalated && !w.UserEscalated {
		w.AutoEscalated = true
	}
	if !entering || w.NotifiedAt == nil {
		return announceNone, entering
	}
	maps.DeleteFunc(w.SwapAnnouncedAt, func(_, at string) bool { return maint.WaitedSecs(at, now) >= SwapCycleThrottleSecs })
	if _, recent := w.SwapAnnouncedAt[commit]; recent {
		return announceNone, true
	}
	w.SwapAnnouncedAt[commit] = now
	return announceSwapping, false
}

func (w *Wait) refused(err error) (announcement, bool) {
	emitWS := false
	if w.Phase == PhaseSwapping {
		w.Phase = PhaseWaiting
		emitWS = true
	}
	r := blockersOf(err)
	if r == nil {
		return announceNone, emitWS
	}
	changed := !slices.Equal(blockerKeys(r.blockers), blockerKeys(w.Blockers))
	autoNow := w.Phase == PhaseWaiting && !w.UserEscalated && !w.AutoEscalated && r.escalated
	w.Blockers = r.blockers
	w.InterruptCall = w.InterruptCall && r.callLive
	switch {
	case r.escalated:
		w.EscalatesAt = nil
	case r.escalatesAt != nil:
		w.EscalatesAt = r.escalatesAt
	}
	if autoNow {
		w.AutoEscalated = true
		return announceAutoEscalated, emitWS || changed
	}
	return announceNone, emitWS || changed
}

func (s *Service) Tick(ctx context.Context) { s.tickAt(ctx, db.Now()) }

func (s *Service) tickAt(ctx context.Context, now string) {
	s.flush(ctx)
	if o := s.advance(ctx, now); o != nil {
		s.announce(ctx, o.kind, &o.wait, now)
	}
}

func (s *Service) advance(ctx context.Context, now string) *outgoing {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.cur
	if w == nil {
		return nil
	}
	stale := maint.WaitedSecs(w.LastAttemptAt, now) >= StaleSecs
	switch w.Phase {
	case PhaseWaiting, PhaseSwapping:
		if stale {
			var o *outgoing
			w.Phase = PhaseAbandoned
			w.EndedAt = &now
			if w.NotifiedAt != nil {
				w.Rev++
				o = &outgoing{announceAbandoned, w.clone()}
			} else if w.visible() {
				o = &outgoing{announceQuiet, w.clone()}
			}
			s.save(ctx, w)
			return o
		}
		if w.Phase == PhaseWaiting && w.NotifiedAt == nil {
			if a := evaluate(w, announceNone, now); a != announceNone {
				o := &outgoing{a, w.clone()}
				s.save(ctx, w)
				return o
			}
		}
	case PhaseDone, PhaseAbandoned:
		settled := w.PendingFirst == nil && len(w.PendingEvents) == 0
		if settled && (w.EndedAt == nil || maint.WaitedSecs(*w.EndedAt, now) >= keepEndedSecs) {
			s.cur = nil
			s.save(ctx, nil)
		}
	}
	return nil
}

func (s *Service) Startup(ctx context.Context) error {
	w := s.load(ctx)
	if w == nil {
		return nil
	}
	now := db.Now()
	var o *outgoing
	if w.Phase == PhaseSwapping {
		kind := announceAbandoned
		w.Phase = PhaseAbandoned
		if s.RunningSHA != "" && (strings.HasPrefix(w.Commit, s.RunningSHA) || strings.HasPrefix(s.RunningSHA, w.Commit)) {
			kind = announceDone
			w.Phase = PhaseDone
		}
		w.EndedAt = &now
		if w.NotifiedAt != nil {
			w.Rev++
			o = &outgoing{kind, w.clone()}
		}
	}
	s.mu.Lock()
	s.save(ctx, w)
	s.cur = w
	s.mu.Unlock()
	if o != nil {
		s.announce(ctx, o.kind, &o.wait, db.Now())
	}
	return nil
}

func (s *Service) View() any {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cur == nil || !s.cur.visible() {
		return nil
	}
	return viewOf(s.cur, db.Now())
}

func (s *Service) announce(ctx context.Context, kind announcement, w *Wait, now string) {
	v := viewOf(w, now)
	if kind == announceQuiet {
		s.Emit(eventKind, map[string]any{"wait": v, "first": false})
		return
	}
	text := Summary(w, now)
	first := kind == announceFirst
	wake := first && !ClearsItself(w)
	slog.Info(text, "id", w.ID, "rev", w.Rev, "phase", w.Phase, "first", first, "wake", wake)
	s.Emit(eventKind, map[string]any{"wait": v, "first": first})
	if !first {
		s.enqueue(ctx, PendingEvent{Key: noticeKey(w.ID, w.Rev), Payload: map[string]any{"deploy_wait": v, "text": text, "wake": wake}})
	}
	s.flush(ctx)
}

func (s *Service) enqueue(ctx context.Context, ev PendingEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.cur
	if w == nil {
		slog.Error("deploy wait state is gone; the notice cannot be queued", "event_key", ev.Key)
		return
	}
	if !slices.ContainsFunc(w.PendingEvents, func(p PendingEvent) bool { return p.Key == ev.Key }) {
		w.PendingEvents = append(w.PendingEvents, ev)
	}
	s.save(ctx, w)
}

func (s *Service) nextNotice() (ev PendingEvent, first *PendingFirst, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.cur
	switch {
	case w == nil:
		return ev, nil, false
	case w.PendingFirst != nil:
		return PendingEvent{Key: noticeKey(w.ID, w.PendingFirst.Rev), Payload: w.PendingFirst.Payload}, w.PendingFirst, true
	case len(w.PendingEvents) > 0:
		return w.PendingEvents[0], nil, true
	}
	return ev, nil, false
}

func (s *Service) settleNotice(ctx context.Context, key string, first *PendingFirst) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.cur
	if w == nil {
		return false
	}
	switch {
	case first == nil:
		w.PendingEvents = slices.DeleteFunc(slices.Clone(w.PendingEvents), func(p PendingEvent) bool { return p.Key == key })
	case w.PendingFirst == first:
		w.PendingFirst = nil
	}
	s.save(ctx, w)
	return true
}

func (s *Service) flush(ctx context.Context) {
	for {
		ev, first, ok := s.nextNotice()
		if !ok {
			return
		}
		if _, _, err := supervisorinbox.PushInbox(ctx, s.Store, ev.Key, inboxKind, nil, nil, nil, ev.Payload); err != nil {
			slog.Warn("could not tell AGM about the deploy wait; will retry", "error", err, "event_key", ev.Key)
			return
		}
		if !s.settleNotice(ctx, ev.Key, first) {
			return
		}
	}
}

func (s *Service) UserEscalatedFor(a store.Approval) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.cur
	return w != nil && w.UserEscalated && (w.Phase == PhaseWaiting || w.Phase == PhaseSwapping) &&
		w.Owner == a.Requester && a.DecidedBy != nil && *a.DecidedBy == deploynow.DaemonSwapActor
}

func (s *Service) UserInterruptCallFor(a store.Approval) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.cur
	return w != nil && w.UserEscalated && w.InterruptCall && (w.Phase == PhaseWaiting || w.Phase == PhaseSwapping) &&
		w.Owner == a.Requester && a.DecidedBy != nil && *a.DecidedBy == deploynow.DaemonSwapActor
}

func (s *Service) act(ctx context.Context, id string, f func(*Wait)) (map[string]any, error) {
	w, announced, err := s.apply(ctx, id, f)
	if err != nil {
		return nil, err
	}
	if announced {
		s.announce(ctx, announceUserAction, &w, db.Now())
	} else {
		s.Emit(eventKind, map[string]any{"wait": viewOf(&w, db.Now()), "first": false})
	}
	return viewOf(&w, db.Now()), nil
}

func (s *Service) apply(ctx context.Context, id string, f func(*Wait)) (Wait, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.cur
	if w == nil || w.ID != id {
		return Wait{}, false, &ports.LcError{Kind: ports.LcNotFound, Message: "deploy_wait"}
	}
	if w.Phase != PhaseWaiting {
		return Wait{}, false, ports.NewLcConflict("deploy_not_waiting", map[string]any{"phase": w.Phase})
	}
	f(w)
	announced := w.NotifiedAt != nil
	if announced {
		w.Rev++
	}
	s.save(ctx, w)
	return w.clone(), announced, nil
}

func (s *Service) Escalate(ctx context.Context, id string, interruptCall bool) (map[string]any, error) {
	return s.act(ctx, id, func(w *Wait) {
		w.UserEscalated = true
		w.InterruptCall = w.InterruptCall || interruptCall
		w.EscalatesAt = nil
	})
}

func (s *Service) Dismiss(ctx context.Context, id string) (map[string]any, error) {
	return s.act(ctx, id, func(w *Wait) { w.Dismissed = true })
}

func (s *Service) resumeAfterPhone(ctx context.Context, now string) {
	if !s.claimPhoneKick(now) {
		return
	}
	slog.Info("the phone is no longer in use; starting the waiting deploy")
	if err := s.Kick(ctx); err != nil {
		slog.Warn("the phone is free, but kicking the update job failed; the next scheduled round picks it up", "error", err)
	}
}

func (s *Service) claimPhoneKick(now string) bool {
	if s.PhoneBlocks == nil || s.Kick == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.cur
	if w == nil || w.Phase != PhaseWaiting || w.UserEscalated || !w.phoneBlocks() || s.kickedFor == w.LastAttemptAt ||
		maint.WaitedSecs(w.LastAttemptAt, now) < phoneKickGapSecs || s.PhoneBlocks() {
		return false
	}
	s.kickedFor = w.LastAttemptAt
	return true
}

func (s *Service) RunTicker(ctx context.Context) {
	every := time.NewTicker(tickEvery)
	defer every.Stop()
	phone := time.NewTicker(phoneEvery)
	defer phone.Stop()
	s.Tick(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-every.C:
			s.Tick(ctx)
		case <-phone.C:
			s.resumeAfterPhone(ctx, db.Now())
		}
	}
}
