package core

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	MaxTextBytes = 1024 * 1024
	MaxBatch     = 64
)

type JoinOutcome string

const (
	JoinCompleted JoinOutcome = "completed"
	JoinFailed    JoinOutcome = "failed"
	JoinCancelled JoinOutcome = "cancelled"
)

func (o JoinOutcome) variant() string {
	switch o {
	case JoinCompleted:
		return "Completed"
	case JoinFailed:
		return "Failed"
	case JoinCancelled:
		return "Cancelled"
	}
	return string(o)
}

type ReceiptError string

const (
	ErrReceiptBounds   ReceiptError = "receipt bounds"
	ErrReceiptInvalid  ReceiptError = "receipt invalid"
	ErrReceiptConflict ReceiptError = "receipt conflict"
	ErrReceiptStorage  ReceiptError = "receipt storage"
)

func (e ReceiptError) Error() string { return string(e) }

type Saved string

const (
	SavedInserted Saved = "inserted"
	SavedExisting Saved = "existing"
	SavedFenced   Saved = "fenced"
)

type ReceiptState string

const (
	ReceiptPending ReceiptState = "pending"
	ReceiptApplied ReceiptState = "applied"
	ReceiptFenced  ReceiptState = "fenced"
)

type Disposition ReceiptState

const (
	DispositionApplied Disposition = Disposition(ReceiptApplied)
	DispositionFenced  Disposition = Disposition(ReceiptFenced)
)

type AdapterIdentity struct {
	SessionID  string
	BotID      string
	RunID      string
	TurnID     string
	Generation int64
}

func (id AdapterIdentity) key() db.ReceiptKey {
	return db.ReceiptKey{Session: id.SessionID, Bot: id.BotID, Run: id.RunID, Turn: id.TurnID, Generation: id.Generation}
}

type Payload struct {
	outcome JoinOutcome
	text    *string
}

func (p Payload) String() string {
	return fmt.Sprintf(`Payload { outcome: %s, text: "[redacted]" }`, SafeLabel(p.outcome.variant()))
}

func (p Payload) GoString() string {
	return "core.Payload(" + p.String() + ")"
}

func VisiblePayload(text string) (Payload, error) {
	if len(text) > MaxTextBytes {
		return Payload{}, ErrReceiptBounds
	}
	return Payload{outcome: JoinCompleted, text: &text}, nil
}

func EndedPayload(outcome JoinOutcome) (Payload, error) {
	if outcome == JoinCompleted {
		return Payload{}, ErrReceiptInvalid
	}
	return Payload{outcome: outcome}, nil
}

func (p Payload) Outcome() JoinOutcome { return p.outcome }

func (p Payload) Text() (string, bool) {
	if p.text == nil {
		return "", false
	}
	return *p.text, true
}

type Pending struct {
	Identity AdapterIdentity
	Revision int64
	Payload  Payload
}

func (p Pending) String() string { return "core.Pending(<private>)" }

func (p Pending) GoString() string { return "core.Pending(<private>)" }

type Stored struct {
	Item  Pending
	State ReceiptState
}

type StartupCursor struct {
	createdAt string
	session   string
	turn      string
}

type StartupPage struct {
	Rows []Stored
	Next *StartupCursor
}

func (c StartupCursor) String() string { return "core.StartupCursor(<opaque>)" }

func (c StartupCursor) GoString() string { return "core.StartupCursor(<opaque>)" }

func storageErr(err error) error {
	if err == nil {
		return nil
	}
	return ErrReceiptStorage
}

func decodeRow(r db.ReceiptRow) (Stored, error) {
	var payload Payload
	var err error
	switch r.Outcome {
	case string(JoinCompleted):
		if r.FinalText == nil {
			return Stored{}, ErrReceiptInvalid
		}
		payload, err = VisiblePayload(*r.FinalText)
	case string(JoinFailed):
		payload, err = EndedPayload(JoinFailed)
	case string(JoinCancelled):
		payload, err = EndedPayload(JoinCancelled)
	default:
		return Stored{}, ErrReceiptInvalid
	}
	if err != nil {
		return Stored{}, err
	}
	var state ReceiptState
	switch r.State {
	case string(ReceiptPending):
		state = ReceiptPending
	case string(ReceiptApplied):
		state = ReceiptApplied
	case string(ReceiptFenced):
		state = ReceiptFenced
	default:
		return Stored{}, ErrReceiptInvalid
	}
	return Stored{
		Item: Pending{
			Identity: AdapterIdentity{
				SessionID:  r.Key.Session,
				BotID:      r.Key.Bot,
				RunID:      r.Key.Run,
				TurnID:     r.Key.Turn,
				Generation: r.Key.Generation,
			},
			Revision: r.Revision,
			Payload:  payload,
		},
		State: state,
	}, nil
}

