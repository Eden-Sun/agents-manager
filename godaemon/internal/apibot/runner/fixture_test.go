package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/anthropic"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const testModel = "claude-opus-5-5"

func resp(content []any, reason string) core.Response {
	return core.Response{
		ID: "msg_1", Model: testModel, Content: content, StopReason: reason,
		Usage: map[string]any{"input_tokens": 1, "output_tokens": 1},
	}
}

func toolUse(id string) map[string]any {
	return map[string]any{"type": "tool_use", "id": id, "name": "bash", "input": map[string]any{"command": "true"}}
}

func textBlock(t string) map[string]any { return map[string]any{"type": "text", "text": t} }

func initialState() core.State {
	return core.State{Messages: []core.Message{{Role: "user", Content: "go"}}}
}

type scriptModel struct {
	mu        sync.Mutex
	replies   []core.Response
	sent      [][]core.Message
	calls     atomic.Int32
	onCall    func(n int)
	cancelled atomic.Bool
}

func (m *scriptModel) Complete(ctx context.Context, messages []core.Message) (core.Response, error) {
	n := int(m.calls.Add(1)) - 1
	m.mu.Lock()
	cp := make([]core.Message, len(messages))
	for i, msg := range messages {
		cp[i] = core.Message{Role: msg.Role, Content: deepCopy(msg.Content)}
	}
	m.sent = append(m.sent, cp)
	m.mu.Unlock()
	if m.onCall != nil {
		m.onCall(n)
	}
	if ctx.Err() != nil {
		m.cancelled.Store(true)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.replies) == 0 {
		return core.Response{}, errors.New("script exhausted")
	}
	r := m.replies[0]
	m.replies = m.replies[1:]
	return r, nil
}

type fakeTools struct {
	mu      sync.Mutex
	ran     []string
	onRun   func(id string)
	failIDs map[string]bool
}

func (t *fakeTools) Execute(ctx context.Context, call core.ToolCall) (string, bool) {
	t.mu.Lock()
	t.ran = append(t.ran, call.ID)
	t.mu.Unlock()
	if t.onRun != nil {
		t.onRun(call.ID)
	}
	if t.failIDs[call.ID] {
		return "boom:" + call.ID, false
	}
	return "ok:" + call.ID, true
}

func (t *fakeTools) ids() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]string(nil), t.ran...)
}

type memJournal struct {
	mu        sync.Mutex
	snapshots []core.State
	failAt    int
	fail      bool
	failure   JournalFailure
}

func (j *memJournal) Save(_ context.Context, s *core.State) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.fail && j.failAt == len(j.snapshots) {
		if j.failure != "" {
			return j.failure
		}
		return FailDBWriteFailed
	}
	j.snapshots = append(j.snapshots, CloneState(s))
	return nil
}

type fakeEnvelope struct{ hash, speed string }

func (e fakeEnvelope) Hash() string  { return e.hash }
func (e fakeEnvelope) Speed() string { return e.speed }
func (e fakeEnvelope) Model() string { return testModel }

type fakeQuote struct {
	mu       sync.Mutex
	reserve  func(core.QuotedRequest) (core.ReservationQuote, error)
	settle   func(core.QuotedRequest, core.Response) (core.UsageQuote, error)
	reserves int
}

func (q *fakeQuote) Reserve(r core.QuotedRequest) (core.ReservationQuote, error) {
	q.mu.Lock()
	q.reserves++
	q.mu.Unlock()
	if q.reserve != nil {
		return q.reserve(r)
	}
	return core.ReservationQuote{ReservedMicrousd: 1000, PricingVersion: "v1"}, nil
}

func (q *fakeQuote) Settle(r core.QuotedRequest, resp core.Response) (core.UsageQuote, error) {
	if q.settle != nil {
		return q.settle(r, resp)
	}
	speed := "standard"
	return core.UsageQuote{EstimatedMicrousd: 500, ActualSpeed: &speed}, nil
}

type sendResult struct {
	resp core.Response
	err  error
}

type fakeProvider struct {
	id         string
	mu         sync.Mutex
	queue      []sendResult
	sends      atomic.Int32
	quote      *fakeQuote
	contentBad *string
	usageBad   *string
	encodeErr  error
	lastKey    string
	onSend     func(ctx context.Context)
}

func newFakeProvider() *fakeProvider {
	return &fakeProvider{id: "anthropic", quote: &fakeQuote{}}
}

func (p *fakeProvider) push(r core.Response, err error) {
	p.mu.Lock()
	p.queue = append(p.queue, sendResult{r, err})
	p.mu.Unlock()
}

func (p *fakeProvider) ID() string                        { return p.id }
func (p *fakeProvider) Codec() core.Codec                 { return anthropic.Codec{} }
func (p *fakeProvider) Model() string                     { return testModel }
func (p *fakeProvider) Effort() string                    { return "high" }
func (p *fakeProvider) OfficialEndpoint() string          { return "https://api.example.invalid" }
func (p *fakeProvider) QuoteProvider() core.QuoteProvider { return p.quote }
func (p *fakeProvider) LowerEffort(e string) string {
	if e == "high" {
		return "medium"
	}
	return e
}

