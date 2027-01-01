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
)

const (
	SafetyFile      = "picker-safety-stop.json"
	safetyFirstStop = 30 * time.Minute
	safetyMaxStop   = 4 * time.Hour
)

type safetyEntry struct {
	Failures int       `json:"failures"`
	At       time.Time `json:"at"`
	Turn     string    `json:"turn"`
}

type SafetyStore struct {
	mu   sync.Mutex
	path string
}

func NewSafetyStore(dataDir string) *SafetyStore {
	return &SafetyStore{path: filepath.Join(dataDir, SafetyFile)}
}

func safetyKey(key, pool string) string { return key + "|" + pool }

func (s *SafetyStore) load() map[string]safetyEntry {
	out := map[string]safetyEntry{}
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return out
	}
	if err := json.Unmarshal(raw, &out); err != nil || out == nil {
		slog.Warn("the safety stop file is unreadable; no stop applies", "path", s.path, "error", err)
		return map[string]safetyEntry{}
	}
	return out
}

func (s *SafetyStore) save(entries map[string]safetyEntry) error {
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

func (s *SafetyStore) Until(key, pool string) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.load()[safetyKey(key, pool)]
	if !ok || e.Failures <= 0 {
		return time.Time{}
	}
	stop := safetyFirstStop
	for i := 1; i < e.Failures && stop < safetyMaxStop; i++ {
		stop *= 2
	}
	return e.At.Add(min(stop, safetyMaxStop))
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
	if !seen && !failed {
		return
	}
	failures := 0
	if failed {
		failures = e.Failures + 1
	}
	entries[k] = safetyEntry{Failures: failures, At: at.UTC(), Turn: turn}
	if err := s.save(entries); err != nil {
		slog.Warn("the safety stop could not be stored", "path", s.path, "error", err)
	}
}

const sqlTurnOutcome = `SELECT t.status, t.delivery, COALESCE(t.completed_at,''), COALESCE(t.client_request_id,''), t.queue_class, COALESCE(c.bot_id,''),
  EXISTS(SELECT 1 FROM messages m WHERE m.turn_id=t.id AND m.role='assistant'),
  EXISTS(SELECT 1 FROM messages m LEFT JOIN runs r ON r.id=t.run_id WHERE m.turn_id=t.id AND m.role='system' AND (m.source='hook' OR m.content=r.turn_error))
  FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE t.id=?`

func (d *Deps) NoteTurn(ctx context.Context, turn string) {
	if d.Safety == nil || d.ready() != nil {
		return
	}
	var status, delivery, completed, crid, class, botID string
	var answered, errored int64
	var bot *db.Bot
	var host string
	var run *db.Run
	err := d.read(func(q db.CoreConn) error {
		found, err := scanRow(ctx, q, sqlTurnOutcome, []any{turn}, &status, &delivery, &completed, &crid, &class, &botID, &answered, &errored)
		if err != nil || !found {
			return err
		}
		if bot, err = db.Fetch[db.Bot](ctx, q, botID); err != nil || bot == nil {
			return err
		}
		if run, err = db.ActiveRun(ctx, q, botID); err != nil {
			return err
		}
		host, err = db.BotHost(ctx, q, botID)
		return err
	})
	if err != nil {
		slog.Warn("cannot read a finished turn for the safety stop", "turn", turn, "error", err)
		return
	}
	if bot == nil || delivery != "ok" || class == "daemon" || db.IsKeepWarmCrid(crid) {
		return
	}
	failed := status == "failed" && answered == 0 && errored != 0
	succeeded := (status == "completed" || status == "completed_fallback") && answered != 0
	at, ok := qm.ParseUTC(completed)
	if !ok || (!failed && !succeeded) {
		return
	}
	account := d.account(ctx, judgeInput{host: host, bot: *bot, run: run})
	d.Safety.Note(account.Key, pickrules.PoolFor(bot.Kind, deref(account.Model)), turn, at, failed)
}
