package surveywatch

import (
	"context"
	"fmt"
	"reflect"
	"runtime/debug"
	"sort"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	Sweep        = 10 * time.Second
	MenuSweep    = 60 * time.Second
	MenuMaxReads = 8
	MenuMaxKeys  = 256
)

type Ports struct {
	ActiveRuns          func(ctx context.Context) ([]db.Run, error)
	ObserveClaudeMenu   func(ctx context.Context, run *db.Run, active []string) (bool, error)
	ForgetPaused        func(ctx context.Context, runs []db.Run)
	ForgetDangerousRm   func(ctx context.Context, runs []db.Run)
	ReblockIfPrompt     func(ctx context.Context, run db.Run) (bool, error)
	SettleStaleWorking  func(ctx context.Context, run db.Run) (bool, error)
	TryBotLock          func(botID string) (unlock func(), ok bool)
	AcceptResumeMenu    func(ctx context.Context, run db.Run) (bool, error)
	BotStatusChanged    func(ctx context.Context, botID string)
	ScheduleFlushQueued func(botID string)
	DangerousRmOpen     func(runID string) bool
	DismissSurvey       func(ctx context.Context, run db.Run)
	ObserveLimitMenu    func(ctx context.Context, run db.Run)
	ObserveDangerousRm  func(ctx context.Context, run db.Run)
	SessionPausedForced func(runID string) bool
	ObserveSessionPause func(ctx context.Context, run db.Run)
	ObserveCodexMigrate func(ctx context.Context, run db.Run)
	ObserveBlocked      func(ctx context.Context, run db.Run)
	ObserveCodexAsk     func(ctx context.Context, run db.Run)
	SettleFalseBlocked  func(ctx context.Context, run db.Run) (bool, error)
}

type slot struct {
	mu    sync.Mutex
	refs  int
	last  time.Time
	valid bool
}

type MenuSchedule struct {
	mu     sync.Mutex
	cursor *string
	keys   map[string]*slot
	now    func() time.Time
}

func NewMenuSchedule() *MenuSchedule {
	return &MenuSchedule{keys: map[string]*slot{}, now: time.Now}
}

func (m *MenuSchedule) acquire(key string) *slot {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.keys[key]; ok {
		s.refs++
		return s
	}
	for k, s := range m.keys {
		if s.refs != 0 {
			continue
		}
		if !s.mu.TryLock() {
			continue
		}
		stale := !s.valid || m.now().Sub(s.last) >= MenuSweep
		s.mu.Unlock()
		if stale {
			delete(m.keys, k)
		}
	}
	if len(m.keys) >= MenuMaxKeys {
		return nil
	}
	s := &slot{refs: 1}
	m.keys[key] = s
	return s
}

func (m *MenuSchedule) release(key string, s *slot, forget bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s.refs--
	if forget && s.refs == 0 && m.keys[key] == s {
		delete(m.keys, key)
	}
}

func (m *MenuSchedule) setCursor(id string) {
	m.mu.Lock()
	m.cursor = &id
	m.mu.Unlock()
}

func (m *MenuSchedule) start(runs []db.Run) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cursor == nil {
		return 0
	}
	last := *m.cursor
	return sort.Search(len(runs), func(i int) bool { return runs[i].ID > last })
}

type Watcher struct {
	p    Ports
	menu *MenuSchedule
}

func New(p Ports) (*Watcher, error) {
	v := reflect.ValueOf(p)
	for i := 0; i < v.NumField(); i++ {
		if v.Field(i).IsNil() {
			return nil, fmt.Errorf("surveywatch: Ports.%s 沒有接上", v.Type().Field(i).Name)
		}
	}
	return &Watcher{p: p, menu: NewMenuSchedule()}, nil
}

func (w *Watcher) Run(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	var once sync.Once
	var crash any
	half := func(every time.Duration, tick func(context.Context)) {
		defer wg.Done()
		defer func() {
			if r := recover(); r != nil {
				once.Do(func() { crash = fmt.Sprintf("%v\n%s", r, debug.Stack()) })
				cancel()
			}
		}()
		w.loop(ctx, every, tick)
	}
	wg.Add(2)
	go half(MenuSweep, w.MenuTick)
	go half(Sweep, w.SurveyTick)
	wg.Wait()
	if crash != nil {
		panic(crash)
	}
}

