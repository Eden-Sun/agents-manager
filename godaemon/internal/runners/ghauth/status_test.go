package ghauth

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

func TestAnInvalidActiveTokenIsNotLoggedInButTheValidInactiveOneIsSwitchable(t *testing.T) {
	raw := `{
          "hosts": {
            "github.com": [
              {"state": "error", "error": "HTTP 401: Bad credentials", "active": true, "host": "github.com", "login": "eddysun-alt"},
              {"state": "success", "active": false, "host": "github.com", "login": "Eden-Sun"}
            ]
          }
        }`
	st := ParseProbe("AM_PATH /opt/homebrew/bin/gh\nAM_JSON_BEGIN\n" + raw + "\nAM_JSON_END\n")
	if !st.Installed || st.Path == nil || *st.Path != "/opt/homebrew/bin/gh" {
		t.Fatalf("installed=%v path=%v", st.Installed, st.Path)
	}
	if st.LoggedIn() {
		t.Fatal("an invalid active token must not count as logged in")
	}
	if login, _ := st.Account(); login != "eddysun-alt" {
		t.Fatalf("account = %q, want eddysun-alt", login)
	}
	if login, ok := st.Switchable(); !ok || login != "Eden-Sun" {
		t.Fatalf("switchable = %q %v, want Eden-Sun", login, ok)
	}
	if len(st.Accounts) != 2 || st.Accounts[0].OK || !st.Accounts[0].Active || !st.Accounts[1].OK || st.Accounts[1].Active {
		t.Fatalf("accounts = %+v", st.Accounts)
	}
}

func TestALocalSuccessIsLoggedInWithNothingToSwitch(t *testing.T) {
	st := ParseProbe("AM_PATH /opt/homebrew/bin/gh\nAM_JSON_BEGIN\n" +
		`{"hosts":{"github.com":[{"state":"success","active":true,"login":"Eden-Sun"}]}}` + "\nAM_JSON_END\n")
	if !st.LoggedIn() {
		t.Fatal("want logged in")
	}
	if login, _ := st.Account(); login != "Eden-Sun" {
		t.Fatalf("account = %q", login)
	}
	if _, ok := st.Switchable(); ok {
		t.Fatal("nothing to switch to")
	}
}

func TestTheOldGhApiUserFallbackCountsAsTheActiveAccount(t *testing.T) {
	st := ParseProbe("AM_PATH /usr/bin/gh\nAM_API_LOGIN work-bot\n")
	if !st.LoggedIn() {
		t.Fatal("the old-gh fallback proves the active account works")
	}
	if login, _ := st.Account(); login != "work-bot" {
		t.Fatalf("account = %q", login)
	}
}

func TestAMalformedStatusIsUnknownNotLoggedOut(t *testing.T) {
	st := ParseProbe("AM_PATH /usr/bin/gh\nAM_JSON_BEGIN\n\nAM_JSON_END\n")
	if st.LoginStatus != nil || st.StatusKnown() {
		t.Fatalf("login status = %v, want unknown", st.LoginStatus)
	}
}

func TestAValidEmptyStatusIsKnownLoggedOut(t *testing.T) {
	st := ParseProbe("AM_PATH /usr/bin/gh\nAM_JSON_BEGIN\n" + `{"hosts":{"github.com":[]}}` + "\nAM_JSON_END\n")
	if st.LoginStatus == nil || *st.LoginStatus {
		t.Fatalf("want known logged-out, got %v", st.LoginStatus)
	}
}

func TestAMissingGhIsNotInstalledAndHasNoAccounts(t *testing.T) {
	st := ParseProbe("AM_PATH \nAM_JSON_BEGIN\n\nAM_JSON_END\n")
	if st.Installed || st.LoggedIn() || len(st.Accounts) != 0 {
		t.Fatalf("status = %+v", st)
	}
}

func TestAutoCopyRequiresAKnownRemoteStatusAndNeverCopiesLocally(t *testing.T) {
	if shouldAutoCopy("mac_builder", false, true) {
		t.Error("unknown remote status must not auto-copy")
	}
	if !shouldAutoCopy("mac_builder", true, true) {
		t.Error("known remote status with a local login should auto-copy")
	}
	if shouldAutoCopy(hosts.LocalHost, true, true) {
		t.Error("the local host never auto-copies to itself")
	}
}

func TestTheStatusScriptFallsBackToApiUserWhenJsonStatusFails(t *testing.T) {
	if !strings.Contains(statusScript, "GH_HOST=github.com gh api user --jq .login") {
		t.Fatal("status script lost the api user fallback")
	}
	if strings.Contains(statusScript, "--json hosts 2>/dev/null || true") {
		t.Fatal("status script must not swallow the json failure into success")
	}
}

func TestLoginModesParseWithTrimmingAndRejectUnknownWords(t *testing.T) {
	if m, err := ParseLoginMode(nil); err != nil || m != LoginAuto {
		t.Fatalf("nil -> %q %v, want auto", m, err)
	}
	copyWord := " copy "
	if m, err := ParseLoginMode(&copyWord); err != nil || m != LoginCopy {
		t.Fatalf("' copy ' -> %q %v, want copy", m, err)
	}
	web := "web"
	if _, err := ParseLoginMode(&web); err == nil {
		t.Fatal("web is not a login mode")
	}
}

func TestDeviceCodesAreUrlEncodedOnlyWhereNeeded(t *testing.T) {
	if got := urlEncode("abc-XYZ_~."); got != "abc-XYZ_~." {
		t.Fatalf("unreserved set changed: %q", got)
	}
	if got := urlEncode("a b"); got != "a%20b" {
		t.Fatalf("got %q, want a%%20b", got)
	}
}
