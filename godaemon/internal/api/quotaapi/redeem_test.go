package quotaapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps/depstest"
	qm "github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

type consumeCall struct {
	host   string
	home   *string
	method string
	params map[string]any
}

type promptCall struct{ bot, text, crid string }

type redeemRig struct {
	quotas     map[string]qm.Quota
	answer     any
	consumeErr error
	onConsume  func()
	homeErr    error
	refreshErr error
	held       []db.Bot
	botHosts   map[string]string
	promptErr  map[string]error

	consumed  []consumeCall
	refreshed []string
	prompts   []promptCall
	unhandled *depstest.Unhandled
	late      []string
}

type noSnooze struct{}

func (noSnooze) Annotate(context.Context, map[string]any, time.Time) {}
func (noSnooze) Set(context.Context, string, time.Time, time.Time) (string, error) {
	return "", errors.New("unused")
}
func (noSnooze) Clear(context.Context, string, time.Time) (bool, error) {
	return false, errors.New("unused")
}

func ptr[T any](v T) *T { return &v }

func heldCredit(id, status string, expires *string) qm.ResetCredit {
	return qm.ResetCredit{ID: id, Status: status, ExpiresAt: expires}
}

func quotaWith(available int64, credits ...qm.ResetCredit) qm.Quota {
	return qm.Quota{ResetCredits: &qm.ResetCredits{Available: available, Credits: credits}}
}

func (g *redeemRig) alive(ctx context.Context, what string) {
	if ctx.Err() != nil {
		g.late = append(g.late, what)
	}
}

