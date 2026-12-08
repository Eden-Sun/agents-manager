//go:build unix

package remotecargo

import (
	"errors"
	"syscall"
	"testing"
	"time"
)

func TestDeadlineZeroLimitNeverTimesOut(t *testing.T) {
	t.Parallel()
	d := newDeadline(0)
	d.arm()
	if err := d.stop(); err != nil {
		t.Fatalf("zero limit stopped: %v", err)
	}
}

func TestDeadlineClockStartsAtArmNotAtCreation(t *testing.T) {
	t.Parallel()
	d := newDeadline(60)
	time.Sleep(5 * time.Millisecond)
	if err := d.stop(); err != nil {
		t.Fatalf("unarmed deadline stopped: %v", err)
	}
	d.arm()
	d.at = time.Now().Add(-time.Second)
	var st stopped
	if err := d.stop(); !errors.As(err, &st) || !st.timedOut {
		t.Fatalf("expired deadline = %v", err)
	}
}

func TestDeadlineCapsTheLimitAtTwentyFourHours(t *testing.T) {
	t.Parallel()
	if got := newDeadline(1 << 40).limit; got != maxTimeoutSecs*time.Second {
		t.Fatalf("limit = %v", got)
	}
}

func TestDeadlineAbortIsAnInterruptNotATimeout(t *testing.T) {
	t.Parallel()
	d := newDeadline(0)
	d.abort()
	var st stopped
	if err := d.stop(); !errors.As(err, &st) || st.timedOut || st.sig != int(syscall.SIGTERM) {
		t.Fatalf("abort = %v", err)
	}
	if sig, ok := d.interrupted(); !ok || sig != int(syscall.SIGTERM) {
		t.Fatalf("interrupted = %d, %v", sig, ok)
	}
}

func TestDeadlineParentChangeCountsAsTermination(t *testing.T) {
	t.Parallel()
	d := newDeadline(0)
	d.parentPID = 42
	d.parentNow = func() int { return 1 }
	var st stopped
	if err := d.stop(); !errors.As(err, &st) || st.sig != int(syscall.SIGTERM) {
		t.Fatalf("orphaned helper must stop: %v", err)
	}
}

func TestDeadlineReceivedSignalIsReportedOnlyWhenWatching(t *testing.T) {
	t.Parallel()
	receivedSignal.Store(int32(syscall.SIGHUP))
	defer receivedSignal.Store(0)
	if err := newDeadline(0).stop(); err != nil {
		t.Fatalf("unwatched deadline must ignore signals: %v", err)
	}
	d := newDeadline(0).watchingSignals()
	if sig, ok := d.interrupted(); !ok || sig != int(syscall.SIGHUP) {
		t.Fatalf("watched signal = %d, %v", sig, ok)
	}
}
