package agyimages

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"path/filepath"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agycopy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/transcript"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const sqlLastSession = "SELECT native_session_id, transcript_path, runtime_identity FROM runs WHERE bot_id = ? AND native_session_id IS NOT NULL ORDER BY started_at DESC LIMIT 1"

type Deps struct {
	Store      *db.CoreStore
	Files      ports.LocalFS
	Exec       ports.HostExecPort
	Clock      ports.Clock
	Hosts      agycopy.Hosts
	Identities agycopy.Identities
	DataDir    string
	Bind       func(ctx context.Context, q db.CoreConn, msgID string, files []start.Attachment) error
	Emit       func(ctx context.Context, bot ports.BotID, m db.Message)
}

type Service struct {
	d    Deps
	conn db.CoreConn
}

func New(d Deps) (*Service, error) {
	if d.Store == nil || d.Files == nil || d.Exec == nil || d.Clock == nil || d.Hosts == nil || d.Identities == nil || d.DataDir == "" || d.Bind == nil || d.Emit == nil {
		return nil, errors.New("agyimages 缺依賴")
	}
	return &Service{d: d, conn: storeConn{d.Store}}, nil
}

type storeConn struct{ store *db.CoreStore }

func (c storeConn) ExecContext(ctx context.Context, query string, args ...any) (res sql.Result, err error) {
	err = c.store.Write(ctx, func(q db.CoreConn) (err error) {
		res, err = q.ExecContext(ctx, query, args...)
		return err
	})
	return res, err
}

func (c storeConn) QueryContext(ctx context.Context, query string, args ...any) (rows *sql.Rows, err error) {
	err = c.store.Read(func(q db.CoreConn) (err error) {
		rows, err = q.QueryContext(ctx, query, args...)
		return err
	})
	return rows, err
}

func (s *Service) Loop(ctx context.Context) {
	sweepAt := s.d.Clock.Now().Add(SweepDelay)
	for {
		CollectDue(ctx, s.conn, s.d.Clock.Now, s.collect)
		if now := s.d.Clock.Now(); ctx.Err() == nil && !now.Before(sweepAt) {
			Sweep(ctx, s.conn, now, s.d.Files.Remove)
			sweepAt = s.d.Clock.Now().Add(SweepEvery)
		}
		if err := s.d.Clock.Sleep(ctx, CollectEvery); err != nil {
			return
		}
	}
}

type session struct {
	id       *string
	recorded *string
	identity *string
}

func (s *Service) lastSession(ctx context.Context, botID string) (session, error) {
	rows, err := s.conn.QueryContext(ctx, sqlLastSession, botID)
	if err != nil {
		return session{}, err
	}
	defer rows.Close()
	var last session
	if rows.Next() {
		if err := rows.Scan(db.StrictDests(&last.id, &last.recorded, &last.identity)...); err != nil {
			return session{}, err
		}
	}
	return last, rows.Err()
}

func (s *Service) currentSession(ctx context.Context, bot db.Bot, run *db.Run) (session, error) {
	var found session
	if run != nil && run.NativeSessionID != nil && transcript.AgyValidSessionID(*run.NativeSessionID) {
		found = session{id: run.NativeSessionID, recorded: run.TranscriptPath, identity: run.RuntimeIdentity}
	} else {
		last, err := s.lastSession(ctx, bot.ID)
		if err != nil {
			return session{}, err
		}
		if last.id != nil && transcript.AgyValidSessionID(*last.id) {
			found = last
		}
	}
	if found.identity == nil {
		found.identity = bot.Identity
	}
	return found, nil
}

func (s *Service) Begin(ctx context.Context, botID ports.BotID, turnID ports.TurnID, conversationID string) error {
	bot, err := db.Fetch[db.Bot](ctx, s.conn, botID)
	if err != nil || bot == nil || bot.Kind != "agy" {
		return err
	}
	host, err := db.BotHost(ctx, s.conn, botID)
	if err != nil {
		return err
	}
	run, err := db.ActiveRun(ctx, s.conn, botID)
	if err != nil {
		return err
	}
	current, err := s.currentSession(ctx, *bot, run)
	if err != nil {
		return err
	}
	before, known := Snapshot{}, true
	if current.id != nil {
		before, known = nil, false
		if at, ok := s.site(ctx, host, current.identity, current.recorded); ok {
			before, known = at.brainList(ctx, *current.id)
		}
	}
	return MarkOpen(ctx, s.conn, turnID, botID, host, conversationID, current.id, before, known, db.Now())
}

func (s *Service) collect(ctx context.Context, mark Mark) (string, error) {
	if !mark.HasBefore {
		return "skipped", nil
	}
	turn, err := db.Fetch[db.Turn](ctx, s.conn, mark.TurnID)
	if err != nil {
		return "", err
	}
	if turn == nil {
		return "", sql.ErrNoRows
	}
	var run db.Run
	if turn.RunID != nil {
		r, err := db.Fetch[db.Run](ctx, s.conn, *turn.RunID)
		if err != nil {
			return "", err
		}
		if r != nil {
			run = *r
		}
	}
	bot, err := db.Fetch[db.Bot](ctx, s.conn, mark.BotID)
	if err != nil {
		return "", err
	}
	if bot == nil {
		return "", errors.New("bot is gone")
	}
	sid := mark.SessionID
	if sid == nil {
		sid = run.NativeSessionID
	}
	if sid == nil || !transcript.AgyValidSessionID(*sid) {
		return "done", nil
	}
	identity := run.RuntimeIdentity
	if identity == nil {
		identity = bot.Identity
	}
	at, ok := s.site(ctx, mark.Host, identity, run.TranscriptPath)
	if !ok {
		return "", errors.New("host is not reachable")
	}
	base := Snapshot{}
	if mark.SessionID != nil {
		base = mark.Before
	}
	after, ok := at.brainList(ctx, *sid)
	if !ok {
		return "", errors.New("brain listing failed")
	}
	known, err := KnownHashes(ctx, s.conn, mark.BotID)
	if err != nil {
		return "", err
	}
	collected, err := at.gather(ctx, *sid, after.Difference(base), known)
	if err != nil {
		return "", err
	}
	var quota *string
	if text, ok := at.transcript(ctx, *sid); ok {
		quota = ImageQuotaSince(text, turn.CreatedAt)
	}
	notes := NotesFor(collected, quota)
	if len(collected.Images) == 0 && len(notes) == 0 {
		return "done", nil
	}
	placed, err := s.place(ctx, mark.BotID, at.brainRoot(*sid), collected.Images)
	if err != nil {
		s.discard(ctx, placed)
		return "", err
	}
	msg, err := s.store(ctx, mark, turn.ConversationID, strings.Join(notes, "\n"), placed)
	if err != nil {
		s.discard(ctx, placed)
		return "", err
	}
	s.d.Emit(ctx, mark.BotID, msg)
	return "done", nil
}

