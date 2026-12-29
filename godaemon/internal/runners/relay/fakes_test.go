package relay

import (
	"context"
	"database/sql"
	"errors"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type fakePolicy struct {
	mu          sync.Mutex
	deny        map[[2]string]*PolicyError
	basis       *string
	calls       int
	denyDeliver *PolicyError
}

func (p *fakePolicy) PromptAllowed(_ context.Context, from, to string, a Admission) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	if a == AdmitDeliver && p.denyDeliver != nil {
		return p.denyDeliver
	}
	if e, ok := p.deny[[2]string{from, to}]; ok {
		return e
	}
	if e, ok := p.deny[[2]string{"*", "*"}]; ok {
		return e
	}
	return nil
}

func (p *fakePolicy) PromptBasis(ctx context.Context, from, to string, a Admission) (*string, error) {
	if err := p.PromptAllowed(ctx, from, to, a); err != nil {
		return nil, err
	}
	return p.basis, nil
}

type promptCall struct {
	Bot, Text, Key string
	Files          []string
	Src            RelaySrc
}

type fakePrompter struct {
	mu           sync.Mutex
	store        *db.CoreStore
	err          error
	noticeErr    error
	hasNoticeErr bool
	calls        []promptCall
}

func (f *fakePrompter) PromptQueueIfBusy(ctx context.Context, bot, text, key string, files []string, src RelaySrc) (ports.PromptOut, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, promptCall{Bot: bot, Text: text, Key: key, Files: files, Src: src})
	if src.DaemonNotice && f.hasNoticeErr {
		if f.noticeErr != nil {
			return ports.PromptOut{}, f.noticeErr
		}
	} else if f.err != nil {
		return ports.PromptOut{}, f.err
	}
	conv, err := db.EnsureConversationID(ctx, f.store, bot)
	if err != nil {
		return ports.PromptOut{}, err
	}
	class := "relay"
	if src.DaemonNotice {
		class = "daemon"
	}
	tid := db.NewULID()
	err = f.store.Write(ctx, func(q db.CoreConn) error {
		now := db.Now()
		if _, err := q.ExecContext(ctx, "INSERT INTO turns(id,conversation_id,origin,status,delivery,client_request_id,queue_class,prompt_text,created_at) VALUES(?,?,'web','queued','pending',?,?,?,?)", tid, conv, key, class, text, now); err != nil {
			return err
		}
		_, err := q.ExecContext(ctx, "INSERT INTO messages(id,conversation_id,turn_id,role,content,source,relay_from,created_at) VALUES(?,?,?,'user',?,'web',?,?)", db.NewULID(), conv, tid, text, nullable(src.From), now)
		return err
	})
	return ports.PromptOut{TurnID: ports.TurnID(tid)}, err
}

func (f *fakePrompter) n() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type fakeInbox struct {
	mu   sync.Mutex
	keys map[string]int
	err  error
}

func (f *fakeInbox) PushInbox(_ context.Context, key, kind string, _, bot, _ *string, payload map[string]any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	if f.keys == nil {
		f.keys = map[string]int{}
	}
	if f.keys[key] == 0 {
		f.keys[key] = 1
	}
	return nil
}

func (f *fakeInbox) count(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.keys[key]
}

type fakeAPIBots struct {
	failure    *string
	reached    bool
	unreadable bool
	starts     int
}

func (f *fakeAPIBots) TotalCapReached(context.Context, string) (bool, string, string, error) {
	if f.unreadable {
		return false, "", "", errors.New("cap settings unreadable")
	}
	return f.reached, "$5", "$6", nil
}

func (f *fakeAPIBots) NativeStart(context.Context, string) (*string, error) {
	f.starts++
	return f.failure, nil
}

func (f *fakeAPIBots) NativePrompt(context.Context, string, string, string) (string, error) {
	return "", sql.ErrConnDone
}
