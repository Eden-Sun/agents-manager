package messages

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const shareSender = "share"

type ReplyQuote struct {
	MessageID string `json:"message_id"`
	Who       string `json:"who"`
	When      string `json:"when"`
	Quote     string `json:"quote"`
}

type MessageWire struct {
	ID               string      `json:"id"`
	ConversationID   string      `json:"conversation_id"`
	TurnID           *string     `json:"turn_id"`
	Role             string      `json:"role"`
	Content          string      `json:"content"`
	Source           string      `json:"source"`
	Incomplete       int64       `json:"incomplete"`
	TerminalSnapshot *string     `json:"terminal_snapshot"`
	AttachmentsJSON  *string     `json:"attachments_json"`
	RelayFrom        *string     `json:"relay_from"`
	RelayUnverified  int64       `json:"relay_unverified"`
	CreatedAt        string      `json:"created_at"`
	UpdatedAt        *string     `json:"updated_at"`
	RewoundAt        *string     `json:"rewound_at"`
	SentVia          *string     `json:"sent_via"`
	KeepWarm         bool        `json:"keep_warm"`
	ReplyQuote       *ReplyQuote `json:"reply_quote"`
	Seq              int64       `json:"seq"`
}

func WireMessage(m db.Message) MessageWire {
	source := m.Source
	if m.Role == "user" && m.RelayFrom != nil && *m.RelayFrom == shareSender {
		source = "share"
	}
	return MessageWire{
		ID: m.ID, ConversationID: m.ConversationID, TurnID: m.TurnID, Role: m.Role, Content: m.Content,
		Source: source, Incomplete: m.Incomplete, TerminalSnapshot: m.TerminalSnapshot,
		AttachmentsJSON: m.AttachmentsJSON, RelayFrom: m.RelayFrom, RelayUnverified: m.RelayUnverified,
		CreatedAt: m.CreatedAt, UpdatedAt: m.UpdatedAt, RewoundAt: m.RewoundAt, SentVia: m.SentVia,
		KeepWarm: m.KeepWarm != 0, ReplyQuote: ParseReplyQuote(m.ReplyQuoteJSON), Seq: m.Seq,
	}
}

func ParseReplyQuote(raw *string) *ReplyQuote {
	if raw == nil {
		return nil
	}
	var q struct {
		MessageID *string `json:"message_id"`
		Who       *string `json:"who"`
		When      *string `json:"when"`
		Quote     *string `json:"quote"`
	}
	if err := serdejson.UnmarshalString(*raw, &q); err != nil || q.MessageID == nil || q.Who == nil || q.When == nil || q.Quote == nil {
		return nil
	}
	return &ReplyQuote{MessageID: *q.MessageID, Who: *q.Who, When: *q.When, Quote: *q.Quote}
}

type TurnWire struct {
	ID               string  `json:"id"`
	ConversationID   string  `json:"conversation_id"`
	RunID            *string `json:"run_id"`
	Origin           string  `json:"origin"`
	Status           string  `json:"status"`
	Delivery         string  `json:"delivery"`
	ClientRequestID  *string `json:"client_request_id"`
	NativeSessionID  *string `json:"native_session_id"`
	NativeTurnID     *string `json:"native_turn_id"`
	CreatedAt        string  `json:"created_at"`
	CompletedAt      *string `json:"completed_at"`
	DeliveryVerified int64   `json:"delivery_verified"`
	AutoResend       int64   `json:"auto_resend"`
	AwaitsStart      int64   `json:"awaits_start"`
	AwaitsIdle       int64   `json:"awaits_idle"`
	StartError       *string `json:"start_error"`
	QueueClass       string  `json:"queue_class"`
}

func WireTurn(t db.Turn) TurnWire {
	return TurnWire{
		ID: t.ID, ConversationID: t.ConversationID, RunID: t.RunID, Origin: t.Origin, Status: t.Status,
		Delivery: t.Delivery, ClientRequestID: t.ClientRequestID, NativeSessionID: t.NativeSessionID,
		NativeTurnID: t.NativeTurnID, CreatedAt: t.CreatedAt, CompletedAt: t.CompletedAt,
		DeliveryVerified: t.DeliveryVerified, AutoResend: t.AutoResend, AwaitsStart: t.AwaitsStart,
		AwaitsIdle: t.AwaitsIdle, StartError: t.StartError, QueueClass: t.QueueClass,
	}
}
