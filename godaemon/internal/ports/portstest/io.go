package portstest

import (
	"context"
	"database/sql"
	"io/fs"
	"sync"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type FakeDBContext struct {
	conn   *sql.DB
	shadow bool
	mode   ports.Mode
}

func NewFakeDBContext(conn *sql.DB) *FakeDBContext {
	return &FakeDBContext{conn: conn, shadow: true, mode: ports.ModeReplay}
}

func (d *FakeDBContext) PortMode() ports.Mode {
	if d.mode == "" {
		return ports.ModeReplay
	}
	return d.mode
}

func (d *FakeDBContext) DB() *sql.DB    { return d.conn }
func (d *FakeDBContext) IsShadow() bool { return d.shadow }

type FakeBotLock struct {
	mu     sync.Mutex
	locks  map[ports.BotID]chan struct{}
	counts map[ports.BotID]int
}

func NewFakeBotLock() *FakeBotLock {
	return &FakeBotLock{
		locks:  make(map[ports.BotID]chan struct{}),
		counts: make(map[ports.BotID]int),
	}
}

func (l *FakeBotLock) PortMode() ports.Mode { return ports.ModeReplay }

type fakeBotLockGuard struct {
	bot  ports.BotID
	ch   chan struct{}
	held atomic.Bool
	once sync.Once
}

func (g *fakeBotLockGuard) BotID() ports.BotID { return g.bot }
func (g *fakeBotLockGuard) Held() bool         { return g.held.Load() }

func (g *fakeBotLockGuard) Unlock() {
	g.once.Do(func() {
		g.held.Store(false)
		<-g.ch
	})
}

func (l *FakeBotLock) channel(bot ports.BotID) chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.locks == nil {
		l.locks = make(map[ports.BotID]chan struct{})
		l.counts = make(map[ports.BotID]int)
	}
	ch, ok := l.locks[bot]
	if !ok {
		ch = make(chan struct{}, 1)
		l.locks[bot] = ch
	}
	return ch
}

func (l *FakeBotLock) granted(bot ports.BotID, ch chan struct{}) ports.BotLockGuard {
	l.mu.Lock()
	l.counts[bot]++
	l.mu.Unlock()
	g := &fakeBotLockGuard{bot: bot, ch: ch}
	g.held.Store(true)
	return g
}

func (l *FakeBotLock) LockBot(ctx context.Context, bot ports.BotID) (ports.BotLockGuard, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	ch := l.channel(bot)
	select {
	case ch <- struct{}{}:
		return l.granted(bot, ch), nil
	case <-ctx.Done():
		return nil, ctxErr(ctx)
	}
}

func (l *FakeBotLock) TryLockBot(bot ports.BotID) (ports.BotLockGuard, bool) {
	ch := l.channel(bot)
	select {
	case ch <- struct{}{}:
		return l.granted(bot, ch), true
	default:
		return nil, false
	}
}

func (l *FakeBotLock) LockBotsInOrder(ctx context.Context, ids []ports.BotID) (ports.BotLockSet, error) {
	return ports.AcquireBotLocksInOrder(ctx, l, ids)
}

type FakeConfigReader struct {
	mu       sync.Mutex
	path     string
	snapshot ports.ConfigSnapshot
	err      error
}

func NewFakeConfigReader(snap ports.ConfigSnapshot) *FakeConfigReader {
	return &FakeConfigReader{snapshot: snap}
}

func (c *FakeConfigReader) PortMode() ports.Mode { return ports.ModeReplay }

func (c *FakeConfigReader) Path() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.path
}

func (c *FakeConfigReader) SetPath(path string) {
	c.mu.Lock()
	c.path = path
	c.mu.Unlock()
}

func (c *FakeConfigReader) SetSnapshot(snap ports.ConfigSnapshot) {
	c.mu.Lock()
	c.snapshot = snap
	c.mu.Unlock()
}

func (c *FakeConfigReader) SetError(err error) {
	c.mu.Lock()
	c.err = err
	c.mu.Unlock()
}

func cloneStringMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func cloneAgentsConfig(a ports.AgentsConfig) ports.AgentsConfig {
	cp := a
	if len(a.FleetOperators) > 0 {
		cp.FleetOperators = append([]string(nil), a.FleetOperators...)
	}
	if len(a.Projects) > 0 {
		cp.Projects = make(map[string][]string, len(a.Projects))
		for k, v := range a.Projects {
			cp.Projects[k] = append([]string(nil), v...)
		}
	}
	return cp
}

