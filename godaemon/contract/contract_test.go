package contract

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

const fixture = "fixtures/scope_matrix.json"

func TestFixtureIsWellFormed(t *testing.T) {
	cases, err := LoadCases(fixture)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	principals := map[string]int{}
	for _, c := range cases {
		key := c.Principal + " " + c.Method + " " + c.Path
		if seen[key] {
			t.Errorf("duplicate %s", key)
		}
		seen[key] = true
		principals[c.Principal]++
		if _, err := Matches(c.Expect, 200, ""); err != nil {
			t.Errorf("%s: %v", key, err)
		}
		if !strings.HasPrefix(c.Target, "/") || strings.Contains(c.Target, "{") {
			t.Errorf("%s: unfilled target %q", key, c.Target)
		}
		if c.Principal == "user" && c.Method != http.MethodGet {
			t.Errorf("%s: user probes must stay read-only", key)
		}
	}
	if principals["bot"] == 0 || principals["user"] == 0 || len(principals) != 2 {
		t.Errorf("principals %v", principals)
	}
}

func TestRunReportsOnlyMismatches(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bots/b-id" && r.Header.Get("X-AM-Bot-Id") == "a-id" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"reason":"user_only"}`))
		}
	}))
	defer server.Close()
	target := Target{BaseURL: server.URL, BotA: "a-id", BotB: "b-id"}
	misses, err := Run(target, []Case{
		{Method: "GET", Principal: "bot", Expect: "user_only", Target: "/bots/$BOT_B"},
		{Method: "GET", Principal: "bot", Expect: "role_required", Target: "/bots/$BOT_B"},
		{Method: "GET", Principal: "bot", Expect: "forbidden", Target: "/open"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(misses) != 2 {
		t.Fatalf("misses %q", misses)
	}
}

func TestAgainstTarget(t *testing.T) {
	path := os.Getenv("AM_CONTRACT_TARGET")
	if path == "" {
		t.Skip("AM_CONTRACT_TARGET is unset; see run-against-rust.sh")
	}
	target, err := LoadTarget(path)
	if err != nil {
		t.Fatal(err)
	}
	cases, err := LoadCases(fixture)
	if err != nil {
		t.Fatal(err)
	}
	misses, err := Run(target, cases)
	if err != nil {
		t.Fatal(err)
	}
	for _, miss := range misses {
		t.Error(miss)
	}
	t.Logf("%d cases, %d mismatches", len(cases), len(misses))
}
