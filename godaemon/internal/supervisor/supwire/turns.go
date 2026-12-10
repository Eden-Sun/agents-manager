package supwire

import (
	"context"
	"errors"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

var ErrLockNotHeld = errors.New("supervisor wiring: the bot lock is not held")

type Turns struct{ src Sources }

func NewTurns(src Sources) *Turns { return &Turns{src: src} }

func (t *Turns) PromptRelayedQueueable(ctx context.Context, botID ports.BotID, text, clientRequestID string, relayFrom *string, queueClass ports.QueueClass) (ports.PromptOut, error) {
	p, err := t.src.prompter()
	if err != nil {
		return ports.PromptOut{}, err
	}
	return p.PromptRelayedQueueable(ctx, botID, text, clientRequestID, relayFrom, queueClass)
}

func (t *Turns) PromptRelayed(ctx context.Context, botID ports.BotID, text, clientRequestID string, attachmentIDs []string, relayFrom *string) (ports.PromptOut, error) {
	p, err := t.src.prompter()
	if err != nil {
		return ports.PromptOut{}, err
	}
	return p.PromptRelayed(ctx, botID, text, clientRequestID, attachmentIDs, relayFrom)
}

func (t *Turns) PromptControlPlane(ctx context.Context, botID ports.BotID, text, clientRequestID string, relayFrom *string) (ports.PromptOut, error) {
	p, err := t.src.prompter()
	if err != nil {
		return ports.PromptOut{}, err
	}
	return p.PromptControlPlane(ctx, botID, text, clientRequestID, relayFrom)
}

func (t *Turns) RevokeQueuedTurn(ctx context.Context, turnID ports.TurnID, why string) (bool, error) {
	q, err := t.src.queue()
	if err != nil {
		return false, err
	}
	return q.RevokeQueuedTurn(ctx, turnID, why)
}

func (t *Turns) AnnounceRevoked(ctx context.Context, turnID ports.TurnID, revoked queue.Revoked) {
	q, err := t.src.queue()
	if err != nil {
		return
	}
	q.AnnounceRevoked(ctx, turnID, revoked)
}

func (t *Turns) AssignmentWithdrawal(ctx context.Context, turnID string) (*string, error) {
	q, err := t.src.queue()
	if err != nil {
		return nil, err
	}
	return q.AssignmentWithdrawal(ctx, turnID)
}

func (t *Turns) ScheduleFlushRetry(botID string, after time.Duration) {
	q, err := t.src.queue()
	if err != nil {
		return
	}
	q.ScheduleFlushRetry(botID, after)
}

func (t *Turns) BlockingQuotaHit(ctx context.Context, botID ports.BotID, turnID ports.TurnID) (*qm.LimitHit, error) {
	q, err := t.src.queue()
	if err != nil {
		return nil, err
	}
	bot, err := t.src.bot(ctx, botID)
	if err != nil {
		return nil, err
	}
	if bot == nil {
		return nil, nil
	}
	return q.BlockingHit(ctx, *bot, turnID), nil
}

func (t *Turns) StartBot(ctx context.Context, botID ports.BotID) (ports.RunID, error) {
	s, err := t.src.starter()
	if err != nil {
		return "", err
	}
	return s.StartBot(ctx, botID)
}

func (t *Turns) StartBotLockedWith(ctx context.Context, guard ports.BotLockGuard, opts ports.StartOpts) (ports.RunID, error) {
	if guard == nil || !guard.Held() {
		return "", ErrLockNotHeld
	}
	s, err := t.src.starter()
	if err != nil {
		return "", err
	}
	return s.StartBotLockedWith(ctx, guard.BotID(), opts)
}

func (t *Turns) StopBot(ctx context.Context, botID ports.BotID) (bool, error) {
	s, err := t.src.stopper()
	if err != nil {
		return false, err
	}
	return s.StopBot(ctx, botID)
}

func (t *Turns) StopBotLockedIfIdle(ctx context.Context, guard ports.BotLockGuard) (bool, error) {
	if guard == nil || !guard.Held() {
		return false, ErrLockNotHeld
	}
	s, err := t.src.stopper()
	if err != nil {
		return false, err
	}
	return s.StopBotLockedIfIdle(ctx, guard)
}

func (t *Turns) InsertMessage(ctx context.Context, conversationID string, turnID *ports.TurnID, role, content, source string, incomplete bool, snapshot *string) (ports.MessageRecord, error) {
	m, err := t.src.messages()
	if err != nil {
		return ports.MessageRecord{}, err
	}
	row, err := m.Insert(ctx, messages.NewMessage{ConversationID: conversationID, TurnID: turnID, Role: role, Content: content, Source: source, Incomplete: incomplete, Snapshot: snapshot})
	if err != nil {
		return ports.MessageRecord{}, err
	}
	return messageRecord(row), nil
}

func messageRecord(m db.Message) ports.MessageRecord {
	return ports.MessageRecord{ID: m.ID, ConversationID: m.ConversationID, TurnID: m.TurnID, Role: m.Role, Content: m.Content, Source: m.Source, Incomplete: m.Incomplete != 0, Snapshot: m.TerminalSnapshot, CreatedAt: m.CreatedAt}
}

func messageRow(m ports.MessageRecord) db.Message {
	row := db.Message{ID: m.ID, ConversationID: m.ConversationID, TurnID: m.TurnID, Role: m.Role, Content: m.Content, Source: m.Source, TerminalSnapshot: m.Snapshot, CreatedAt: m.CreatedAt}
	if m.Incomplete {
		row.Incomplete = 1
	}
	return row
}

type PortTurnOps struct{ t *Turns }

func NewPortTurnOps(t *Turns) *PortTurnOps { return &PortTurnOps{t: t} }

var _ ports.SupervisorTurnOps = (*PortTurnOps)(nil)

func (p *PortTurnOps) PortMode() ports.Mode { return p.t.src.mode() }

func (p *PortTurnOps) StartBot(ctx context.Context, botID ports.BotID) (ports.RunID, error) {
	return p.t.StartBot(ctx, botID)
}

func (p *PortTurnOps) StartBotLockedWith(ctx context.Context, guard ports.BotLockGuard, opts ports.StartOpts) (ports.RunID, error) {
	return p.t.StartBotLockedWith(ctx, guard, opts)
}

func (p *PortTurnOps) StopBot(ctx context.Context, botID ports.BotID) (bool, error) {
	return p.t.StopBot(ctx, botID)
}

func (p *PortTurnOps) StopBotLockedIfIdle(ctx context.Context, guard ports.BotLockGuard) (bool, error) {
	return p.t.StopBotLockedIfIdle(ctx, guard)
}

func (p *PortTurnOps) PromptControlPlane(ctx context.Context, botID ports.BotID, text, clientRequestID string, relayFrom *string) (ports.PromptOut, error) {
	return p.t.PromptControlPlane(ctx, botID, text, clientRequestID, relayFrom)
}

func (p *PortTurnOps) PromptRelayed(ctx context.Context, botID ports.BotID, text, clientRequestID string, attachmentIDs []string, relayFrom *string) (ports.PromptOut, error) {
	return p.t.PromptRelayed(ctx, botID, text, clientRequestID, attachmentIDs, relayFrom)
}

func (p *PortTurnOps) PromptRelayedQueueable(ctx context.Context, botID ports.BotID, text, clientRequestID string, relayFrom *string, queueClass ports.QueueClass) (ports.PromptOut, error) {
	return p.t.PromptRelayedQueueable(ctx, botID, text, clientRequestID, relayFrom, queueClass)
}

func (p *PortTurnOps) InsertMessage(ctx context.Context, conversationID string, turnID *ports.TurnID, role, content, source string, incomplete bool, snapshot *string) (ports.MessageRecord, error) {
	return p.t.InsertMessage(ctx, conversationID, turnID, role, content, source, incomplete, snapshot)
}

func (p *PortTurnOps) RevokeQueuedTurn(ctx context.Context, turnID ports.TurnID, why string) (bool, error) {
	return p.t.RevokeQueuedTurn(ctx, turnID, why)
}

func (p *PortTurnOps) AnnounceRevoked(ctx context.Context, turnID ports.TurnID, revoked ports.Revoked) error {
	q, err := p.t.src.queue()
	if err != nil {
		return err
	}
	q.AnnounceRevoked(ctx, turnID, queue.Revoked{BotID: revoked.BotID, Message: messageRow(revoked.Message)})
	return nil
}

func (p *PortTurnOps) AssignmentWithdrawal(ctx context.Context, turnID ports.TurnID) (*string, error) {
	return p.t.AssignmentWithdrawal(ctx, turnID)
}

func (p *PortTurnOps) ScheduleFlushRetry(_ context.Context, botID ports.BotID, delay time.Duration) error {
	q, err := p.t.src.queue()
	if err != nil {
		return err
	}
	q.ScheduleFlushRetry(botID, delay)
	return nil
}

func (p *PortTurnOps) BlockingQuotaHit(ctx context.Context, botID ports.BotID, turnID ports.TurnID) (*ports.LimitHit, error) {
	hit, err := p.t.BlockingQuotaHit(ctx, botID, turnID)
	return portLimitHit(hit), err
}

func portLimitHit(h *qm.LimitHit) *ports.LimitHit {
	if h == nil {
		return nil
	}
	return &ports.LimitHit{Message: h.Message, Until: h.Until, At: h.At, Bucket: h.Bucket}
}
