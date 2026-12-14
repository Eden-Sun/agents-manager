package aiapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/httpx"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rustio"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/balance"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/changelogtext"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/consolebalance"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/creditwatch"
)

const Group = "ai-api"

type ConfigStore interface {
	Get() (config.Config, error)
	Update(ctx context.Context, edit func(*config.Config) error) error
}

type Runtime struct {
	Config    ConfigStore
	Fresh     func(ctx context.Context) (config.Config, bool)
	Keys      claudeapi.Keys
	Files     ports.LocalFS
	Now       func() time.Time
	DataDir   string
	Ledger    *claudeapi.Ledger
	Official  *balance.Official
	Console   *consolebalance.Service
	Changelog *changelogtext.Service
	Review    *Review
}

var current atomic.Pointer[Runtime]

func Configure(rt Runtime) error {
	if rt.Config == nil || rt.Fresh == nil || rt.Keys == nil || rt.Files == nil || rt.Now == nil || rt.Ledger == nil || rt.Official == nil || rt.Console == nil || rt.Changelog == nil || rt.Review == nil || rt.Review.Triage == nil {
		return errors.New("aiapi: Config、Fresh、Keys、Files、Now、Ledger、Official、Console、Changelog、Review（含 Triage）都要給")
	}
	current.Store(&rt)
	return nil
}

func Reset() { current.Store(nil) }

func init() {
	get := func(pattern string, access deps.Access, h handler) {
		deps.RouteGroup(pattern, Group, access, serve(h))
	}
	write := func(method, pattern string, access deps.Access, h handler) {
		deps.RouteWrite(method, pattern, Group, access, serve(h))
	}
	get("/api/claude-api/settings", deps.UserAndProxiedBot, claudeSettings)
	write(http.MethodPut, "/api/claude-api/settings", deps.UserAndProxiedBot, putClaudeSettings)
	get("/api/claude-api/ledger", deps.UserAndProxiedBot, claudeLedger)
	get("/api/claude-api/cap", deps.UserOnly, claudeCap)
	write(http.MethodPut, "/api/claude-api/cap", deps.UserOnly, putClaudeCap)
	get("/api/claude-api/balance", deps.UserOnly, claudeBalance)
	write(http.MethodPut, "/api/claude-api/balance-anchor", deps.UserOnly, putClaudeAnchor)
	get("/api/openai-api/settings", deps.UserOnly, openAISettings)
	write(http.MethodPut, "/api/openai-api/settings", deps.UserOnly, putOpenAISettings)
	get("/api/openai-api/balance", deps.UserOnly, openAIBalance)
	write(http.MethodPut, "/api/openai-api/balance-anchor", deps.UserOnly, putOpenAIAnchor)
	get("/api/gemini-api/settings", deps.UserOnly, geminiSettings)
	write(http.MethodPut, "/api/gemini-api/settings", deps.UserOnly, putGeminiSettings)
	get("/api/gemini-api/balance", deps.UserOnly, geminiBalance)
	write(http.MethodPut, "/api/gemini-api/balance-anchor", deps.UserOnly, putGeminiAnchor)
	get("/api/muse-api/settings", deps.UserOnly, museSettings)
	write(http.MethodPut, "/api/muse-api/settings", deps.UserOnly, putMuseSettings)
	deps.RouteWrite(http.MethodPost, "/api/meta-proxy/v1/messages", Group, deps.SelfAuthenticated, metaProxyHandler())
	deps.RouteWrite(http.MethodPost, "/api/meta-proxy/v1/messages/count_tokens", Group, deps.SelfAuthenticated, metaProxyHandler())
	get("/api/voice-output/settings", deps.UserOnly, voiceOutputSettings)
	write(http.MethodPut, "/api/voice-output/settings", deps.UserOnly, putVoiceOutputSettings)
	get("/api/changelog/translation", deps.UserOnly, getTranslation)
	write(http.MethodPost, "/api/changelog/translation", deps.UserOnly, postTranslation)
	get("/api/claude-update/review", deps.UserAndProxiedBot, getReview)
	write(http.MethodPost, "/api/claude-update/review", deps.UserAndProxiedBot, postReview)
}

var errOnlyRustKnows = errors.New("the answer lives in the Rust process")

type goFailure struct{ cause error }

func (e goFailure) Error() string { return e.cause.Error() }

func (e goFailure) Unwrap() error { return e.cause }

func (e goFailure) Is(target error) bool { return target == errOnlyRustKnows }

