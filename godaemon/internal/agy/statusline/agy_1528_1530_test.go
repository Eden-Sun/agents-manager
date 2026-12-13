package statusline

import "testing"

func TestAWaitingSubagentIsAPendingConfirmation(t *testing.T) {
	for payload, pending := range map[string]bool{
		`{"agent_state":"working","tool_confirmation_pending":true,"subagents":[{"name":"w1","status":"waiting"}]}`:             true,
		`{"agent_state":"working","tool_confirmation_pending":false,"subagents":[{"status":"running"},{"status":" Waiting "}]}`: true,
		`{"agent_state":"working","subagents":[{"status":"waiting"}]}`:                                                          true,
		`{"agent_state":"working","toolConfirmationPending":true}`:                                                              true,
		`{"agent_state":"working","tool_confirmation_pending":false,"subagents":[{"status":"running"}]}`:                        false,
		`{"agent_state":"idle","subagents":[]}`:                                                                                 false,
		`{"agent_state":"idle","subagents":"waiting"}`:                                                                          false,
		`{"agent_state":"idle","subagents":[{"status":1},"waiting",null]}`:                                                      false,
	} {
		if got := ConfirmationPending(value(t, payload)); got != pending {
			t.Fatalf("%s: %v", payload, got)
		}
		raw, ok := StatusJSONFromStatusline(value(t, payload), nil, nil, 100)
		if !ok {
			t.Fatal(payload)
		}
		expect := "false"
		if pending {
			expect = "true"
		}
		want(t, raw, expect, "tool_confirmation_pending")
	}
}

func TestA1530PercentAgainstTheCompactionCeilingIsKeptBesideTheRawWindow(t *testing.T) {
	payload := `{"agent_state":"idle","context_window":{"total_input_tokens":150000,"context_window_size":1048576,"used_percentage":42,"remaining_percentage":58}}`
	raw, ok := StatusJSONFromStatusline(value(t, payload), nil, nil, 400_000)
	if !ok {
		t.Fatal("no status")
	}
	want(t, raw, "42.0", "context_window", "used_percentage")
	want(t, raw, "58.0", "context_window", "remaining_percentage")
	want(t, raw, "1048576", "context_window", "context_window_size")
	want(t, raw, "150000", "context_window", "total_input_tokens")

	fresh := `{"agent_state":"idle","context_window":{"total_input_tokens":0,"context_window_size":1048576,"used_percentage":0,"remaining_percentage":100}}`
	raw, ok = StatusJSONFromStatusline(value(t, fresh), nil, nil, 400_000)
	if !ok {
		t.Fatal("no status")
	}
	want(t, raw, "0.0", "context_window", "used_percentage")
	want(t, raw, "1048576", "context_window", "context_window_size")
}

func TestACompactionKeepsTheCeilingTheLastPercentWasMeasuredAgainst(t *testing.T) {
	before := `{"_agm_statusline":true,"context_window":{"total_input_tokens":150000,"context_window_size":1048576,"used_percentage":42}}`
	next, ok := CompactedStatusJSON(&before, 23000, 1_048_576)
	if !ok {
		t.Fatal("compaction applies")
	}
	want(t, next, "23000", "context_window", "total_input_tokens")
	want(t, next, "1048576", "context_window", "context_window_size")
	want(t, next, "6.4", "context_window", "used_percentage")

	legacy := `{"_agm_statusline":true,"context_window":{"total_input_tokens":403489,"context_window_size":1048576,"used_percentage":38.5}}`
	next, ok = CompactedStatusJSON(&legacy, 23000, 1_048_576)
	if !ok {
		t.Fatal("compaction applies")
	}
	want(t, next, "2.2", "context_window", "used_percentage")
}