func (t site) gather(ctx context.Context, sid string, fresh Snapshot, known map[string]struct{}) (Collected, error) {
	if len(fresh) == 0 {
		return Collected{}, nil
	}
	if t.local() {
		return Select(fresh, LocalSource{Root: t.brainRoot(sid)}, known), nil
	}
	var images []string
	for _, rel := range fresh.Sorted() {
		if LooksLikeImage(rel) {
			images = append(images, rel)
		}
	}
	if len(images) == 0 {
		return Collected{}, nil
	}
	head, rest := images[:min(len(images), RemoteFetchCap)], images[min(len(images), RemoteFetchCap):]
	pre, err := t.prefetch(ctx, sid, head)
	if err != nil {
		return Collected{}, err
	}
	wanted := Snapshot{}
	for _, rel := range head {
		wanted[rel] = struct{}{}
	}
	out := Select(wanted, pre, known)
	out.OverLimit += len(rest)
	return out, nil
}

type placedImage struct {
	file   start.Attachment
	sha256 string
	local  string
}

func (s *Service) place(ctx context.Context, botID, root string, images []Found) ([]placedImage, error) {
	if !ports.ValidID(botID) {
		return nil, fmt.Errorf("invalid bot id `%s` (must match [A-Za-z0-9_-]{1,64})", botID)
	}
	dir := filepath.Join(s.d.DataDir, "attachments", botID)
	if err := s.d.Files.MkdirAll(ctx, dir, 0o755); err != nil {
		return nil, err
	}
	placed := make([]placedImage, 0, len(images))
	for _, img := range images {
		p := placedImage{
			file:   start.Attachment{ID: db.NewULID(), Name: path.Base(img.Rel), Mime: MimeOf(img.Kind), Size: int64(len(img.Bytes)), Path: path.Join(root, img.Rel)},
			sha256: img.SHA256,
			local:  filepath.Join(dir, "agy-"+img.SHA256+"."+img.Kind),
		}
		placed = append(placed, p)
		if err := s.d.Files.WriteFileAtomic(ctx, p.local, img.Bytes, 0o644); err != nil {
			return placed, err
		}
	}
	return placed, nil
}

func (s *Service) discard(ctx context.Context, placed []placedImage) {
	ctx = context.WithoutCancel(ctx)
	for _, p := range placed {
		row, err := s.hasAttachment(ctx, p.file.ID)
		if err != nil || row {
			slog.Warn("agy images: keeping a collected image whose row may be committed", "path", p.local, "error", err)
			continue
		}
		_ = s.d.Files.Remove(ctx, p.local)
	}
}

func (s *Service) hasAttachment(ctx context.Context, id string) (bool, error) {
	rows, err := s.conn.QueryContext(ctx, "SELECT 1 FROM attachments WHERE id = ?", id)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	return rows.Next(), rows.Err()
}

func (s *Service) store(ctx context.Context, mark Mark, conversationID, content string, placed []placedImage) (db.Message, error) {
	var msg db.Message
	err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
		m, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: conversationID, TurnID: &mark.TurnID, Role: "assistant", Content: content, Source: "system"})
		if err != nil {
			return err
		}
		files := make([]start.Attachment, 0, len(placed))
		for _, p := range placed {
			if _, err := q.ExecContext(ctx, "INSERT INTO attachments (id, bot_id, name, mime, size, local_path, agent_path, host, message_id, state, created_at) VALUES (?,?,?,?,?,?,?,?,?,'ready',?)",
				p.file.ID, mark.BotID, p.file.Name, p.file.Mime, p.file.Size, p.local, p.file.Path, mark.Host, m.ID, db.Now()); err != nil {
				return err
			}
			if _, err := q.ExecContext(ctx, "INSERT OR IGNORE INTO agy_images (bot_id, sha256, attachment_id, turn_id, size, created_at) VALUES (?,?,?,?,?,?)",
				mark.BotID, p.sha256, p.file.ID, mark.TurnID, p.file.Size, db.Now()); err != nil {
				return err
			}
			files = append(files, p.file)
		}
		if err := s.d.Bind(ctx, q, m.ID, files); err != nil {
			return err
		}
		if err := FinishMark(ctx, q, mark.TurnID, "done"); err != nil {
			return err
		}
		bound, err := db.Fetch[db.Message](ctx, q, m.ID)
		if err != nil {
			return err
		}
		if bound == nil {
			return fmt.Errorf("message `%s` does not exist", m.ID)
		}
		msg = *bound
		return nil
	})
	return msg, err
}