func onlyRust(cause error) error { return goFailure{cause} }

var errConfigUnreadable = errors.New("config.toml could not be read")

type rejected struct{ axumjson.Rejection }

func (r rejected) Error() string { return r.Message }

type handler func(rt *Runtime, r *http.Request) (map[string]any, error)

func serve(h handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rt := current.Load()
		if rt == nil {
			deps.Proxy(w, r)
			return
		}
		body, err := h(rt, r)
		if errors.Is(err, errOnlyRustKnows) {
			var failed goFailure
			switch {
			case !live():
				deps.Proxy(w, r)
				return
			case errors.Is(err, axumjson.ErrBodyUnread):
				axumbody.Unreadable(w, r)
				return
			case errors.As(err, &failed):
				err = upstream(failed.cause.Error())
			default:
				deps.Proxy(w, r)
				return
			}
		}
		status := http.StatusOK
		if err != nil {
			var no rejected
			if errors.As(err, &no) && no.Status == http.StatusRequestEntityTooLarge {
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				w.WriteHeader(no.Status)
				_, _ = w.Write([]byte(no.Message))
				return
			}
			status, body = failure(err)
		}
		respond(w, status, body)
	})
}

func respond(w http.ResponseWriter, status int, body map[string]any) {
	httpx.SortedJSON(w, status, body, "ai-api 回應序列化失敗")
}

func failure(err error) (int, map[string]any) {
	var no rejected
	if errors.As(err, &no) {
		return no.Status, map[string]any{"error": "bad_request", "message": no.Message}
	}
	var lc *ports.LcError
	if !errors.As(err, &lc) {
		lc = upstream(err.Error())
	}
	switch {
	case lc.Body != nil:
		return lc.HTTPStatus(), lc.Body
	case lc.Kind == ports.LcNotFound:
		return http.StatusNotFound, map[string]any{"error": "not_found", "what": lc.Message}
	case lc.Kind == ports.LcBad:
		return http.StatusBadRequest, map[string]any{"error": "bad_request", "message": lc.Message}
	}
	return http.StatusBadGateway, map[string]any{"error": "upstream", "message": lc.Error()}
}

func readJSON(r *http.Request, dst any) error {
	no, err := axumjson.Read(r, dst)
	switch {
	case err != nil:
		return onlyRust(fmt.Errorf("%w: %w", axumjson.ErrBodyUnread, err))
	case no.Status != 0:
		return rejected{no}
	}
	return nil
}

func readQuery(r *http.Request, params ...axumjson.Param) error {
	if no := axumjson.DecodeQuery(r, params...); no.Status != 0 {
		return rejected{no}
	}
	return nil
}

func bad(message string) error { return &ports.LcError{Kind: ports.LcBad, Message: message} }

func badReason(reason string) error {
	return &ports.LcError{Kind: ports.LcBadValue, Body: map[string]any{"error": "bad_request", "reason": reason}}
}

func upstream(message string) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUpstream, Message: message}
}

func (rt *Runtime) stored() (config.Config, error) {
	cfg, err := rt.Config.Get()
	if err != nil {
		return cfg, onlyRust(err)
	}
	return cfg, nil
}

func (rt *Runtime) fresh(ctx context.Context) (config.Config, error) {
	cfg, ok := rt.Fresh(ctx)
	if !ok {
		return cfg, onlyRust(errConfigUnreadable)
	}
	return cfg, nil
}

func (rt *Runtime) keyProblem(ctx context.Context, path string) *string {
	_, err := rt.Keys.ReadKey(ctx, path)
	if err == nil {
		return nil
	}
	text := err.Error()
	var errno syscall.Errno
	switch {
	case path == "":
		text = "key file unreadable: " + rustio.Format(syscall.ENOENT)
	case errors.As(err, &errno):
		text = "key file unreadable: " + rustio.Format(err)
	}
	return &text
}

func (rt *Runtime) source() balance.Source {
	return balance.Source{DB: deps.DB(), Files: rt.Files, DataDir: rt.DataDir, Keys: rt.Keys, Official: rt.Official, Now: rt.Now}
}

func (rt *Runtime) balanceBody(body map[string]any, err error, anchorAt *string, console map[string]any) (map[string]any, error) {
	var calc balance.CalcError
	switch {
	case errors.Is(err, balance.ErrBadAnchor):
		body = map[string]any{"configured": false, "error": "invalid balance_anchor_at: " + badTimestamp(*anchorAt), "as_of": nowISO(rt.Now())}
	case errors.As(err, &calc):
		return nil, bad(calc.Error())
	case err != nil:
		return nil, err
	}
	body["console"] = console
	return body, nil
}

