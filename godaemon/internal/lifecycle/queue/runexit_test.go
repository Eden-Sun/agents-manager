package queue

import (
	"context"
	"slices"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func exit(e *env) (RunExit, *ExitProof) {
	return e.s.MarkRunExited(context.Background(), "r", "pane exited")
}

func inFlight(e *env) {
	e.exec("INSERT INTO turns (id, conversation_id, run_id, origin, status, delivery, created_at) VALUES ('f','c','r','web','in_flight','ok','t')")
}

func runState(e *env) string { return e.scalar("SELECT state FROM runs WHERE id='r'") }

func TestTheExitSaysWhichStateItLeft(t *testing.T) {
	e := newEnv(t)
	got, proof := exit(e)
	if got != ExitRecorded || proof == nil || proof.FromStopping || runState(e) != "exited" {
		t.Fatal(got, proof)
	}
	if ended := e.scalar("SELECT ended_at FROM runs WHERE id='r'"); ended == "" || ended > proof.At {
		t.Fatal(ended, proof.At)
	}
	if e.scalar("SELECT exit_reason FROM runs WHERE id='r'") != "pane exited" || !slices.Equal(e.f.unwatched, []string{"local/pane"}) {
		t.Fatal("cleanup")
	}
	if got, proof := exit(e); got != ExitAlreadyEnded || proof != nil {
		t.Fatal(got)
	}

	e = newEnv(t)
	e.exec("UPDATE runs SET state='stopping'")
	if got, proof := exit(e); got != ExitRecorded || !proof.FromStopping {
		t.Fatal(got)
	}

	e = newEnv(t)
	e.s.afterExitRead = func(ports.RunID) { e.exec("UPDATE runs SET state='stopping'") }
	if got, proof := exit(e); got != ExitRecorded || !proof.FromStopping {
		t.Fatal(got)
	}
}

func TestAPaneExitThatLostTheRaceToAUserStopLeavesTheCleanupToTheStop(t *testing.T) {
	e := newEnv(t)
	inFlight(e)
	e.exec("UPDATE runs SET state='stopping'")
	e.s.afterExitRead = func(ports.RunID) { e.exec("UPDATE runs SET state='stopped'") }
	if got, proof := exit(e); got != ExitAlreadyEnded || proof != nil || runState(e) != "stopped" {
		t.Fatal(got)
	}
	e.expect("f", "in_flight/ok/r")
	e.expect("q", "queued/pending/-")
	if len(e.f.unwatched) != 0 || len(e.f.settles) != 0 {
		t.Fatal("cleanup done")
	}
}

func TestARunExitThatCannotBeRecordedLeavesItsWorkAlone(t *testing.T) {
	e := newEnv(t)
	inFlight(e)
	e.exec("CREATE TRIGGER refuse BEFORE UPDATE OF state ON runs WHEN NEW.state='exited' BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END")
	if got, proof := exit(e); got != ExitNotRecorded || proof != nil || runState(e) != "running" {
		t.Fatal(got)
	}
	e.expect("f", "in_flight/ok/r")
	e.expect("q", "queued/pending/-")
	if len(e.f.unwatched) != 0 || !slices.Equal(e.f.settles, []string{"r:running"}) {
		t.Fatal(e.f.settles)
	}
	e.exec("DROP TRIGGER refuse")
	if got, _ := exit(e); got != ExitRecorded {
		t.Fatal(got)
	}
	e.expect("f", "failed/ok/r")
	e.expect("q", "failed/failed/-")
	if e.scalar("SELECT COUNT(*) FROM messages WHERE turn_id='q'") != "1" || len(e.f.unwatched) != 1 {
		t.Fatal("once")
	}
}

func TestARunExitWhoseInFlightTurnCannotBeClosedOwesIt(t *testing.T) {
	e := newEnv(t)
	inFlight(e)
	e.f.failErr = errBoom
	if got, _ := exit(e); got != ExitTurnOwed || runState(e) != "exited" {
		t.Fatal(got)
	}
	e.expect("f", "in_flight/ok/r")
	e.expect("q", "failed/failed/-")
	if len(e.f.unwatched) != 1 {
		t.Fatal("watcher")
	}
}

func TestARunExitWhoseHostCannotBeReadLeavesTheWatcher(t *testing.T) {
	e := newEnv(t)
	e.exec("ALTER TABLE projects RENAME TO projects_unreadable")
	if got, _ := exit(e); got != ExitNotRecorded {
		t.Fatal(got)
	}
	if len(e.f.unwatched) != 0 || runState(e) != "running" {
		t.Fatal("torn down")
	}
}

func TestOnlyTheExitThatWroteExitedReportsItsProof(t *testing.T) {
	e := newEnv(t)
	_, proof := exit(e)
	if !slices.Equal(e.f.exited, []string{"r:pane exited:live:" + proof.At}) {
		t.Fatal(e.f.exited)
	}
	exit(e)
	if len(e.f.exited) != 1 {
		t.Fatal("an exit that found the run already ended must not report", e.f.exited)
	}

	e = newEnv(t)
	e.exec("UPDATE runs SET state='stopping'")
	_, proof = exit(e)
	if !slices.Equal(e.f.exited, []string{"r:pane exited:stopping:" + proof.At}) {
		t.Fatal(e.f.exited)
	}

	e = newEnv(t)
	e.exec("CREATE TRIGGER refuse BEFORE UPDATE OF state ON runs WHEN NEW.state='exited' BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END")
	exit(e)
	if len(e.f.exited) != 0 {
		t.Fatal("an exit that was not recorded must not report", e.f.exited)
	}
}