func cloneIdentityInfo(id ports.IdentityInfo) ports.IdentityInfo {
	cp := id
	if id.Home != nil {
		h := *id.Home
		cp.Home = &h
	}
	cp.Env = cloneStringMap(id.Env)
	cp.Config = cloneStringMap(id.Config)
	return cp
}

func cloneHostCfgInfo(h ports.HostCfgInfo) ports.HostCfgInfo {
	cp := h
	cp.Env = cloneStringMap(h.Env)
	return cp
}

func (c *FakeConfigReader) Snapshot(ctx context.Context) (ports.ConfigSnapshot, error) {
	if err := ctxErr(ctx); err != nil {
		return ports.ConfigSnapshot{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return ports.ConfigSnapshot{}, c.err
	}
	cp := c.snapshot
	cp.FleetOperators = append([]string(nil), c.snapshot.FleetOperators...)
	if len(c.snapshot.Identities) > 0 {
		cp.Identities = make([]ports.IdentityInfo, len(c.snapshot.Identities))
		for i, id := range c.snapshot.Identities {
			cp.Identities[i] = cloneIdentityInfo(id)
		}
	}
	if len(c.snapshot.Hosts) > 0 {
		cp.Hosts = make([]ports.HostCfgInfo, len(c.snapshot.Hosts))
		for i, h := range c.snapshot.Hosts {
			cp.Hosts[i] = cloneHostCfgInfo(h)
		}
	}
	cp.ProjectRules = cloneStringMap(c.snapshot.ProjectRules)
	cp.Agents = cloneAgentsConfig(c.snapshot.Agents)
	if len(c.snapshot.Judge.Projects) > 0 {
		cp.Judge.Projects = append([]string(nil), c.snapshot.Judge.Projects...)
	}
	return cp, nil
}

func (c *FakeConfigReader) AgentsFresh(ctx context.Context) (ports.AgentsConfig, error) {
	if err := ctxErr(ctx); err != nil {
		return ports.AgentsConfig{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return ports.AgentsConfig{}, c.err
	}
	return cloneAgentsConfig(c.snapshot.Agents), nil
}

func (c *FakeConfigReader) Identity(ctx context.Context, host ports.HostID, name string) (*ports.IdentityInfo, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return nil, c.err
	}
	var fallback *ports.IdentityInfo
	for _, id := range c.snapshot.Identities {
		if id.Name != name {
			continue
		}
		if id.Host == host {
			cp := cloneIdentityInfo(id)
			return &cp, nil
		}
		if id.Host == "" && fallback == nil {
			cp := cloneIdentityInfo(id)
			fallback = &cp
		}
	}
	return fallback, nil
}

func (c *FakeConfigReader) Host(ctx context.Context, name ports.HostID) (*ports.HostCfgInfo, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return nil, c.err
	}
	for _, h := range c.snapshot.Hosts {
		if h.Name == name {
			cp := cloneHostCfgInfo(h)
			return &cp, nil
		}
	}
	return nil, nil
}

func (l *FakeBotLock) Count(bot ports.BotID) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.counts[bot]
}

type FakeEventSink struct {
	mu            sync.Mutex
	log           *CallLog
	seq           atomic.Uint64
	events        []ports.EventEnvelope
	statusChanges []ports.BotID
	emitErr       error
	statusErr     error
}

func NewFakeEventSink(log *CallLog) *FakeEventSink {
	return &FakeEventSink{log: log}
}

func (s *FakeEventSink) PortMode() ports.Mode { return ports.ModeReplay }

func (s *FakeEventSink) Emit(ctx context.Context, event ports.EventEnvelope) (ports.EventSeq, error) {
	if err := ctxErr(ctx); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.emitErr != nil {
		return 0, s.emitErr
	}
	next := s.seq.Add(1)
	s.events = append(s.events, event)
	s.log.Record("event_sink", "emit", map[string]any{"kind": event.Kind, "seq": next})
	return next, nil
}

func (s *FakeEventSink) BotStatusChanged(ctx context.Context, bot ports.BotID) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.statusErr != nil {
		return s.statusErr
	}
	s.statusChanges = append(s.statusChanges, bot)
	s.log.Record("event_sink", "bot_status_changed", map[string]any{"bot_id": bot})
	return nil
}