func consoleBody(body map[string]any, live bool) (map[string]any, error) {
	if d := deps.Current(); live || body["status"] == "not_configured" || d != nil && d.Standalone {
		return body, nil
	}
	return nil, errOnlyRustKnows
}

func claudeBalance(rt *Runtime, r *http.Request) (map[string]any, error) {
	cfg, err := rt.stored()
	if err != nil {
		return nil, err
	}
	c := cfg.ClaudeAPI
	console, err := consoleBody(rt.Console.ClaudeBody(r.Context(), cfg), rt.Console.ClaudeLive())
	if err != nil {
		return nil, err
	}
	body, err := rt.source().Claude(r.Context(), c)
	return rt.balanceBody(body, err, c.BalanceAnchorAt, console)
}

func openAIBalance(rt *Runtime, r *http.Request) (map[string]any, error) {
	cfg, err := rt.stored()
	if err != nil {
		return nil, err
	}
	c := cfg.OpenAIAPI
	console, err := consoleBody(rt.Console.OpenAIBody(r.Context(), cfg), rt.Console.OpenAILive())
	if err != nil {
		return nil, err
	}
	body, err := rt.source().OpenAI(r.Context(), c)
	out, err := rt.balanceBody(body, err, c.BalanceAnchorAt, console)
	if err == nil {
		out["enabled"] = c.Enabled
		if since := creditwatch.Since(creditwatch.ProviderOpenAI); since != nil {
			out["credit_exhausted"] = true
			out["credit_exhausted_since"] = nowISO(*since)
		} else {
			out["credit_exhausted"] = false
			out["credit_exhausted_since"] = nil
		}
	}
	return out, err
}

func geminiBalance(rt *Runtime, r *http.Request) (map[string]any, error) {
	cfg, err := rt.stored()
	if err != nil {
		return nil, err
	}
	c := cfg.GeminiAPI
	body, err := rt.source().Gemini(r.Context(), c)
	out, err := rt.balanceBody(body, err, c.BalanceAnchorAt, nil)
	if err == nil {
		out["enabled"] = c.Enabled
		if since := creditwatch.Since(creditwatch.ProviderGemini); since != nil {
			out["credit_exhausted"] = true
			out["credit_exhausted_since"] = nowISO(*since)
		} else {
			out["credit_exhausted"] = false
			out["credit_exhausted_since"] = nil
		}
	}
	return out, err
}

func claudeLedger(rt *Runtime, r *http.Request) (map[string]any, error) {
	var limit, provider *string
	if err := readQuery(r, axumjson.Option("limit", &limit), axumjson.Option("provider", &provider)); err != nil {
		return nil, err
	}
	rows := uint64(20)
	if limit != nil {
		n, why := parseUnsigned(*limit)
		if why != "" {
			return nil, rejected{axumjson.Rejection{Status: http.StatusBadRequest, Message: "Failed to deserialize query string: limit: " + why}}
		}
		rows = n
	}
	only := ""
	if provider != nil && *provider != "all" {
		only = *provider
	}
	if only != "" && only != claudeapi.ProviderAnthropic && only != claudeapi.ProviderOpenAI {
		return nil, &ports.LcError{Kind: ports.LcBadValue, Body: map[string]any{
			"error": "bad_request", "reason": "invalid_provider", "allowed": []string{"all", claudeapi.ProviderAnthropic, claudeapi.ProviderOpenAI},
		}}
	}
	return rt.Ledger.SnapshotFor(int(min(max(rows, 1), claudeapi.LedgerCap)), only), nil
}

func parseUnsigned(s string) (uint64, string) {
	if s == "" {
		return 0, "cannot parse integer from empty string"
	}
	digits := strings.TrimPrefix(s, "+")
	if digits == "" {
		return 0, "invalid digit found in string"
	}
	var n uint64
	for _, c := range []byte(digits) {
		if c < '0' || c > '9' {
			return 0, "invalid digit found in string"
		}
		next := n*10 + uint64(c-'0')
		if n > (1<<64-1)/10 || next < n*10 {
			return 0, "number too large to fit in target type"
		}
		n = next
	}
	return n, ""
}

func live() bool {
	d := deps.Current()
	return d != nil && d.Live
}
