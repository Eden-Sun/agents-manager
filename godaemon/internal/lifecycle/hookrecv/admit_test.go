package hookrecv

import (
	"errors"
	"testing"
)

func stopHook(bot string) HookBody {
	return HookBody{BotID: bot, Provider: "claude", Payload: map[string]any{"hook_event_name": "Stop", "session_id": "sess-1", "prompt_id": "p1"}}
}

func TestAHookThatCannotBePersistedIsNotAnsweredWith200(t *testing.T) {
	if PersistStatus(errors.New("no table")) != 503 {
		t.Fatal("a hook that cannot be stored must not be answered 200")
	}
	if PersistStatus(nil) != 200 {
		t.Fatal("a stored hook is answered 200")
	}
}

func TestTheHookEndpointDoesNotRevealWhetherABotIDExists(t *testing.T) {
	live := BotAuth{Found: true, Kind: "claude", Token: "tok"}
	deleted := BotAuth{Found: true, Kind: "claude", Token: "tok", Deleted: true}
	cases := []struct {
		name  string
		bot   BotAuth
		token string
	}{
		{"live with a wrong token", live, "wrong"},
		{"deleted with a wrong token", deleted, "wrong"},
		{"deleted with no token", deleted, ""},
		{"no such bot", BotAuth{}, "wrong"},
	}
	first := AdmitHook(cases[0].bot, cases[0].token, "claude", stopHook("b"))
	for _, c := range cases {
		got := AdmitHook(c.bot, c.token, "claude", stopHook("b"))
		if got != first || got.Status != 401 {
			t.Fatal(c.name, got, first)
		}
	}
}

func TestAHookWithTheRightTokenForADeletedBotIsGone(t *testing.T) {
	got := AdmitHook(BotAuth{Found: true, Kind: "claude", Token: "tok", Deleted: true}, "tok", "claude", stopHook("b"))
	if got.Status != 410 || got.Route != RouteReject {
		t.Fatal(got)
	}
}

func TestAStatusLineHookIsNeverStored(t *testing.T) {
	body := HookBody{BotID: "b", Provider: "claude", Payload: map[string]any{"hook_event_name": "StatusLine", "status_line": "…"}}
	got := AdmitHook(BotAuth{Found: true, Kind: "claude", Token: "tok"}, "tok", "claude", body)
	if got.Status != 200 || got.Route != RouteStatusLine {
		t.Fatal(got)
	}
}

func TestARejectedHookNeverReachesTheInbox(t *testing.T) {
	bot := BotAuth{Found: true, Kind: "claude", Token: "tok"}
	for _, got := range []Admission{
		AdmitHook(bot, "wrong", "claude", stopHook("b")),
		AdmitHook(bot, "", "claude", stopHook("b")),
		AdmitHook(BotAuth{}, "tok", "claude", stopHook("b")),
		AdmitHook(bot, "tok", "codex", HookBody{BotID: "b", Payload: map[string]any{"hook_event_name": "Stop"}}),
	} {
		if got.Route == RouteStore {
			t.Fatal(got)
		}
	}
	if got := AdmitHook(bot, "tok", "claude", stopHook("b")); got.Route != RouteStore || got.Status != 200 {
		t.Fatal(got)
	}
}
