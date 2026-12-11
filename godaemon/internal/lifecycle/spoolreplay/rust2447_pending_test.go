package spoolreplay

import "testing"

func TestRemoteSpoolScannerExitsOnShutdownInsteadOfWaitingForItsNextPoll(t *testing.T) {
	t.Skip("#2447 待移植：daemon/src/lifecycle_tests/hookrecv/drain_tests.rs")
}

func TestRemoteSpoolRetryJoinsOnShutdownWhileWaitingToRetry(t *testing.T) {
	t.Skip("#2447 待移植：daemon/src/lifecycle_tests/hookrecv/drain_tests.rs")
}

func TestALeftoverClaimFileIsFoldedInOnTheNextRound(t *testing.T) {
	t.Skip("#2447 待移植：daemon/src/lifecycle_tests/hookrecv/spool_claim_window_tests.rs")
}

func TestALeftoverReplayingFileWithNoNewSpoolIsStillReplayed(t *testing.T) {
	t.Skip("#2447 待移植：daemon/src/lifecycle_tests/hookrecv/host_unreadable_replay_tests.rs")
}

func TestALeftoverReplayingWithATornUtf8TailIsMergedNotOverwritten(t *testing.T) {
	t.Skip("#2447 待移植：daemon/src/lifecycle_tests/hookrecv/host_unreadable_replay_tests.rs")
}
