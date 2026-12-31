package calltalk

import (
	"context"
	"log/slog"
	"maps"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	taskName  = "voice call talk"
	idleReads = 2

	insertSQL = `INSERT OR IGNORE INTO messages (id, conversation_id, turn_id, role, content, source, incomplete, created_at)
		VALUES (?,?,NULL,'system',?,'system',0,?)`
	updateSQL = "UPDATE messages SET content = ?, updated_at = ? WHERE id = ?"
	openSQL   = `SELECT m.id, m.content, c.bot_id FROM messages m JOIN conversations c ON c.id = m.conversation_id
		WHERE m.id >= 'call:' AND m.id < 'call;' AND m.role = 'system' AND json_valid(m.content) AND json_extract(m.content, '$.open') = 1`
)

type Cursor struct {
	Key    string
	Path   string
	Offset int64
}

type Batch struct {
	Rows []string
	Next Cursor
	Skew time.Duration
}

type Reader interface {
	Read(ctx context.Context, bot db.Bot, run db.Run, cur Cursor) (Batch, error)
}

type Timing struct {
	Every      time.Duration
	AfterEnd   time.Duration
	GiveUp     time.Duration
	ReadWithin time.Duration
	SaveWithin time.Duration
}

func DefaultTiming() Timing {
	return Timing{Every: time.Second, AfterEnd: 3 * time.Second, GiveUp: 30 * time.Minute, ReadWithin: 10 * time.Second, SaveWithin: 3 * time.Second}
}

type Recorder struct {
	Store  *db.CoreStore
	Reader Reader
	Emit   func(ctx context.Context, bot ports.BotID, m db.Message)
	Go     func(ctx context.Context, name string, fn func(context.Context))
	Now    func() time.Time
	Timing Timing

	mu    sync.Mutex
	calls map[string]*session
	over  map[string]*session
}

type session struct {
	r     *Recorder
	id    string
	botID string
	ended chan struct{}

	mu       sync.Mutex
	rec      Record
	until    time.Time
	unsaved  bool
	gone     bool
	intros   []span
	cues     []span
	repeats  []span
	speakers *SpeakerTimeline

	marksMu sync.Mutex
	marks   map[uint64]delivery
	dirty   bool
}

func (r *Recorder) Started(ctx context.Context, botID, runID, callID string, at time.Time) {
	s := &session{r: r, id: IDPrefix + callID, botID: botID, ended: make(chan struct{}), rec: Record{
		Type: ContentType, Notice: Notice, CallID: callID, RunID: runID, StartedAt: stamp(at), Open: true,
	}}
	r.mu.Lock()
	if r.calls == nil {
		r.calls = map[string]*session{}
	}
	r.calls[callID] = s
	r.mu.Unlock()
	if err := s.insert(ctx); err != nil {
		slog.Warn("voice call: its block could not be added to the chat", "call", callID, "bot", botID, "error", err)
		r.forget(callID)
		return
	}
	r.Go(context.WithoutCancel(ctx), taskName, s.follow)
}

func (r *Recorder) Ended(callID string, at time.Time) {
	r.mu.Lock()
	s := r.calls[callID]
	delete(r.calls, callID)
	if s != nil {
		if r.over == nil {
			r.over = map[string]*session{}
		}
		r.over[callID] = s
	}
	r.mu.Unlock()
	if s == nil {
		return
	}
	s.mu.Lock()
	end := stamp(at)
	s.rec.EndedAt, s.until, s.unsaved = &end, at, true
	s.markCuesLocked()
	if s.speakers != nil {
		s.speakers.CloseAll(at)
		s.rec.markSpeakers(s.speakers)
	}
	s.mu.Unlock()
	s.save(context.Background())
	close(s.ended)
}

func (r *Recorder) Introduced(callID, name, style string, from, to time.Time) {
	r.mu.Lock()
	s := r.calls[callID]
	r.mu.Unlock()
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.intros = append(s.intros, span{name: name, style: style, from: from, to: to})
	s.unsaved = s.rec.markIntros(s.intros) || s.unsaved
}

