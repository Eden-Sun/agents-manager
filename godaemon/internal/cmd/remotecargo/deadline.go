package remotecargo

import (
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const maxTimeoutSecs = 24 * 3600

type stopped struct {
	timedOut bool
	sig      int
}

func (s stopped) Error() string {
	if s.timedOut {
		return "remote Cargo exceeded its overall time limit"
	}
	return fmt.Sprintf("remote Cargo interrupted by signal %d", s.sig)
}

var receivedSignal atomic.Int32

type deadline struct {
	limit     time.Duration
	mu        sync.Mutex
	at        time.Time
	armed     bool
	aborted   atomic.Bool
	watch     bool
	parentPID int
	parentNow func() int
}

func newDeadline(limitSecs uint64) *deadline {
	d := &deadline{}
	if limitSecs > 0 {
		d.limit = time.Duration(min(limitSecs, maxTimeoutSecs)) * time.Second
	}
	return d
}

func (d *deadline) arm() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.armed = d.limit > 0
	d.at = time.Now().Add(d.limit)
}

func (d *deadline) abort() {
	d.aborted.Store(true)
}

func (d *deadline) watchingSignals() *deadline {
	d.watch = true
	d.parentPID = os.Getppid()
	d.parentNow = os.Getppid
	return d
}

func (d *deadline) stop() error {
	if d.aborted.Load() {
		return stopped{sig: int(syscall.SIGTERM)}
	}
	if d.parentNow != nil && d.parentNow() != d.parentPID {
		return stopped{sig: int(syscall.SIGTERM)}
	}
	if d.watch {
		if sig := receivedSignal.Load(); sig != 0 {
			return stopped{sig: int(sig)}
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.armed && !time.Now().Before(d.at) {
		return stopped{timedOut: true}
	}
	return nil
}

func (d *deadline) interrupted() (int, bool) {
	err := d.stop()
	if s, ok := err.(stopped); ok && !s.timedOut {
		return s.sig, true
	}
	return 0, false
}