func (s *FakeEventSink) CurrentSeq() ports.EventSeq {
	return s.seq.Load()
}

func (s *FakeEventSink) EventsSnapshot() []ports.EventEnvelope {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]ports.EventEnvelope(nil), s.events...)
}

func (s *FakeEventSink) StatusChangesSnapshot() []ports.BotID {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]ports.BotID(nil), s.statusChanges...)
}

type FakeTurnEvents struct {
	mu      sync.Mutex
	log     *CallLog
	events  []ports.TurnEvent
	changed []ports.TurnID
	err     error
}

func NewFakeTurnEvents(log *CallLog) *FakeTurnEvents {
	return &FakeTurnEvents{log: log}
}

func (t *FakeTurnEvents) PortMode() ports.Mode { return ports.ModeReplay }

func (t *FakeTurnEvents) Publish(ctx context.Context, event ports.TurnEvent) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.err != nil {
		return t.err
	}
	t.events = append(t.events, event)
	t.log.Record("turn_events", "publish", map[string]any{"kind": string(event.Kind), "bot_id": event.BotID})
	return nil
}

func (t *FakeTurnEvents) TurnChanged(ctx context.Context, turn ports.TurnID) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.err != nil {
		return t.err
	}
	t.changed = append(t.changed, turn)
	t.log.Record("turn_events", "turn_changed", map[string]any{"turn_id": turn})
	return nil
}

func (t *FakeTurnEvents) EventsSnapshot() []ports.TurnEvent {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]ports.TurnEvent(nil), t.events...)
}

func (t *FakeTurnEvents) ChangedSnapshot() []ports.TurnID {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]ports.TurnID(nil), t.changed...)
}

type FakeHostExecPort struct {
	mu          sync.Mutex
	log         *CallLog
	execResults map[string]ports.ExecResult
	files       map[string][]byte
	err         error
}

func NewFakeHostExecPort(log *CallLog) *FakeHostExecPort {
	return &FakeHostExecPort{
		log:         log,
		execResults: make(map[string]ports.ExecResult),
		files:       make(map[string][]byte),
	}
}

func (e *FakeHostExecPort) PortMode() ports.Mode { return ports.ModeReplay }

func (e *FakeHostExecPort) SetExecResult(cmd string, res ports.ExecResult) {
	e.mu.Lock()
	if e.execResults == nil {
		e.execResults = make(map[string]ports.ExecResult)
	}
	e.execResults[cmd] = res
	e.mu.Unlock()
}

func (e *FakeHostExecPort) Exec(ctx context.Context, fence ports.HostFence, cmd string, _ []byte) (ports.ExecResult, error) {
	if err := ctxErr(ctx); err != nil {
		return ports.ExecResult{}, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.log.Record("host_exec", "exec", map[string]any{"host": fence.HostID, "cmd": cmd})
	if e.err != nil {
		return ports.ExecResult{}, e.err
	}
	return e.execResults[cmd], nil
}

func (e *FakeHostExecPort) WritePrivateFile(ctx context.Context, fence ports.HostFence, path string, data []byte, _ fs.FileMode) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.log.Record("host_exec", "write_private_file", map[string]any{"host": fence.HostID, "path": path})
	if e.err != nil {
		return e.err
	}
	if e.files == nil {
		e.files = make(map[string][]byte)
	}
	e.files[fence.HostID+":"+path] = append([]byte(nil), data...)
	return nil
}

func (e *FakeHostExecPort) ReadFile(ctx context.Context, fence ports.HostFence, path string, maxBytes int64) ([]byte, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.log.Record("host_exec", "read_file", map[string]any{"host": fence.HostID, "path": path})
	if e.err != nil {
		return nil, e.err
	}
	raw, ok := e.files[fence.HostID+":"+path]
	if !ok {
		return nil, ports.NewPortError(ports.PortNotFound, path)
	}
	if maxBytes > 0 && int64(len(raw)) > maxBytes {
		raw = raw[:maxBytes]
	}
	return append([]byte(nil), raw...), nil
}

type FakeTranscriptAccess struct {
	mu          sync.Mutex
	local       map[string]string
	remote      map[string]ports.RemoteRollout
	transcripts map[string]ports.TranscriptChunk
	err         error
}