func rowOf(item Pending) db.ReceiptRow {
	var text *string
	if t, ok := item.Payload.Text(); ok {
		text = &t
	}
	return db.ReceiptRow{
		Key:       item.Identity.key(),
		Revision:  item.Revision,
		Outcome:   string(item.Payload.outcome),
		FinalText: text,
	}
}

func Save(ctx context.Context, s *db.CoreStore, id AdapterIdentity, revision int64, p Payload) (Saved, error) {
	if id.Generation <= 0 || revision < 0 {
		return "", ErrReceiptInvalid
	}
	var text *string
	if t, ok := p.Text(); ok {
		text = &t
	}
	st, err := db.ReceiptSave(ctx, s, id.key(), revision, string(p.outcome), text)
	if err != nil {
		return "", ErrReceiptStorage
	}
	switch st {
	case db.ReceiptSaveInserted:
		return SavedInserted, nil
	case db.ReceiptSaveExisting:
		return SavedExisting, nil
	case db.ReceiptSaveConflict:
		return "", ErrReceiptConflict
	case db.ReceiptSaveFenced:
		return SavedFenced, nil
	}
	return "", ErrReceiptStorage
}

func Load(ctx context.Context, s *db.CoreStore, id AdapterIdentity) (*Stored, error) {
	var row db.ReceiptRow
	var found bool
	err := s.Read(func(q db.CoreConn) error {
		var err error
		row, found, err = db.ReceiptLoad(ctx, q, id.key())
		return err
	})
	if err != nil {
		return nil, ErrReceiptStorage
	}
	if !found {
		return nil, nil
	}
	stored, err := decodeRow(row)
	if err != nil {
		return nil, err
	}
	return &stored, nil
}

func OwnerOn(ctx context.Context, q db.CoreConn, id AdapterIdentity, revision int64, status string) (bool, error) {
	ok, err := db.ReceiptOwnerOn(ctx, q, id.key(), revision, status)
	return ok, storageErr(err)
}

func (p Payload) Equal(o Payload) bool {
	if p.outcome != o.outcome {
		return false
	}
	if p.text == nil || o.text == nil {
		return p.text == nil && o.text == nil
	}
	return *p.text == *o.text
}

func MarkOn(ctx context.Context, q db.CoreConn, item Pending, d Disposition) (bool, error) {
	ok, err := db.ReceiptMark(ctx, q, rowOf(item), string(d))
	return ok, storageErr(err)
}

func MatchesOn(ctx context.Context, q db.CoreConn, item Pending, state ReceiptState) (bool, error) {
	ok, err := db.ReceiptMatches(ctx, q, rowOf(item), string(state))
	return ok, storageErr(err)
}

func FenceStale(ctx context.Context, s *db.CoreStore, item Pending) error {
	return storageErr(db.ReceiptFenceStale(ctx, s, rowOf(item)))
}

func StartupPageOf(ctx context.Context, s *db.CoreStore, after *StartupCursor, limit int) (StartupPage, error) {
	if limit <= 0 || limit > MaxBatch {
		return StartupPage{}, ErrReceiptBounds
	}
	var dbAfter *db.ReceiptCursor
	if after != nil {
		dbAfter = &db.ReceiptCursor{CreatedAt: after.createdAt, Session: after.session, Turn: after.turn}
	}
	var rows []db.ReceiptRow
	var next *db.ReceiptCursor
	err := s.Read(func(q db.CoreConn) error {
		var err error
		rows, next, err = db.ReceiptStartupPage(ctx, q, dbAfter, limit)
		return err
	})
	if err != nil {
		return StartupPage{}, ErrReceiptStorage
	}
	out := StartupPage{Rows: make([]Stored, 0, len(rows))}
	for _, r := range rows {
		stored, err := decodeRow(r)
		if err != nil {
			return StartupPage{}, err
		}
		out.Rows = append(out.Rows, stored)
	}
	if next != nil {
		out.Next = &StartupCursor{createdAt: next.CreatedAt, session: next.Session, turn: next.Turn}
	}
	return out, nil
}

func (p Payload) LogValue() slog.Value { return slog.StringValue(p.String()) }

func (p Pending) LogValue() slog.Value { return slog.StringValue(p.String()) }
