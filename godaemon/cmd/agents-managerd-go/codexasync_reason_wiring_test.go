package main

import "testing"

func TestTheBlockedReasonTrackerReadsTheSharedCodexAsyncObserver(t *testing.T) {
	c := shadowCore(t, nil)
	text := "codex 提問等你回答：是否保留舊檔"
	c.pending.codexAsync.SetReason("run-codex-async-wiring", &text)
	r, ok := c.prompts.reasons.Of("run-codex-async-wiring")
	if !ok || r.Code != "codex_async_question" || r.Text != text {
		t.Fatalf("the blocked reason tracker reads %+v %v, want the codex async question the observer wrote", r, ok)
	}
	c.pending.codexAsync.Forget("run-codex-async-wiring")
	if _, ok := c.prompts.reasons.Of("run-codex-async-wiring"); ok {
		t.Fatal("the tracker still reports the question after the observer forgot the run")
	}
}
