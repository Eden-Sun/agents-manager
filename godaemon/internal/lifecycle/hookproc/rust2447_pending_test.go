package hookproc

import "testing"

func TestACodexTurnClearsTheLimitOnItsOwnAccountOnly(t *testing.T) {
	t.Skip("#2447 待移植：daemon/src/lifecycle_tests/hookrecv/codex_limit_clear_tests.rs")
}

func TestAnApiStopFailureWithAConnectionLostLineQueuesAContinueNudge(t *testing.T) {
	t.Skip("#2447 待移植：daemon/src/lifecycle_tests/hookrecv/api_error_stop_failure_tests.rs")
}

func TestAStopFailureWithoutAnErrorLineIsNotNudged(t *testing.T) {
	t.Skip("#2447 待移植：daemon/src/lifecycle_tests/hookrecv/api_error_stop_failure_tests.rs")
}

func TestAQuotaStopFailureIsNotNudged(t *testing.T) {
	t.Skip("#2447 待移植：daemon/src/lifecycle_tests/hookrecv/api_error_stop_failure_tests.rs")
}

func TestANewUserTurnInTheWindowCancelsTheNudge(t *testing.T) {
	t.Skip("#2447 待移植：daemon/src/lifecycle_tests/hookrecv/api_error_stop_failure_tests.rs")
}

func TestCodexPreToolFailureIsLoggedFromStopAndLegacyNotify(t *testing.T) {
	t.Skip("#2447 待移植：daemon/src/lifecycle_tests/hookrecv/codex_stop_delivery_tests.rs")
}

func TestCodexProcessSingleCompletionOrderLegacyThenStop(t *testing.T) {
	t.Skip("#2447 待移植：daemon/src/lifecycle_tests/hookrecv/codex_stop_delivery_tests.rs")
}

func TestCodexProcessSingleCompletionOrderStopThenLegacy(t *testing.T) {
	t.Skip("#2447 待移植：daemon/src/lifecycle_tests/hookrecv/codex_stop_delivery_tests.rs")
}

func TestTheSameHookSentTwiceDoesNotBecomeTwoEvents(t *testing.T) {
	t.Skip("#2447 待移植：daemon/src/lifecycle_tests/hookrecv/durable_handoff_tests.rs")
}

func TestTwoDifferentHooksAreBothAccepted(t *testing.T) {
	t.Skip("#2447 待移植：daemon/src/lifecycle_tests/hookrecv/durable_handoff_tests.rs")
}

func TestAnAcceptedHookSurvivesARestartBeforeItIsProcessed(t *testing.T) {
	t.Skip("#2447 待移植：daemon/src/lifecycle_tests/hookrecv/durable_handoff_tests.rs")
}
