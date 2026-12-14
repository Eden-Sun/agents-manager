package voice

import (
	"sync"
	"time"
)

const ResultTTL = 120 * time.Second

type Transcript struct {
	RequestID string `json:"request_id"`
	Text      string `json:"text"`
	Model     string `json:"model,omitempty"`
}

type Result struct {
	Transcript Transcript
	Err        error
}

type cached struct {
	fingerprint Fingerprint
	expires     time.Time
	outcome     Result
}

type activeSlot struct {
	id          string
	fingerprint Fingerprint
}

type Runtime struct {
	Now     func() time.Time
	uploads chan struct{}
	mu      sync.Mutex
	active  *activeSlot
	results map[string]cached
}

func NewRuntime() *Runtime {
	return &Runtime{Now: time.Now, uploads: make(chan struct{}, 1), results: map[string]cached{}}
}

func (r *Runtime) TryUpload() (func(), bool) {
	select {
	case r.uploads <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-r.uploads }) }, true
	default:
		return nil, false
	}
}

func (r *Runtime) Replay(id string, fp Fingerprint) (Result, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.Now()
	for k, c := range r.results {
		if !c.expires.After(now) {
			delete(r.results, k)
		}
	}
	if c, ok := r.results[id]; ok {
		if c.fingerprint == fp {
			return c.outcome, true
		}
		return Result{Err: ErrIDConflict}, true
	}
	if r.active != nil && r.active.id == id {
		if r.active.fingerprint == fp {
			return Result{Err: ErrInProgress}, true
		}
		return Result{Err: ErrIDConflict}, true
	}
	return Result{}, false
}

type Active struct {
	rt          *Runtime
	ID          string
	Fingerprint Fingerprint
	once        sync.Once
}

func (r *Runtime) Acquire(id string, fp Fingerprint) (*Active, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active != nil {
		return nil, ErrBusy
	}
	r.active = &activeSlot{id, fp}
	return &Active{rt: r, ID: id, Fingerprint: fp}, nil
}

func (a *Active) Release() {
	a.once.Do(func() {
		a.rt.mu.Lock()
		a.rt.active = nil
		a.rt.mu.Unlock()
	})
}

func (a *Active) Cache(outcome Result, done <-chan struct{}) {
	expiry := a.rt.Now().Add(ResultTTL)
	a.rt.mu.Lock()
	a.rt.results[a.ID] = cached{a.Fingerprint, expiry, outcome}
	a.rt.mu.Unlock()
	go func() {
		t := time.NewTimer(time.Until(expiry))
		defer t.Stop()
		select {
		case <-t.C:
		case <-done:
		}
		a.rt.mu.Lock()
		delete(a.rt.results, a.ID)
		a.rt.mu.Unlock()
	}()
}

func (a *Active) CachedFor() (Result, bool) {
	a.rt.mu.Lock()
	defer a.rt.mu.Unlock()
	c, ok := a.rt.results[a.ID]
	if !ok || !c.expires.After(a.rt.Now()) {
		return Result{}, false
	}
	if c.fingerprint == a.Fingerprint {
		return c.outcome, true
	}
	return Result{Err: ErrIDConflict}, true
}