func (g *redeemRig) install(t *testing.T) {
	t.Helper()
	resetState.Lock()
	clear(resetState.keys)
	clear(resetState.credits)
	clear(resetState.pending)
	clear(resetState.once)
	resetState.Unlock()
	g.unhandled = depstest.Live(t, deps.Deps{})
	t.Cleanup(Reset)
	err := Configure(Runtime{
		Known:      func(_ context.Context, host string) bool { return host == "local" || host == "far" },
		Snapshot:   func(context.Context) map[string]any { return map[string]any{} },
		Snooze:     noSnooze{},
		Now:        func() time.Time { return time.Unix(0, 0) },
		Hosts:      func(context.Context) []string { return []string{"local"} },
		Background: func(_ string, fn func(context.Context)) { fn(t.Context()) },
		Redeem: &Redeem{
			Get: func(key string) (qm.Quota, bool) { q, ok := g.quotas[key]; return q, ok },
			Base: func(_ string, identity *string) string {
				if identity == nil {
					return "codex"
				}
				return "codex:" + *identity
			},
			Home: func(ctx context.Context, _, identity string) (*string, error) {
				g.alive(ctx, "home")
				return ptr("/homes/" + identity), g.homeErr
			},
			Consume: func(ctx context.Context, host string, home *string, method string, params map[string]any) (any, error) {
				g.alive(ctx, "consume")
				g.consumed = append(g.consumed, consumeCall{host, home, method, params})
				if g.onConsume != nil {
					g.onConsume()
				}
				return g.answer, g.consumeErr
			},
			RefreshCodex: func(ctx context.Context, host string) (bool, error) {
				g.alive(ctx, "refresh")
				g.refreshed = append(g.refreshed, host)
				return g.refreshErr == nil, g.refreshErr
			},
			Held: func(ctx context.Context) []db.Bot { g.alive(ctx, "held"); return g.held },
			BotHost: func(_ context.Context, id string) (string, error) {
				host, ok := g.botHosts[id]
				if !ok {
					return "", errors.New("no such bot")
				}
				return host, nil
			},
			Prompt: func(ctx context.Context, bot, text, crid string) error {
				g.alive(ctx, "prompt")
				g.prompts = append(g.prompts, promptCall{bot, text, crid})
				return g.promptErr[bot]
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (g *redeemRig) use(ctx context.Context, body string) (int, map[string]any) {
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/quota/reset-credit/use", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	serve(func(rt *Runtime) bool { return rt.Redeem != nil }, useResetCredit).ServeHTTP(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func TestRedeemWithoutACreditNeverCallsCodex(t *testing.T) {
	spent := heldCredit("spent", "redeemed", nil)
	for name, quotas := range map[string]map[string]qm.Quota{
		"no reading for the account":          {},
		"a reading without reset credits":     {"codex": {}},
		"zero available":                      {"codex": quotaWith(0)},
		"zero available with a listed credit": {"codex": quotaWith(0, heldCredit("real", "available", nil))},
		"only another account has a credit":   {"codex:other": quotaWith(1), "far/codex": quotaWith(1), "codex": quotaWith(0, spent)},
	} {
		t.Run(name, func(t *testing.T) {
			g := &redeemRig{quotas: quotas, answer: map[string]any{"outcome": "reset"}}
			g.install(t)
			code, body := g.use(t.Context(), `{}`)
			if code != http.StatusConflict || body["reason"] != "no_reset_credit" || body["host"] != "local" {
				t.Fatalf("got %d %v, want 409 no_reset_credit for local", code, body)
			}
			if len(g.consumed)+len(g.refreshed)+len(g.unhandled.Seen()) != 0 {
				t.Fatalf("a refusal must not reach codex or Rust: %+v", g)
			}
		})
	}
}

func TestRedeemWithAnUnknownOrSpentCreditIsRefusedBeforeCodex(t *testing.T) {
	for name, c := range map[string]struct {
		body  string
		quota qm.Quota
	}{
		"an id that is not listed": {`{"credit_id":"fake"}`, quotaWith(1, heldCredit("real", "available", nil))},
		"an id already redeemed":   {`{"credit_id":"spent"}`, quotaWith(1, heldCredit("real", "available", nil), heldCredit("spent", "redeemed", nil))},
		"no id and none usable":    {`{}`, quotaWith(1, heldCredit("spent", "redeemed", nil))},
	} {
		t.Run(name, func(t *testing.T) {
			g := &redeemRig{quotas: map[string]qm.Quota{"codex": c.quota}, answer: map[string]any{"outcome": "reset"}}
			g.install(t)
			code, body := g.use(t.Context(), c.body)
			if code != http.StatusNotFound || body["what"] != "credit" {
				t.Fatalf("got %d %v, want 404 credit", code, body)
			}
			if len(g.consumed)+len(g.unhandled.Seen()) != 0 {
				t.Fatalf("a refusal must not reach codex or Rust: %+v", g)
			}
		})
	}
}

func TestRedeemSpendsTheChosenCreditOnceAndReportsTheAccountKey(t *testing.T) {
	soon, late := ptr("2026-11-15T00:00:00Z"), ptr("2026-11-30T00:00:00Z")
	listed := quotaWith(2, heldCredit("late", "available", late), heldCredit("soon", "available", soon))
	for name, c := range map[string]struct {
		body, key, host string
		quota           qm.Quota
		wantID          any
		wantHome        *string
	}{
		"earliest expiry by default":         {`{}`, "codex", "local", listed, "soon", nil},
		"the requested credit":               {`{"credit_id":" late "}`, "codex", "local", listed, "late", nil},
		"blank ids mean not given":           {`{"host":"","identity":"  ","credit_id":""}`, "codex", "local", listed, "soon", nil},
		"a count without a list sends null":  {`{}`, "codex", "local", quotaWith(1), nil, nil},
		"a named account on another machine": {`{"host":"far","identity":" co1 "}`, "far/codex:co1", "far", listed, "soon", ptr("/homes/co1")},
	} {
		t.Run(name, func(t *testing.T) {
			g := &redeemRig{quotas: map[string]qm.Quota{c.key: c.quota}, answer: map[string]any{"outcome": "nothingToReset"}}
			g.install(t)
			code, body := g.use(t.Context(), c.body)
			want := map[string]any{"outcome": "nothingToReset", "key": c.key, "resumed": []any{}}
			if code != http.StatusOK || !reflect.DeepEqual(body, want) {
				t.Fatalf("got %d %v, want 200 %v", code, body, want)
			}
			if len(g.consumed) != 1 {
				t.Fatalf("codex was called %d times, want once", len(g.consumed))
			}
			got := g.consumed[0]
			if got.host != c.host || got.method != "account/rateLimitResetCredit/consume" || !reflect.DeepEqual(got.home, c.wantHome) {
				t.Fatalf("call = %+v", got)
			}
			id, sent := got.params["creditId"]
			once, _ := got.params["idempotencyKey"].(string)
			if !sent || id != c.wantID || len(once) != 32 || len(got.params) != 2 {
				t.Fatalf("params = %v, want creditId %v and a 32 character idempotencyKey", got.params, c.wantID)
			}
			if !reflect.DeepEqual(g.refreshed, []string{c.host}) {
				t.Fatalf("refreshed %v, want the same host once", g.refreshed)
			}
		})
	}
}

func TestRedeemFailuresAreReportedAfterAtMostOneCallAndNeverHandedToRust(t *testing.T) {
	for name, c := range map[string]struct {
		rig       redeemRig
		body      string
		wantCalls int
		wantText  string
	}{
		"the account home cannot be read": {redeemRig{homeErr: errors.New("home is gone")}, `{"identity":"co1"}`, 0, "home is gone"},
		"the call fails":                  {redeemRig{consumeErr: errors.New("app-server closed")}, `{}`, 1, "app-server closed"},
		"an unknown outcome":              {redeemRig{answer: map[string]any{"outcome": "bogus", "a": 1}}, `{}`, 1, `unexpected reset-credit outcome Some("bogus"): {"a":1,"outcome":"bogus"}`},
		"no outcome":                      {redeemRig{answer: map[string]any{}}, `{}`, 1, "unexpected reset-credit outcome None: {}"},
		"an outcome that is not text":     {redeemRig{answer: map[string]any{"outcome": 1}}, `{}`, 1, `unexpected reset-credit outcome None: {"outcome":1}`},
		"a null answer":                   {redeemRig{}, `{}`, 1, "unexpected reset-credit outcome None: null"},
		"an answer that is not an object": {redeemRig{answer: "reset"}, `{}`, 1, `unexpected reset-credit outcome None: "reset"`},
	} {
		t.Run(name, func(t *testing.T) {
			g := c.rig
			g.quotas = map[string]qm.Quota{"codex": quotaWith(1), "codex:co1": quotaWith(1)}
			g.held = []db.Bot{{ID: "held"}}
			g.botHosts = map[string]string{"held": "local"}
			g.install(t)
			code, body := g.use(t.Context(), c.body)
			if code != http.StatusBadGateway || body["error"] != "upstream" || body["message"] != c.wantText {
				t.Fatalf("got %d %v, want 502 upstream %q", code, body, c.wantText)
			}
			if len(g.consumed) != c.wantCalls || len(g.unhandled.Seen()) != 0 {
				t.Fatalf("codex calls = %d, unhandled requests = %d; want %d and 0", len(g.consumed), len(g.unhandled.Seen()), c.wantCalls)
			}
			if len(g.refreshed)+len(g.prompts) != 0 {
				t.Fatalf("a failed redemption must not refresh or resume: %+v", g)
			}
		})
	}
}

func TestARefreshFailureDoesNotHideASpentCredit(t *testing.T) {
	g := &redeemRig{
		quotas: map[string]qm.Quota{"codex": quotaWith(1)}, answer: map[string]any{"outcome": "reset"}, refreshErr: errors.New("offline"),
		held: []db.Bot{{ID: "held"}}, botHosts: map[string]string{"held": "local"},
	}
	g.install(t)
	code, body := g.use(t.Context(), `{}`)
	if code != http.StatusOK || body["outcome"] != "reset" || !reflect.DeepEqual(body["resumed"], []any{"held"}) {
		t.Fatalf("got %d %v", code, body)
	}
	if len(g.consumed) != 1 {
		t.Fatalf("codex was called %d times, want once", len(g.consumed))
	}
}

func TestACallerThatDisconnectsDoesNotStopARedemptionHalfway(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	g := &redeemRig{
		quotas: map[string]qm.Quota{"codex:co1": quotaWith(1)}, answer: map[string]any{"outcome": "reset"}, onConsume: cancel,
		held: []db.Bot{{ID: "held", Identity: ptr("co1")}}, botHosts: map[string]string{"held": "local"},
	}
	g.install(t)
	g.use(ctx, `{"identity":"co1"}`)
	if ctx.Err() == nil {
		t.Fatal("the caller was still connected")
	}
	if len(g.consumed) != 1 || !reflect.DeepEqual(g.refreshed, []string{"local"}) || len(g.prompts) != 1 {
		t.Fatalf("consumed %d, refreshed %v, prompts %v; want each once", len(g.consumed), g.refreshed, g.prompts)
	}
	if len(g.late) != 0 {
		t.Fatalf("steps saw the caller's cancellation: %v", g.late)
	}
}

func TestOnlyStoppedBotsOnTheSameMachineAndAccountAreResumed(t *testing.T) {
	g := &redeemRig{
		quotas: map[string]qm.Quota{"far/codex:co1": quotaWith(1)},
		answer: map[string]any{"outcome": "reset"},
		held: []db.Bot{
			{ID: "same", Identity: ptr("co1")},
			{ID: "other-account", Identity: ptr("co2")},
			{ID: "default-account"},
			{ID: "other-machine", Identity: ptr("co1")},
			{ID: "vanished", Identity: ptr("co1")},
			{ID: "refused", Identity: ptr("co1")},
			{ID: "same-too", Identity: ptr("co1")},
		},
		botHosts:  map[string]string{"same": "far", "other-account": "far", "default-account": "far", "other-machine": "local", "refused": "far", "same-too": "far"},
		promptErr: map[string]error{"refused": errors.New("queue is full")},
	}
	g.install(t)
	code, body := g.use(t.Context(), `{"host":"far","identity":"co1"}`)
	if code != http.StatusOK || !reflect.DeepEqual(body["resumed"], []any{"same", "same-too"}) {
		t.Fatalf("got %d %v, want same and same-too resumed", code, body)
	}
	seen := map[string]bool{}
	var bots []string
	for _, p := range g.prompts {
		bots = append(bots, p.bot)
		once, ok := strings.CutPrefix(p.crid, "reset-credit-")
		if p.text != "額度已重置，請繼續剛才的工作。" || !ok || len(once) != 32 || seen[p.crid] {
			t.Fatalf("prompt = %+v", p)
		}
		seen[p.crid] = true
	}
	if !reflect.DeepEqual(bots, []string{"same", "refused", "same-too"}) {
		t.Fatalf("prompted %v", bots)
	}
}

func TestOnlyARealResetResumesStoppedBots(t *testing.T) {
	for _, outcome := range []string{"nothingToReset", "noCredit", "alreadyRedeemed"} {
		t.Run(outcome, func(t *testing.T) {
			g := &redeemRig{
				quotas: map[string]qm.Quota{"codex": quotaWith(1)}, answer: map[string]any{"outcome": outcome},
				held: []db.Bot{{ID: "held"}}, botHosts: map[string]string{"held": "local"},
			}
			g.install(t)
			code, body := g.use(t.Context(), `{}`)
			if code != http.StatusOK || body["outcome"] != outcome || !reflect.DeepEqual(body["resumed"], []any{}) {
				t.Fatalf("got %d %v", code, body)
			}
			if len(g.prompts) != 0 || len(g.refreshed) != 1 {
				t.Fatalf("prompts %v, refreshed %v; want none and once", g.prompts, g.refreshed)
			}
		})
	}
}

func TestAnUnknownMachineIsRefusedBeforeAnyQuotaIsRead(t *testing.T) {
	g := &redeemRig{quotas: map[string]qm.Quota{"nowhere/codex": quotaWith(1)}, answer: map[string]any{"outcome": "reset"}}
	g.install(t)
	code, body := g.use(t.Context(), `{"host":"nowhere"}`)
	if code != http.StatusNotFound || body["what"] != "host" || body["host"] != "nowhere" {
		t.Fatalf("got %d %v, want 404 for the host", code, body)
	}
	if len(g.consumed)+len(g.unhandled.Seen()) != 0 {
		t.Fatal("an unknown machine must not reach codex")
	}
}