func NewFakeTranscriptAccess() *FakeTranscriptAccess {
	return &FakeTranscriptAccess{
		local:       make(map[string]string),
		remote:      make(map[string]ports.RemoteRollout),
		transcripts: make(map[string]ports.TranscriptChunk),
	}
}

func (a *FakeTranscriptAccess) PortMode() ports.Mode { return ports.ModeReplay }

func (a *FakeTranscriptAccess) SetLocal(bot ports.BotID, session ports.SessionID, path string) {
	a.mu.Lock()
	if a.local == nil {
		a.local = make(map[string]string)
	}
	a.local[bot+"/"+session] = path
	a.mu.Unlock()
}

func (a *FakeTranscriptAccess) SetTranscript(bot ports.BotID, kind string, session ports.SessionID, chunk ports.TranscriptChunk) {
	a.mu.Lock()
	if a.transcripts == nil {
		a.transcripts = make(map[string]ports.TranscriptChunk)
	}
	a.transcripts[bot+"/"+kind+"/"+session] = chunk
	a.mu.Unlock()
}

func (a *FakeTranscriptAccess) LocalCodexRolloutPath(ctx context.Context, bot ports.BotID, session ports.SessionID) (string, bool, error) {
	if err := ctxErr(ctx); err != nil {
		return "", false, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.err != nil {
		return "", false, a.err
	}
	p, ok := a.local[bot+"/"+session]
	return p, ok, nil
}

func (a *FakeTranscriptAccess) RemoteCodexRolloutRead(ctx context.Context, run ports.RunID, bot ports.BotID, session ports.SessionID, _ *uint64, _ uint64) (*ports.RemoteRollout, bool, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, false, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.err != nil {
		return nil, false, a.err
	}
	r, ok := a.remote[run+"/"+bot+"/"+session]
	if !ok {
		return nil, false, nil
	}
	cp := r
	return &cp, true, nil
}

func (a *FakeTranscriptAccess) ReadSessionTranscript(ctx context.Context, bot ports.BotID, kind string, session ports.SessionID, _ *uint64, _ uint64) (*ports.TranscriptChunk, bool, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, false, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.err != nil {
		return nil, false, a.err
	}
	c, ok := a.transcripts[bot+"/"+kind+"/"+session]
	if !ok {
		return nil, false, nil
	}
	cp := c
	return &cp, true, nil
}

type FakePaneProbe struct {
	mu              sync.Mutex
	dumps           map[ports.HostID]string
	portsByPID      map[int32][]uint16
	portsUnreadable bool
	err             error
}

func NewFakePaneProbe() *FakePaneProbe {
	return &FakePaneProbe{
		dumps:      make(map[ports.HostID]string),
		portsByPID: make(map[int32][]uint16),
	}
}

func (p *FakePaneProbe) PortMode() ports.Mode { return ports.ModeReplay }

func (p *FakePaneProbe) SetDump(host ports.HostID, dump string) {
	p.mu.Lock()
	if p.dumps == nil {
		p.dumps = make(map[ports.HostID]string)
	}
	p.dumps[host] = dump
	p.mu.Unlock()
}

func (p *FakePaneProbe) Dump(ctx context.Context, host ports.HostID) (string, error) {
	if err := ctxErr(ctx); err != nil {
		return "", err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err != nil {
		return "", p.err
	}
	return p.dumps[host], nil
}

func (p *FakePaneProbe) ShellTree(ctx context.Context, host ports.HostID, _ int32) (string, error) {
	return p.Dump(ctx, host)
}

func (p *FakePaneProbe) ListenPorts(ctx context.Context, _ ports.HostID, pids []int32) ([]uint16, bool, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, false, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err != nil {
		return nil, false, p.err
	}
	if p.portsUnreadable {
		return nil, false, nil
	}
	var out []uint16
	for _, pid := range pids {
		out = append(out, p.portsByPID[pid]...)
	}
	return out, true, nil
}

type FakeProcEnv struct {
	mu   sync.Mutex
	envs map[string]map[string]string
	err  error
}

func NewFakeProcEnv() *FakeProcEnv {
	return &FakeProcEnv{envs: make(map[string]map[string]string)}
}

func (p *FakeProcEnv) PortMode() ports.Mode { return ports.ModeReplay }

func (p *FakeProcEnv) ReadEnv(ctx context.Context, host ports.HostID, pid int32) (map[string]string, bool, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, false, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err != nil {
		return nil, false, p.err
	}
	k := host + "/" + string(rune(pid))
	m, ok := p.envs[k]
	if !ok {
		return nil, false, nil
	}
	out := make(map[string]string, len(m))
	for ek, ev := range m {
		out[ek] = ev
	}
	return out, true, nil
}

type FakeKindProbe struct {
	mu    sync.Mutex
	paths map[string]string
	err   error
}

func NewFakeKindProbe() *FakeKindProbe {
	return &FakeKindProbe{paths: make(map[string]string)}
}

func (k *FakeKindProbe) PortMode() ports.Mode { return ports.ModeReplay }

func (k *FakeKindProbe) SetPath(host ports.HostID, kind, binPath string) {
	k.mu.Lock()
	if k.paths == nil {
		k.paths = make(map[string]string)
	}
	k.paths[host+"/"+kind] = binPath
	k.mu.Unlock()
}

func (k *FakeKindProbe) ProbeKind(ctx context.Context, host ports.HostID, kind string) (*string, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.err != nil {
		return nil, k.err
	}
	v, ok := k.paths[host+"/"+kind]
	if !ok {
		return nil, nil
	}
	return &v, nil
}

type FakeCaptureParser struct {
	mu        sync.Mutex
	busy      bool
	input     bool
	reply     string
	hasReply  bool
	noise     bool
	act       string
	hasAct    bool
	onExtract func(screen string) (string, bool)
}

func (p *FakeCaptureParser) PortMode() ports.Mode { return ports.ModeReplay }

func (p *FakeCaptureParser) SetBusy(v bool) {
	p.mu.Lock()
	p.busy = v
	p.mu.Unlock()
}

func (p *FakeCaptureParser) StillBusy(string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.busy
}

func (p *FakeCaptureParser) AwaitsInput(string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.input
}

func (p *FakeCaptureParser) ExtractReply(screen string) (string, bool) {
	p.mu.Lock()
	fn := p.onExtract
	r, ok := p.reply, p.hasReply
	p.mu.Unlock()
	if fn != nil {
		return fn(screen)
	}
	return r, ok
}

func (p *FakeCaptureParser) NoiseLine(string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.noise
}

func (p *FakeCaptureParser) Activity(string) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.act, p.hasAct
}

type FakeQuotaAccess struct {
	mu        sync.Mutex
	log       *CallLog
	snapshots map[ports.QuotaKey]ports.QuotaSnapshot
	err       error
}

func NewFakeQuotaAccess(log *CallLog) *FakeQuotaAccess {
	return &FakeQuotaAccess{
		log:       log,
		snapshots: make(map[ports.QuotaKey]ports.QuotaSnapshot),
	}
}

func (q *FakeQuotaAccess) PortMode() ports.Mode { return ports.ModeReplay }

func (q *FakeQuotaAccess) ResolveKey(ctx context.Context, host, provider string, identity *string) (ports.QuotaKey, error) {
	if err := ctxErr(ctx); err != nil {
		return "", err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.err != nil {
		return "", q.err
	}
	base := provider
	if identity != nil && *identity != "" {
		base = provider + ":" + *identity
	}
	if host == "" || host == "local" {
		return base, nil
	}
	return host + "/" + base, nil
}

func (q *FakeQuotaAccess) Snapshot(ctx context.Context, key ports.QuotaKey) (*ports.QuotaSnapshot, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.err != nil {
		return nil, q.err
	}
	s, ok := q.snapshots[key]
	if !ok {
		return nil, nil
	}
	cp := s.Clone()
	return &cp, nil
}

func (q *FakeQuotaAccess) StoreSnapshot(ctx context.Context, key ports.QuotaKey, snapshot ports.QuotaSnapshot) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.err != nil {
		return q.err
	}
	if q.snapshots == nil {
		q.snapshots = make(map[ports.QuotaKey]ports.QuotaSnapshot)
	}
	q.snapshots[key] = snapshot.Clone()
	q.log.Record("quota", "store_snapshot", map[string]any{"key": key})
	return nil
}

func (q *FakeQuotaAccess) RecordLimitHit(ctx context.Context, key ports.QuotaKey, hit ports.LimitHit) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.err != nil {
		return q.err
	}
	if q.snapshots == nil {
		q.snapshots = make(map[ports.QuotaKey]ports.QuotaSnapshot)
	}
	s := q.snapshots[key]
	s.LimitHit = hit.Clone()
	q.snapshots[key] = s
	q.log.Record("quota", "record_limit_hit", map[string]any{"key": key, "message": hit.Message})
	return nil
}

