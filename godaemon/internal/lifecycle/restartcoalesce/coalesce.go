package restartcoalesce

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type outcome struct {
	ok    bool
	runID string
}

type slot struct {
	token uint64
	key   string
	done  chan struct{}
	out   *outcome
}

type Table struct {
	mu      sync.Mutex
	next    uint64
	slots   map[string]*slot
	waiting func(botID string)
}

func New() *Table { return &Table{slots: map[string]*slot{}} }

func Key(opts ports.StartOpts) string {
	b, _ := json.Marshal(opts)
	return string(b)
}

func (t *Table) Admit(botID, key string) (joined *string, finish func(runID *string)) {
	return t.AdmitContext(context.Background(), botID, key)
}

func (t *Table) AdmitContext(ctx context.Context, botID, key string) (joined *string, finish func(runID *string)) {
	for {
		if ctx.Err() != nil {
			return nil, nil
		}
		t.mu.Lock()
		s, ok := t.slots[botID]
		if !ok || s.key != key {
			t.next++
			s = &slot{token: t.next, key: key, done: make(chan struct{})}
			t.slots[botID] = s
			t.mu.Unlock()
			return nil, t.finisher(botID, s)
		}
		t.mu.Unlock()
		if t.waiting != nil {
			t.waiting(botID)
		}
		select {
		case <-s.done:
		case <-ctx.Done():
			return nil, nil
		}
		if s.out.ok {
			id := s.out.runID
			return &id, nil
		}
	}
}

func (t *Table) finisher(botID string, s *slot) func(*string) {
	var once sync.Once
	return func(runID *string) {
		once.Do(func() {
			t.mu.Lock()
			if cur, ok := t.slots[botID]; ok && cur.token == s.token {
				delete(t.slots, botID)
			}
			t.mu.Unlock()
			if runID != nil {
				s.out = &outcome{ok: true, runID: *runID}
			} else {
				s.out = &outcome{}
			}
			close(s.done)
		})
	}
}

func (t *Table) AdmitRestart(botID string, opts ports.StartOpts) (*string, func(*string)) {
	return t.Admit(botID, Key(opts))
}

func (t *Table) AdmitRestartContext(ctx context.Context, botID string, opts ports.StartOpts) (*string, func(*string)) {
	return t.AdmitContext(ctx, botID, Key(opts))
}
