package cliupdate

import "sync"

type finishedSignal struct {
	mu sync.Mutex
	ch chan struct{}
}

func (f *finishedSignal) next() <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ch == nil {
		f.ch = make(chan struct{})
	}
	return f.ch
}

func (f *finishedSignal) fire() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ch != nil {
		close(f.ch)
		f.ch = nil
	}
}

func (s *Service) Finished() <-chan struct{} { return s.finished.next() }
