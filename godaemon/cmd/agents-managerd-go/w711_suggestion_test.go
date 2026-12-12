package main

import (
	"context"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"net/http"
	"slices"
	"testing"
)

func TestWiredSuggestionAcceptsOnlyTheCurrentSentenceAndRun(t *testing.T) {
	w, _ := l49World(t, l49Ops["suggestion"])
	h := w7Handler(t, w.core)
	call := func(id, run, text string) (int, map[string]any) {
		result := w7Call(h, http.MethodPost, "/api/bots/b/suggestion/accept",
			`{"suggestion":`+jsonString(t, text)+`,"expect_run_id":`+jsonString(t, run)+`,"client_request_id":`+jsonString(t, id)+`}`)
		return result.Code, w7JSON(t, result, result.Code)
	}

	l12Exec(t, w.core, "INSERT INTO runs(id,bot_id,state,agent_status,started_at,ended_at) VALUES('old-run','b','stopped','idle','2000-01-01T00:00:00Z','2000-01-01T00:01:00Z')")
	code, stale := call("stale-run", "old-run", "run the tests")
	if code != http.StatusConflict || stale["reason"] != "run mismatch" || stale["run_id"] != "r" || stale["sent"] != false {
		t.Errorf("stale run = %d %v", code, stale)
	}
	code, changed := call("stale-text", "r", "old suggestion")
	if code != http.StatusConflict || changed["reason"] != "suggestion_changed" || changed["suggestion"] != "run the tests" || changed["sent"] != false {
		t.Errorf("stale suggestion = %d %v", code, changed)
	}
	sent, keys, _ := l49Pressed(w)
	if len(sent) != 0 || len(keys) != 0 {
		t.Fatalf("stale requests touched pane: sent=%q keys=%q", sent, keys)
	}
	code, body := call("accept", "r", "run the tests")
	if code != http.StatusOK {
		t.Fatalf("accept = %d %v", code, body)
	}
	l12Stop(t, w)
	sent, keys, _ = l49Pressed(w)
	if !slices.Equal(sent, []string{"run the tests"}) || !slices.Equal(keys, []string{"tab", "enter"}) {
		t.Fatalf("accept sent=%q keys=%q", sent, keys)
	}
	l12Want(t, "submitted turn", l12Rows(t, w.core, "SELECT client_request_id||' '||prompt_text FROM turns"), "accept run the tests")
}

func TestWiredRunSweepClearsEndedSuggestionsAndComposerWarnings(t *testing.T) {
	w := l12Core(t, "INSERT INTO runs(id,bot_id,state,agent_status,started_at,ended_at) VALUES('ended','b','stopped','idle','2000-01-01T00:00:00Z','2000-01-01T00:01:00Z');")
	suggestions, warnings := w.api.suggest.store, w.api.recheck.warnings
	for _, id := range []string{"r", "ended"} {
		suggestions.Set(id, l9Str(id+" suggestion"))
		warnings.MarkComposerWarning(ports.RunID(id))
	}
	w.retainRunState(context.Background(), []string{"r"})
	if _, ok := suggestions.Of("ended"); ok || warnings.ComposerWarning("ended") {
		t.Fatal("ended run's suggestion or composer warning survived")
	}
	if got, ok := suggestions.Of("r"); !ok || got != "r suggestion" || !warnings.ComposerWarning("r") {
		t.Fatal("active run lost its suggestion or composer warning")
	}
}
