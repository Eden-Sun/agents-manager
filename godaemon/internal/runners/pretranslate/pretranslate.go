package pretranslate

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	MaxInFlight     = 2
	MaxPending      = 64
	FailureCooldown = 120 * time.Second

	sqlMessage = "SELECT role, content, incomplete, rewound_at, source FROM messages WHERE id = ?"
)

type Translator interface {
	AutoOn(ctx context.Context) bool
	Worth(content string) bool
	Translate(ctx context.Context, id, content string) (map[string]any, *apierr.Error)
	IsQualityRejection(e *apierr.Error) bool
}

type Subscriber interface {
	Subscribe() *eventbus.Receiver[eventbus.WsEvent]
}

type Deps struct {
	Clock      ports.Clock
	Store      *db.CoreStore
	Events     Subscriber
	Translator Translator
}

type Pretranslator struct {
	d             Deps
	rx            *eventbus.Receiver[eventbus.WsEvent]
	slots         chan struct{}
	mu            sync.Mutex
	cooldownUntil int64
}

func New(d Deps) *Pretranslator {
	return &Pretranslator{d: d, rx: d.Events.Subscribe(), slots: make(chan struct{}, MaxInFlight)}
}

func Eligible(role, content string, incomplete, rewound bool, source string, worth func(string) bool) bool {
	return role == "assistant" &&
		!incomplete &&
		!rewound &&
		source != "terminal_fallback" &&
		strings.TrimSpace(content) != "" &&
		worth(content)
}

func (p *Pretranslator) coolingDown() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.d.Clock.Now().UnixMilli() < p.cooldownUntil
}

func (p *Pretranslator) Run(ctx context.Context) {
	defer p.rx.Close()
	var wg sync.WaitGroup
	defer wg.Wait()
	queue := make(chan string, MaxPending)
	defer close(queue)
	for range MaxInFlight {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer gosafe.Recover("pretranslate.worker")
			for {
				select {
				case <-ctx.Done():
					return
				case id, ok := <-queue:
					if !ok {
						return
					}
					func() {
						defer func() {
							if v := recover(); v != nil {
								slog.Error("message pretranslate panicked", "message", id, "panic", v, "stack", string(debug.Stack()))
							}
						}()
						p.Pretranslate(ctx, id)
					}()
				}
			}
		}()
	}
	for {
		ev, err := p.rx.Recv(ctx)
		var lagged *eventbus.LaggedError
		switch {
		case errors.As(err, &lagged):
			continue
		case err != nil:
			return
		case ev.Kind != eventbus.KindMessageAdded:
			continue
		}
		id, ok := messageID(ev.Data())
		if !ok {
			continue
		}
		select {
		case queue <- id:
		default:
		}
	}
}

func messageID(raw []byte) (string, bool) {
	var data struct {
		Message struct {
			ID any `json:"id"`
		} `json:"message"`
	}
	if json.Unmarshal(raw, &data) != nil {
		return "", false
	}
	id, ok := data.Message.ID.(string)
	return id, ok
}

type message struct {
	role, content, source string
	incomplete            int64
	rewoundAt             *string
}

func (p *Pretranslator) load(ctx context.Context, id string) (*message, bool) {
	var m *message
	err := p.d.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlMessage, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return rows.Err()
		}
		m = &message{}
		return rows.Scan(db.StrictDests(&m.role, &m.content, &m.incomplete, &m.rewoundAt, &m.source)...)
	})
	return m, err == nil && m != nil
}

func (p *Pretranslator) Pretranslate(ctx context.Context, id string) {
	t := p.d.Translator
	if !t.AutoOn(ctx) || p.coolingDown() {
		return
	}
	select {
	case p.slots <- struct{}{}:
	case <-ctx.Done():
		return
	}
	defer func() { <-p.slots }()
	if p.coolingDown() || !t.AutoOn(ctx) {
		return
	}
	m, ok := p.load(ctx, id)
	if !ok || !Eligible(m.role, m.content, m.incomplete != 0, m.rewoundAt != nil, m.source, t.Worth) {
		return
	}
	_, e := t.Translate(ctx, id, m.content)
	switch {
	case e == nil:
	case t.IsQualityRejection(e):
		check := "unknown"
		if r, ok := e.Body["reason"].(string); ok {
			check = r
		}
		slog.Info("message pretranslate rejected by quality check; not cooling down", "message", id, "check", check)
	default:
		p.mu.Lock()
		p.cooldownUntil = p.d.Clock.Now().UnixMilli() + FailureCooldown.Milliseconds()
		p.mu.Unlock()
		slog.Warn("message pretranslate failed; pausing auto pretranslate", "message", id, "error", e.Body)
	}
}
