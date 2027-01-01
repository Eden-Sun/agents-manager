package expertcluster

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/pickrules"
	rq "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/quota"
)

const (
	SafetyFile      = "picker-safety-stop.json"
	safetyFirstStop = 30 * time.Minute
	safetyMaxStop   = 4 * time.Hour
	safetyMerge     = time.Minute
	safetyForget    = 24 * time.Hour
)

type safetyEntry struct {
	Failures int       `json:"failures"`
	At       time.Time `json:"at"`
	Turn     string    `json:"turn"`
}

type SafetyStore struct {
	mu    sync.Mutex
	path  string
	reads int
}

func NewSafetyStore(dataDir string) *SafetyStore {
	return &SafetyStore{path: filepath.Join(dataDir, SafetyFile)}
}

func safetyKey(key, pool string) string { return key + "|" + pool }

const loginPool = "login"

func botSafetyKey(botID string) string { return "bot:" + botID }

type safetyEntries map[string]safetyEntry

func (s *SafetyStore) load() safetyEntries {
	s.reads++
	out := safetyEntries{}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return out
	}
	if err := json.Unmarshal(raw, &out); err != nil || out == nil {
		slog.Warn("the safety stop file is unreadable; no stop applies", "path", s.path, "error", err)
		return safetyEntries{}
	}
	return out
}

func (s *SafetyStore) save(entries safetyEntries) error {
	raw, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), SafetyFile+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(raw)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.path)
}

func (s *SafetyStore) snapshot() safetyEntries {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.load()
}

func (entries safetyEntries) until(key, pool string) time.Time {
	e, ok := entries[safetyKey(key, pool)]
	if !ok || e.Failures <= 0 {
		return time.Time{}
	}
	stop := safetyFirstStop
	for i := 1; i < e.Failures && stop < safetyMaxStop; i++ {
		stop *= 2
	}
	return e.At.Add(min(stop, safetyMaxStop))
}

func (s *SafetyStore) Until(key, pool string) time.Time { return s.snapshot().until(key, pool) }

func (s *SafetyStore) Refused(key, pool string, at time.Time) {
	if at.Before(s.Until(key, pool)) {
		return
	}
	s.Note(key, pool, "refused:"+db.NewULID(), at, true)
}

func (s *SafetyStore) Note(key, pool, turn string, at time.Time, failed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries := s.load()
	k := safetyKey(key, pool)
	e, seen := entries[k]
	if seen && (e.Turn == turn || at.Before(e.At)) {
		return
	}
	if !failed && e.Failures == 0 {
		return
	}
	next := safetyEntry{At: at.UTC(), Turn: turn}
	if failed {
		next.Failures = 1
		if e.Failures > 0 {
			switch since := at.Sub(e.At); {
			case since < safetyMerge:
				return
			case since < safetyForget:
				next.Failures = e.Failures + 1
			}
		}
	}
	entries[k] = next
	if err := s.save(entries); err != nil {
		slog.Warn("the safety stop could not be stored", "path", s.path, "error", err)
	}
}

const sqlTurnOutcome = `SELECT t.status, t.delivery, COALESCE(t.completed_at,''), COALESCE(t.client_request_id,''), t.queue_class, c.bot_id, COALESCE(t.run_id,''),
  EXISTS(SELECT 1 FROM messages m WHERE m.turn_id=t.id AND m.role='assistant'),
  EXISTS(SELECT 1 FROM messages m LEFT JOIN runs r ON r.id=t.run_id WHERE m.turn_id=t.id AND m.role='system' AND (m.source='hook' OR m.content=r.turn_error))
  FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE t.id=?`

func (d *Deps) NoteTurn(ctx context.Context, turn string) {
	if d.Safety == nil || d.ready() != nil {
		return
	}
	var status, delivery, completed, crid, class, botID, runID string
	var answered, errored int64
	var bot *db.Bot
	var host string
	var run *db.Run
	err := d.read(func(q db.CoreConn) error {
		found, err := scanRow(ctx, q, sqlTurnOutcome, []any{turn}, &status, &delivery, &completed, &crid, &class, &botID, &runID, &answered, &errored)
		if err != nil || !found {
			return err
		}
		if bot, err = db.Fetch[db.Bot](ctx, q, botID); err != nil || bot == nil {
			return err
		}
		if runID != "" {
			if run, err = db.Fetch[db.Run](ctx, q, runID); err != nil {
				return err
			}
		}
		host, err = db.BotHost(ctx, q, botID)
		return err
	})
	if err != nil {
		slog.Warn("cannot read a finished turn for the safety stop", "turn", turn, "error", err)
		return
	}
	if bot == nil || run == nil || delivery != "ok" || class == "daemon" || db.IsKeepWarmCrid(crid) {
		return
	}
	failed := status == "failed" && answered == 0 && errored != 0
	succeeded := (status == "completed" || status == "completed_fallback") && answered != 0
	at, ok := qm.ParseUTC(completed)
	if !ok || (!failed && !succeeded) {
		return
	}
	if run.Host != nil && *run.Host != "" {
		host = *run.Host
	}
	key := qm.QuotaKey(host, qm.QuotaBaseForHost(d.Identities, host, bot.Kind, rq.IdentityForRun(*bot, run)))
	d.Safety.Note(key, pickrules.PoolFor(bot.Kind, deref(rq.ModelOfRun(*bot, run))), turn, at, failed)
	if succeeded {
		d.Safety.Note(botSafetyKey(bot.ID), loginPool, turn, at, false)
	}
}

func (d *Deps) NoteLoginScreen(ctx context.Context, bot db.Bot, run *db.Run) {
	if d.Safety != nil {
		d.Safety.Refused(botSafetyKey(bot.ID), loginPool, d.now())
	}
}

func (d *Deps) NoteRefusedStart(ctx context.Context, bot db.Bot, run *db.Run) {
	if d.Safety == nil || d.ready() != nil {
		return
	}
	var host string
	if err := d.read(func(q db.CoreConn) (err error) {
		host, err = db.BotHost(ctx, q, bot.ID)
		return err
	}); err != nil {
		slog.Warn("cannot read the host of a refused bot for the safety stop", "bot", bot.ID, "error", err)
		return
	}
	key := qm.QuotaKey(host, qm.QuotaBaseForHost(d.Identities, host, bot.Kind, rq.IdentityForRun(bot, run)))
	d.Safety.Refused(key, pickrules.PoolFor(bot.Kind, deref(rq.RunningModel(ctx, d.Store, bot))), d.now())
}