func (p *fakeProvider) Encode(effort string, system any, transcript []core.Message, _ *core.Response) (core.QuotedRequest, error) {
	if p.encodeErr != nil {
		return nil, p.encodeErr
	}
	raw, err := serdejson.MarshalSorted(map[string]any{"effort": effort, "system": system, "messages": transcript})
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	return fakeEnvelope{hash: hex.EncodeToString(sum[:]), speed: "standard"}, nil
}

func (p *fakeProvider) Send(ctx context.Context, tr core.Transport, _ core.QuotedRequest, progress func(core.StreamProgress)) (core.Response, error) {
	p.sends.Add(1)
	p.mu.Lock()
	p.lastKey = tr.Key
	p.mu.Unlock()
	if p.onSend != nil {
		p.onSend(ctx)
	}
	if progress != nil {
		progress(core.StreamProgress{TextTail: "partial"})
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.queue) == 0 {
		return core.Response{}, &core.APIError{Code: core.CodeTransportUnknown}
	}
	r := p.queue[0]
	p.queue = p.queue[1:]
	return r.resp, r.err
}

func (p *fakeProvider) RunningCostMicrousd(core.StreamProgress) *int64 {
	v := int64(7)
	return &v
}

func (p *fakeProvider) UsageProblem(core.QuotedRequest, core.Response) *string { return p.usageBad }

func (p *fakeProvider) DefinitiveRejection(err error) bool {
	var ae *core.APIError
	if !errors.As(err, &ae) {
		return false
	}
	return anthropic.DefinitiveRejection(ae)
}

func (p *fakeProvider) InvalidContentReason(r core.Response, d *core.State) *string {
	if p.contentBad != nil {
		return p.contentBad
	}
	if reason, bad := anthropic.InvalidContentReason(r, d, testModel); bad {
		return &reason
	}
	return nil
}

func (p *fakeProvider) CheckpointMatchesModel(s *core.State) bool {
	return anthropic.CheckpointMatchesModel(s, testModel)
}

const baseSeed = `
INSERT INTO projects(id,path,label,created_at) VALUES('p','/test','p','2026-01-01T00:00:00.000Z');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('b','p','bot','claude-api','fake','2026-01-01T00:00:00.000Z');
INSERT INTO runs(id,bot_id,state,started_at) VALUES('r','b','running','2026-01-01T00:00:00.000Z');
INSERT INTO conversations(id,bot_id,created_at) VALUES('c','b','2026-01-01T00:00:00.000Z');
INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES('t','c','r','web','in_flight','ok','2026-01-01T00:00:00.000Z');
INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES('t2','c','r','web','queued','ok','2026-01-01T00:00:01.000Z');
`

func newClock() ports.Clock { return portstest.NewFakeClock(1_700_000_000_000) }

func testIdentity() AdapterIdentity {
	return AdapterIdentity{SessionID: "s", BotID: "b", RunID: "r", TurnID: "t", Generation: 1}
}

func testLimits() Limits {
	return Limits{MaxCheckpointBytes: 1 << 20, MaxTurnMicrousd: 1_000_000, MaxRequestsPerHour: 100}
}

func testHTTP() HTTPConfig {
	return HTTPConfig{Endpoint: "https://api.example.invalid/v1/messages", Key: FixedKey("fixture-not-a-real-key"), MaxResponseBytes: 1 << 20}
}

type adapterFixture struct {
	t       *testing.T
	store   *db.CoreStore
	prov    *fakeProvider
	adapter *Adapter
	tools   *fakeTools
}

func newAdapterFixture(t *testing.T) *adapterFixture {
	t.Helper()
	return newAdapterFixtureWith(t, newFakeProvider(), testLimits())
}

func newAdapterFixtureWith(t *testing.T, prov *fakeProvider, limits Limits) *adapterFixture {
	t.Helper()
	store, _ := testdb.ShadowStore(t, baseSeed)
	tools := &fakeTools{}
	a, err := New(context.Background(), store, newClock(), testIdentity(), prov, "sys", limits, testHTTP(), tools)
	if err != nil {
		t.Fatal(err)
	}
	return &adapterFixture{t: t, store: store, prov: prov, adapter: a, tools: tools}
}

func (f *adapterFixture) query(query string, args ...any) []map[string]any {
	f.t.Helper()
	var out []map[string]any
	err := f.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(context.Background(), query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		cols, _ := rows.Columns()
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				return err
			}
			row := map[string]any{}
			for i, c := range cols {
				row[c] = vals[i]
			}
			out = append(out, row)
		}
		return rows.Err()
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *adapterFixture) count(query string, args ...any) int64 {
	f.t.Helper()
	rows := f.query(query, args...)
	if len(rows) == 0 {
		return 0
	}
	for _, v := range rows[0] {
		n, _ := v.(int64)
		return n
	}
	return 0
}

func (f *adapterFixture) exec(query string, args ...any) {
	f.t.Helper()
	err := f.store.Write(context.Background(), func(q db.CoreConn) error {
		_, err := q.ExecContext(context.Background(), query, args...)
		return err
	})
	if err != nil {
		f.t.Fatal(err)
	}
}
