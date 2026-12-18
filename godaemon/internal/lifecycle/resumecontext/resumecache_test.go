package resumecontext

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const realResumeStart = `{"session_id":"8431709e-1a7c-42c9-8932-11116dff50fe","transcript_path":"/x.jsonl","cwd":"/w","hook_event_name":"SessionStart","source":"resume","seconds_since_last_response":11001,"context_tokens":82060,"prompt_cache_likely_expired":true,"estimated_cache_write_usd":0.6565}`

func TestAResumeSessionStartCarriesTheCacheEstimate(t *testing.T) {
	entry, ok := ResumeCacheFromSessionStart(obj(t, realResumeStart), "8431709e-1a7c-42c9-8932-11116dff50fe", "2026-12-18T04:00:00Z")
	if !ok {
		t.Fatal("expected an entry")
	}
	raw, _ := serdejson.MarshalSortedString(entry)
	want := `{"at":"2026-12-18T04:00:00Z","context_tokens":82060,"estimated_cache_write_usd":0.6565,"likely_expired":true,"seconds_since_last_response":11001,"session_id":"8431709e-1a7c-42c9-8932-11116dff50fe","source":"resume"}`
	if raw != want {
		t.Fatalf("got %s", raw)
	}
	if _, ok := ResumeCacheFromSessionStart(obj(t, `{"hook_event_name":"SessionStart","source":"startup","session_id":"s"}`), "s", "t"); ok {
		t.Fatal("a fresh start has no estimate")
	}
	if _, ok := ResumeCacheFromSessionStart(obj(t, realResumeStart), "", "t"); ok {
		t.Fatal("no session, no entry")
	}
}

func TestTheEstimateSurvivesEmptyRedrawsAndLeavesWithRealUsage(t *testing.T) {
	prev := `{"session_id":"s1","_agm_resume_cache":{"session_id":"s1","likely_expired":true}}`
	idle := obj(t, `{"session_id":"s1","context_window":{"total_input_tokens":0,"current_usage":null,"used_percentage":null}}`)
	RetainResumeCache(idle, &prev)
	if _, ok := idle[ResumeCacheKey]; !ok {
		t.Fatal("an idle redraw keeps the estimate")
	}
	used := obj(t, `{"session_id":"s1","context_window":{"current_usage":{"input_tokens":5,"cache_read_input_tokens":80000}}}`)
	RetainResumeCache(used, &prev)
	if _, ok := used[ResumeCacheKey]; ok {
		t.Fatal("real usage replaces the estimate")
	}
	other := obj(t, `{"session_id":"s2"}`)
	RetainResumeCache(other, &prev)
	if _, ok := other[ResumeCacheKey]; ok {
		t.Fatal("another session drops the estimate")
	}
}