func (w *Watcher) loop(ctx context.Context, every time.Duration, tick func(context.Context)) {
	t := time.NewTimer(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		tick(ctx)
		t.Reset(every)
	}
}

func menuEligible(status string) bool {
	return status == "idle" || status == "unknown" || status == "blocked"
}

func (w *Watcher) MenuTick(ctx context.Context) {
	runs, err := w.p.ActiveRuns(ctx)
	if err != nil {
		return
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].ID < runs[j].ID })
	active := make([]string, len(runs))
	for i, r := range runs {
		active[i] = r.ID
	}
	_, _ = w.p.ObserveClaudeMenu(ctx, nil, active)
	n := len(runs)
	start := w.menu.start(runs)
	reads := 0
	for i := 0; i < n; i++ {
		run := runs[(start+i)%n]
		w.menu.setCursor(run.ID)
		if !menuEligible(run.AgentStatus) {
			continue
		}
		s := w.menu.acquire(run.ID)
		if s == nil {
			continue
		}
		if !s.mu.TryLock() {
			w.menu.release(run.ID, s, false)
			continue
		}
		if s.valid && w.menu.now().Sub(s.last) < MenuSweep {
			s.mu.Unlock()
			w.menu.release(run.ID, s, false)
			continue
		}
		s.last, s.valid = w.menu.now(), true
		if ctx.Err() != nil {
			s.mu.Unlock()
			w.menu.release(run.ID, s, false)
			return
		}
		if w.observeMenu(ctx, run, active, s) {
			reads++
		}
		if reads >= MenuMaxReads {
			return
		}
	}
}

func (w *Watcher) observeMenu(ctx context.Context, run db.Run, active []string, s *slot) (read bool) {
	forget := false
	defer func() { w.menu.release(run.ID, s, forget) }()
	defer s.mu.Unlock()
	ok, err := w.p.ObserveClaudeMenu(ctx, &run, active)
	read = err != nil || ok
	forget = !read
	return read
}

func (w *Watcher) SurveyTick(ctx context.Context) {
	runs, _ := w.p.ActiveRuns(ctx)
	w.p.ForgetPaused(ctx, runs)
	w.p.ForgetDangerousRm(ctx, runs)
	for _, run := range runs {
		w.observeRun(ctx, run)
	}
}

func (w *Watcher) acceptResumeMenu(ctx context.Context, run db.Run) bool {
	unlock, ok := w.p.TryBotLock(run.BotID)
	if !ok {
		return false
	}
	defer unlock()
	if accepted, err := w.p.AcceptResumeMenu(ctx, run); err != nil || !accepted {
		return false
	}
	w.p.BotStatusChanged(ctx, run.BotID)
	w.p.ScheduleFlushQueued(run.BotID)
	return true
}

func (w *Watcher) observeRun(ctx context.Context, run db.Run) {
	st := run.AgentStatus
	if st != "blocked" {
		_, _ = w.p.ReblockIfPrompt(ctx, run)
	}
	if st == "working" || st == "unknown" {
		_, _ = w.p.SettleStaleWorking(ctx, run)
	}
	if st == "blocked" || st == "idle" || st == "unknown" {
		if w.acceptResumeMenu(ctx, run) {
			return
		}
	}
	if st != "working" {
		w.p.ObserveLimitMenu(ctx, run)
	}
	if st == "blocked" || st == "idle" || w.p.DangerousRmOpen(run.ID) {
		w.p.DismissSurvey(ctx, run)
		w.p.ObserveDangerousRm(ctx, run)
	}
	if st == "idle" || w.p.SessionPausedForced(run.ID) {
		w.p.ObserveSessionPause(ctx, run)
	}
	w.p.ObserveCodexMigrate(ctx, run)
	if st == "blocked" {
		w.p.ObserveBlocked(ctx, run)
		w.p.ObserveCodexAsk(ctx, run)
		_, _ = w.p.SettleFalseBlocked(ctx, run)
	}
}
