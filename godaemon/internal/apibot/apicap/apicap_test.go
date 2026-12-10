package apicap

import (
	"context"
	"errors"
	"math"
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

var bg = context.Background()

const seed = `
INSERT INTO projects (id, path, label, host, created_at) VALUES ('p', '/tmp/p', 'p', 'local', 't');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('adv', 'p', 'adv', 'claude-api', 'h', 't');
`

type limits struct {
	l   Limits
	err error
}

func (f limits) CapLimits(context.Context) (Limits, error) { return f.l, f.err }

func f(v float64) *float64 { return &v }
func s(v string) *string   { return &v }

func attempt(t *testing.T, st *db.CoreStore, id, provider, state string, est, reserved int64, at string) {
	t.Helper()
	if err := st.Write(bg, func(q db.CoreConn) error {
		_, err := q.ExecContext(bg, "INSERT INTO api_bot_attempts (id, bot_id, generation, ordinal, request_hash, requested_speed, state, estimated_microusd, reserved_microusd, pricing_version, created_at, provider) VALUES (?, 'adv', 1, 0, 'h', 'standard', ?, ?, ?, 'v1', ?, ?)",
			id, state, est, reserved, at, provider)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTheClaudeTotalCapFailsOnceSpentPassesIt(t *testing.T) {
	st, _ := testdb.ShadowStore(t, seed)
	c := Checker{Store: st, Limits: limits{l: Limits{ClaudeUSD: f(1.0), ClaudeSince: s("2026-11-01T00:00:00Z")}}}
	attempt(t, st, "a1", "anthropic", "recorded", 1_500_000, 1_500_000, "2026-11-02T00:00:00Z")
	attempt(t, st, "a0", "anthropic", "recorded", 9_000_000, 9_000_000, "2026-10-01T00:00:00Z")
	reached, capUSD, spentUSD, err := c.TotalCapReached(bg, "claude-api")
	if err != nil || !reached || capUSD != "1" || spentUSD != "1.5" || ReachedError(capUSD, spentUSD) != "api_total_cap_reached:cap=1:spent=1.5" {
		t.Fatal(reached, capUSD, spentUSD, err)
	}
	if reached, _, _, _ := c.TotalCapReached(bg, "openai-api"); reached {
		t.Fatal("openai has its own cap")
	}
}

func TestSpentCountsRecordedReservedAndUnknownAttempts(t *testing.T) {
	st, _ := testdb.ShadowStore(t, seed)
	c := Checker{Store: st, Limits: limits{l: Limits{ClaudeUSD: f(1.0), ClaudeSince: s("2026-11-01T00:00:00Z")}}}
	attempt(t, st, "r", "anthropic", "reserved", 0, 400_000, "2026-11-02T00:00:00Z")
	attempt(t, st, "u", "anthropic", "unknown", 300_000, 900_000, "2026-11-02T00:00:00Z")
	attempt(t, st, "x", "anthropic", "failed", 5_000_000, 5_000_000, "2026-11-02T00:00:00Z")
	if ok, _, _, _ := c.AllowedForKind(bg, "claude-api", 0); !ok {
		t.Fatal("0.7 spent is under the cap")
	}
	if ok, capUSD, spent, _ := c.AllowedForKind(bg, "claude-api", 300_001); ok || capUSD != 1 || spent != 0.7 {
		t.Fatal(ok, capUSD, spent)
	}
	if ok, _, _, _ := c.AllowedForKind(bg, "claude-api", math.MaxInt64); ok {
		t.Fatal("the reservation saturates")
	}
	if ok, _, _, _ := c.AllowedForKind(bg, "claude-api", -5_000_000); !ok {
		t.Fatal("a negative reservation counts as zero")
	}
	if ok, _, _, _ := c.AllowedForKind(bg, "claude-api", 300_000); !ok {
		t.Fatal("landing exactly on the cap is still allowed")
	}
	attempt(t, st, "over", "anthropic", "recorded", 500_000, 500_000, "2026-11-03T00:00:00Z")
	if ok, _, _, _ := c.AllowedForKind(bg, "claude-api", -5_000_000); ok {
		t.Fatal("a negative reservation never buys back spend past the cap")
	}
}

func TestTheOpenAICapUsesItsOwnProviderAndRoundedCap(t *testing.T) {
	st, _ := testdb.ShadowStore(t, seed)
	c := Checker{Store: st, Limits: limits{l: Limits{OpenAIUSD: f(0.1234567), OpenAISince: s("2026-11-01T00:00:00Z")}}}
	attempt(t, st, "o", "openai", "recorded", 200_000, 0, "2026-11-02T00:00:00Z")
	reached, capUSD, spentUSD, _ := c.TotalCapReached(bg, "openai-api")
	if !reached || capUSD != "0.1235" || spentUSD != "0.2" {
		t.Fatal(reached, capUSD, spentUSD)
	}
	for _, l := range []Limits{{}, {OpenAIUSD: f(-1), OpenAISince: s("x")}, {OpenAIUSD: f(math.Inf(1)), OpenAISince: s("x")}, {OpenAIUSD: f(1), OpenAISince: s("")}} {
		c.Limits = limits{l: l}
		if reached, _, _, _ := c.TotalCapReached(bg, "openai-api"); reached {
			t.Fatalf("%+v", l)
		}
	}
	c.Limits = limits{err: errors.New("cfg")}
	if _, _, _, err := c.TotalCapReached(bg, "claude-api"); err == nil {
		t.Fatal("config errors surface")
	}
}

func TestUSDFormattingIsRusts(t *testing.T) {
	for in, want := range map[float64]string{10: "10", 10.5: "10.5", 10.25: "10.25", 0: "0", 0.00001: "0", 1.23456: "1.2346", 100: "100"} {
		if got := runner.FormatUSDPretty(in); got != want {
			t.Fatalf("%v: %s", in, got)
		}
	}
}

type api struct{ r start.APIStart }

func (a api) NativeStart(context.Context, ports.BotID, bool) start.APIStart { return a.r }

func TestStartFailuresMapToRustsStrings(t *testing.T) {
	from := "a"
	for _, c := range []struct {
		r    start.APIStart
		want string
	}{
		{start.APIStart{Refused: "api_bot_disabled"}, "start_failed:api_bot_disabled"},
		{start.APIStart{ModelFrom: &from}, "start_failed:api_model_changed"},
		{start.APIStart{ActiveRun: "r1"}, "start_failed:api_run_already_active"},
		{start.APIStart{Unexpected: true, RunID: "r"}, "start_failed:api_native_start_unconfirmed"},
		{start.APIStart{}, "start_failed:api_native_start_unconfirmed"},
	} {
		got, err := Starts{API: api{c.r}}.NativeStart(bg, "adv")
		if err != nil || got == nil || *got != c.want {
			t.Fatalf("%+v: %v", c.r, got)
		}
	}
	if got, _ := (Starts{API: api{start.APIStart{RunID: "r"}}}).NativeStart(bg, "adv"); got != nil {
		t.Fatal(*got)
	}
}

func TestFailureStringsAreRusts(t *testing.T) {
	src, err := os.ReadFile("../../../../daemon/src/api.rs")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{`"start_failed:api_model_changed"`, `"start_failed:api_run_already_active"`, `"start_failed:api_native_start_unconfirmed"`, `format!("start_failed:{reason}")`, `format!("api_total_cap_reached:cap={cap_str}:spent={spent_str}")`} {
		if !strings.Contains(string(src), m) {
			t.Fatalf("api.rs no longer has %s", m)
		}
	}
}