func (r *Recorder) Repeated(callID string, from, to time.Time) {
	r.mu.Lock()
	s := r.calls[callID]
	r.mu.Unlock()
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.repeats = append(s.repeats, span{from: from, to: to})
	s.unsaved = s.rec.markRepeats(s.repeats) || s.unsaved
}

func (r *Recorder) Cued(callID string, from, to time.Time, userAt func() time.Time) {
	r.mu.Lock()
	s := r.calls[callID]
	r.mu.Unlock()
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cues = append(s.cues, span{from: from, to: to, userAt: userAt})
	s.markCuesLocked()
}

func (r *Recorder) Lined(callID, text string, at time.Time) {
	r.mu.Lock()
	s := r.calls[callID]
	r.mu.Unlock()
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.unsaved = s.rec.add([]Line{{ID: s.id + openingID, At: stamp(at), Who: WhoAGM, Text: text}}, time.Time{}, 0) || s.unsaved
}

func (r *Recorder) Delivered(callID string, key uint64, text string, at time.Time, state, reason string) {
	mark := delivery{text: squeeze(text), at: at, state: state, reason: reason}
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.calls[callID]
	if s == nil {
		s = r.over[callID]
	}
	if s == nil {
		return
	}
	s.marksMu.Lock()
	defer s.marksMu.Unlock()
	if s.marks == nil {
		s.marks = map[uint64]delivery{}
	}
	if s.marks[key] != mark {
		s.marks[key], s.dirty = mark, true
	}
}

func (s *session) join(linesChanged bool) bool {
	s.marksMu.Lock()
	marks, dirty := maps.Clone(s.marks), s.dirty
	s.dirty = false
	s.marksMu.Unlock()
	return (linesChanged || dirty) && s.rec.markDeliveries(marks)
}

func (r *Recorder) SpeakerStart(callID, name string, at time.Time) {
	r.mu.Lock()
	s := r.calls[callID]
	r.mu.Unlock()
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.speakers == nil {
		s.speakers = &SpeakerTimeline{}
	}
	s.speakers.Start(name, at)
}

func (r *Recorder) SpeakerStop(callID, name string, at time.Time) {
	r.mu.Lock()
	s := r.calls[callID]
	r.mu.Unlock()
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.speakers == nil {
		s.speakers = &SpeakerTimeline{}
	}
	s.speakers.Stop(name, at)
}

func (r *Recorder) SpeakerReset(callID string, at time.Time) {
	r.mu.Lock()
	s := r.calls[callID]
	r.mu.Unlock()
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.speakers != nil {
		s.speakers.Reset(at)
	}
}

func (r *Recorder) forget(callID string) {
	r.mu.Lock()
	delete(r.calls, callID)
	r.mu.Unlock()
}

func (r *Recorder) Recover(ctx context.Context) error {
	type row struct{ id, content, bot string }
	var open []row
	err := r.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, openSQL)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var x row
			if err := rows.Scan(db.StrictDests(&x.id, &x.content, &x.bot)...); err != nil {
				return err
			}
			open = append(open, x)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	for _, x := range open {
		s := &session{r: r, id: x.id, botID: x.bot, ended: make(chan struct{}), until: r.Now()}
		if err := serdejson.UnmarshalStringWithOptions(x.content, &s.rec, serdejson.UnmarshalOptions{DefaultMissingFields: true}); err != nil {
			slog.Warn("voice call: the block of an earlier call is unreadable", "message", x.id)
			continue
		}
		if s.rec.EndedAt == nil {
			s.rec.endCut()
			s.unsaved = true
			s.save(ctx)
		} else if at, ok := parseTime(*s.rec.EndedAt); ok && !s.rec.Interrupted {
			s.until = at
		}
		close(s.ended)
		r.Go(ctx, taskName, s.follow)
	}
	return nil
}

