package loginline

import "testing"

func TestTheNotLoggedInLineMustBeTheWholeMessage(t *testing.T) {
	for _, yes := range []string{"Not logged in · Please run /login", "Not logged in · Run /login", "  ⎿  Not logged in · Please run /login.", "not logged in · please run /login"} {
		if !IsNotLoggedIn(yes) {
			t.Errorf("%q", yes)
		}
	}
	for _, no := range []string{"", "我看到 Not logged in · Please run /login 這行", "Not logged in · Please run /login\n然後呢", "Logged in as someone", "Not logged in"} {
		if IsNotLoggedIn(no) {
			t.Errorf("%q", no)
		}
	}
}

func TestACodexAuthFailureMustBeTheWholeMessage(t *testing.T) {
	for _, yes := range []string{
		"Your access token could not be refreshed because your refresh token was already used. Please log out and sign in again.",
		"Error: refresh token has expired", "unexpected status 401 Unauthorized", "401 Unauthorized",
	} {
		if !IsAuthFailure("codex", yes) {
			t.Errorf("%q", yes)
		}
	}
	for _, no := range []string{"", "我看到 unexpected status 401 Unauthorized 這行", "unexpected status 401 Unauthorized\n然後呢", "rate limit reached, try again later", "refresh token 是存在 auth.json 裡的", "Your access token could not be refreshed. Retry in a moment."} {
		if IsCodexAuthFailure(no) {
			t.Errorf("%q", no)
		}
	}
	if IsAuthFailure("grok", "Not logged in · Please run /login") || !IsAuthFailure("claude", "Not logged in · Please run /login") {
		t.Fatal("kind")
	}
}