func (q *FakeQuotaAccess) ClearLimit(ctx context.Context, key ports.QuotaKey) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.err != nil {
		return q.err
	}
	if s, ok := q.snapshots[key]; ok {
		s.LimitHit = nil
		q.snapshots[key] = s
	}
	q.log.Record("quota", "clear_limit", map[string]any{"key": key})
	return nil
}

type RecordedSystemMessage struct {
	BotID          ports.BotID
	Content        string
	IdempotencyKey *string
}

type FakeSystemMessageWriter struct {
	mu       sync.Mutex
	log      *CallLog
	messages []RecordedSystemMessage
	seen     map[string]bool
	err      error
}

func NewFakeSystemMessageWriter(log *CallLog) *FakeSystemMessageWriter {
	return &FakeSystemMessageWriter{log: log, seen: make(map[string]bool)}
}

func (w *FakeSystemMessageWriter) PortMode() ports.Mode { return ports.ModeReplay }

func (w *FakeSystemMessageWriter) AppendSystemMessage(ctx context.Context, bot ports.BotID, content string) error {
	return w.AppendSystemMessageIdempotent(ctx, bot, content, nil)
}

func (w *FakeSystemMessageWriter) AppendSystemMessageIdempotent(ctx context.Context, bot ports.BotID, content string, idempotencyKey *string) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return w.err
	}
	if idempotencyKey != nil && *idempotencyKey != "" {
		if w.seen == nil {
			w.seen = make(map[string]bool)
		}
		k := bot + "\x00" + *idempotencyKey
		if w.seen[k] {
			return nil
		}
		w.seen[k] = true
	}
	var keyCopy *string
	if idempotencyKey != nil {
		v := *idempotencyKey
		keyCopy = &v
	}
	w.messages = append(w.messages, RecordedSystemMessage{BotID: bot, Content: content, IdempotencyKey: keyCopy})
	w.log.Record("system_message", "append", map[string]any{"bot_id": bot})
	return nil
}