func (s *session) follow(ctx context.Context) {
	defer s.r.release(s)
	var cur Cursor
	var failed bool
	var giveUp time.Time
	idle, over := 0, false
	ended := s.ended
	for {
		run, err := s.read(ctx, &cur)
		if ctx.Err() != nil {
			return
		}
		if err != nil && !failed {
			failed = true
			slog.Warn("voice call: what is said could not be read yet; still trying", "message", s.id, "bot", s.botID, "error", err)
		}
		if over {
			if err == nil && (run == nil || run.State != "running" || run.AgentStatus != "working" && run.AgentStatus != "blocked") {
				idle++
			} else {
				idle = 0
			}
			if idle >= idleReads || !s.r.Now().Before(giveUp) {
				s.r.release(s)
				s.markCues()
				s.settle(ctx)
				return
			}
		}
		s.markCues()
		if !s.save(ctx) {
			return
		}
		wait := s.r.Timing.Every
		if over {
			wait = s.r.Timing.AfterEnd
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-ended:
			t.Stop()
			ended, over, giveUp = nil, true, s.r.Now().Add(s.r.Timing.GiveUp)
		case <-t.C:
		}
	}
}

func (r *Recorder) release(s *session) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, held := range []map[string]*session{r.calls, r.over} {
		if held[s.rec.CallID] == s {
			delete(held, s.rec.CallID)
		}
	}
}

func (s *session) markCues() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.markCuesLocked()
}

func (s *session) markCuesLocked() {
	s.unsaved = s.rec.markCues(s.cues, s.r.Now(), !s.until.IsZero()) || s.unsaved
}

func (s *session) read(ctx context.Context, cur *Cursor) (*db.Run, error) {
	var bot *db.Bot
	var run *db.Run
	if err := s.r.Store.Read(func(q db.CoreConn) (err error) {
		if bot, err = db.Fetch[db.Bot](ctx, q, s.botID); err != nil {
			return err
		}
		run, err = db.Fetch[db.Run](ctx, q, s.rec.RunID)
		return err
	}); err != nil || bot == nil || run == nil {
		return nil, err
	}
	readCtx, cancel := context.WithTimeout(ctx, s.r.Timing.ReadWithin)
	defer cancel()
	got, err := s.r.Reader.Read(readCtx, *bot, *run, *cur)
	if err != nil {
		return run, err
	}
	*cur = got.Next
	var lines []Line
	for _, row := range got.Rows {
		lines = append(lines, Parse(row)...)
	}
	s.apply(lines, got.Skew)
	return run, nil
}

func (s *session) apply(lines []Line, skew time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	added := s.rec.add(lines, s.until, skew)
	introsChanged := s.rec.markIntros(s.intros)
	speakersChanged := s.rec.markSpeakers(s.speakers)
	repeatsChanged := s.rec.markRepeats(s.repeats)
	marksChanged := s.join(added || introsChanged || speakersChanged || repeatsChanged)
	if introsChanged || speakersChanged || repeatsChanged || marksChanged || added {
		s.unsaved = true
		if s.rec.Interrupted {
			s.rec.endCut()
		}
	}
}

func (s *session) settle(ctx context.Context) {
	s.mu.Lock()
	s.join(false)
	s.rec.Open, s.unsaved = false, true
	s.mu.Unlock()
	s.save(ctx)
}

func (s *session) insert(ctx context.Context) error {
	conv, err := db.EnsureConversationID(ctx, s.r.Store, s.botID)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	content, err := s.rec.content()
	if err != nil {
		return err
	}
	return s.write(ctx, insertSQL, s.id, conv, content, s.rec.StartedAt)
}

func (s *session) save(ctx context.Context) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gone || !s.unsaved {
		return !s.gone
	}
	content, err := s.rec.content()
	if err == nil {
		err = s.write(ctx, updateSQL, content, stamp(s.r.Now()), s.id)
	}
	if err != nil {
		slog.Warn("voice call: the talk could not be saved; trying again", "message", s.id, "bot", s.botID, "error", err)
		return true
	}
	s.unsaved = false
	return !s.gone
}

func (s *session) write(ctx context.Context, query string, args ...any) error {
	ctx, cancel := context.WithTimeout(ctx, s.r.Timing.SaveWithin)
	defer cancel()
	var m *db.Message
	if err := s.r.Store.Write(ctx, func(q db.CoreConn) (err error) {
		if _, err = q.ExecContext(ctx, query, args...); err != nil {
			return err
		}
		m, err = db.Fetch[db.Message](ctx, q, s.id)
		return err
	}); err != nil {
		return err
	}
	if m == nil {
		s.gone = true
		return nil
	}
	s.r.Emit(ctx, s.botID, *m)
	return nil
}