func (w *FakeSystemMessageWriter) MessagesSnapshot() []RecordedSystemMessage {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]RecordedSystemMessage(nil), w.messages...)
}

type FakeBgTasks struct {
	wg sync.WaitGroup
}

func (b *FakeBgTasks) PortMode() ports.Mode { return ports.ModeReplay }

func (b *FakeBgTasks) Go(ctx context.Context, _ string, fn func(context.Context)) {
	b.wg.Add(1)
	go func() {
		defer gosafe.Recover("portstest.FakeBgTasks.Go")
		defer b.wg.Done()
		fn(ctx)
	}()
}

func (b *FakeBgTasks) Wait() {
	b.wg.Wait()
}

type FakeRuntimeMeta struct {
	dir        string
	exe        string
	port       uint16
	boot       string
	instance   string
	isIsolated bool
	shutdownCh chan struct{}
	closeOnce  sync.Once
}

func NewFakeRuntimeMeta(dataDir string) *FakeRuntimeMeta {
	return &FakeRuntimeMeta{
		dir:        dataDir,
		exe:        "/fake/agents-managerd-go",
		port:       7791,
		boot:       "fake-boot",
		isIsolated: true,
		shutdownCh: make(chan struct{}),
	}
}

func (m *FakeRuntimeMeta) PortMode() ports.Mode { return ports.ModeReplay }
func (m *FakeRuntimeMeta) DataDir() string      { return m.dir }
func (m *FakeRuntimeMeta) BotDir(botID ports.BotID) (string, error) {
	return ports.BotDirUnder(m.dir, botID)
}
func (m *FakeRuntimeMeta) ExePath() string           { return m.exe }
func (m *FakeRuntimeMeta) ListenPort() uint16        { return m.port }
func (m *FakeRuntimeMeta) BootID() string            { return m.boot }
func (m *FakeRuntimeMeta) Instance() string          { return m.instance }
func (m *FakeRuntimeMeta) Isolated() bool            { return m.isIsolated }
func (m *FakeRuntimeMeta) Shutdown() <-chan struct{} { return m.shutdownCh }
func (m *FakeRuntimeMeta) TriggerShutdown()          { m.closeOnce.Do(func() { close(m.shutdownCh) }) }
