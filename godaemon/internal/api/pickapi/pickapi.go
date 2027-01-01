package pickapi

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/pickrules"
)

const (
	group          = "executorrules"
	compileTimeout = 90 * time.Second
)

type ConfigStore interface {
	Fresh(ctx context.Context) (config.Config, error)
	Update(ctx context.Context, edit func(*config.Config) error) error
}

type UseState struct {
	Enabled bool   `json:"enabled"`
	Model   string `json:"model"`
}

type Deps struct {
	Config           ConfigStore
	API              pickrules.Completer
	Use              func(ctx context.Context) UseState
	Models           func(ctx context.Context, host, kind string, identity *string) ([]string, error)
	Executors        func(ctx context.Context) ([]pickrules.Candidate, error)
	ProjectExecutors func(ctx context.Context, projectID string) ([]pickrules.Candidate, error)
	Quotas           pickrules.Quotas
	Now              func() time.Time
	Log              *pickrules.Log
	Store            *db.CoreStore
}

var current atomic.Pointer[Deps]

func Configure(d Deps) error {
	if d.Config == nil || d.API == nil || d.Use == nil || d.Models == nil || d.Executors == nil || d.ProjectExecutors == nil || d.Quotas == nil || d.Now == nil || d.Log == nil {
		return errors.New("pickapi: a dependency is missing")
	}
	current.Store(&d)
	return nil
}

func Reset() { current.Store(nil) }

type failure struct {
	status int
	reason string
}

func (f failure) Error() string { return f.reason }

func invalid(reason string) error { return failure{http.StatusBadRequest, reason} }

var errNoRule = failure{http.StatusNotFound, "rule"}

type handler func(d *Deps, w http.ResponseWriter, r *http.Request) (any, error)

func serve(h handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d := current.Load()
		if d == nil {
			deps.Proxy(w, r)
			return
		}
		body, err := h(d, w, r)
		var f failure
		switch {
		case errors.Is(err, errAnswered):
		case errors.As(err, &f) && f.status == http.StatusNotFound:
			apierr.SortedJSON(w, f.status, map[string]any{"error": "not_found", "what": f.reason})
		case errors.As(err, &f):
			apierr.SortedJSON(w, f.status, map[string]any{"error": "bad_request", "message": f.reason})
		case err != nil:
			slog.Warn("executor rules request failed", "path", r.URL.Path, "error", err)
			apierr.SortedJSON(w, http.StatusBadGateway, map[string]any{"error": "upstream", "message": err.Error()})
		default:
			apierr.JSON(w, http.StatusOK, body)
		}
	})
}

var errAnswered = errors.New("already answered")

func readBody(w http.ResponseWriter, r *http.Request, dst any) error {
	no, err := axumjson.Read(r, dst)
	if err != nil {
		axumbody.Unreadable(w, r)
		return errAnswered
	}
	if no.Status != 0 {
		apierr.SortedJSON(w, no.Status, map[string]any{"error": "bad_request", "message": no.Message})
		return errAnswered
	}
	return nil
}

func init() {
	get := func(pattern string, h handler) { deps.RouteGroup(pattern, group, deps.UserAndBot, serve(h)) }
	write := func(method, pattern string, h handler) {
		deps.RouteWrite(method, pattern, group, deps.UserAndBot, serve(h))
	}
	get("/api/executor-rules", list)
	write(http.MethodPut, "/api/executor-rules", put)
	deps.RouteWrite(http.MethodDelete, "/api/executor-rules", group, deps.UserOnly, serve(remove))
	get("/api/executor-rules/preview", preview)
	get("/api/executor-rules/shadow", shadow)
	write(http.MethodPut, "/api/executor-rules/shadow/{id}", mark)
	write(http.MethodPost, "/api/executor-rules/order/propose", propose)
}

type ruleID struct{ key, pool, model string }

func idOf(r config.ExecutorRuleCfg) ruleID { return ruleID{r.Key, r.Pool, r.Model} }

func (id ruleID) in(rules []config.ExecutorRuleCfg) int {
	return slices.IndexFunc(rules, func(r config.ExecutorRuleCfg) bool { return idOf(r) == id })
}

type ruleView struct {
	config.ExecutorRuleCfg
	Compiled bool `json:"compiled"`
}

func viewOf(r config.ExecutorRuleCfg) ruleView {
	if r.Edited == nil {
		r.Edited = []string{}
	}
	return ruleView{r, r.TextHash == pickrules.TextHash(r.Text)}
}

type account struct {
	Key          string   `json:"key"`
	Host         string   `json:"host"`
	Kind         string   `json:"kind"`
	Identity     string   `json:"identity,omitempty"`
	Pool         string   `json:"pool"`
	Models       []string `json:"models"`
	LeftPct      *float64 `json:"left_pct"`
	HoursToReset *float64 `json:"hours_to_reset"`
}

func splitKey(key string) (host, kind, identity string) {
	host, base, ok := strings.Cut(key, "/")
	if !ok {
		host, base = "local", key
	}
	kind, identity, _ = strings.Cut(base, ":")
	return host, kind, identity
}

func (d *Deps) reading(key, kind, model string) pickrules.Reading {
	q, ok := d.Quotas.Get(key)
	if !ok {
		return pickrules.Reading{}
	}
	return pickrules.ReadingFor(kind, model, &q, d.Quotas.IsStale(key), d.Quotas.NoFiveHour(key), d.Now().UTC())
}

func (d *Deps) accounts(executors []pickrules.Candidate, rules []config.ExecutorRuleCfg) []account {
	type slot struct{ key, pool string }
	models := map[slot]map[string]bool{}
	add := func(s slot, model string) {
		if models[s] == nil {
			models[s] = map[string]bool{}
		}
		if model != "" {
			models[s][model] = true
		}
	}
	for _, e := range executors {
		model := ""
		if e.Model != nil {
			model = *e.Model
		}
		add(slot{e.Key, pickrules.PoolFor(e.Kind, model)}, model)
	}
	for _, r := range rules {
		add(slot{r.Key, r.Pool}, "")
	}
	out := make([]account, 0, len(models))
	for s, set := range models {
		host, kind, identity := splitKey(s.key)
		a := account{Key: s.key, Host: host, Kind: kind, Identity: identity, Pool: s.pool, Models: []string{}}
		for m := range set {
			a.Models = append(a.Models, m)
		}
		slices.Sort(a.Models)
		probe := ""
		if len(a.Models) > 0 {
			probe = a.Models[0]
		}
		if s.pool == config.PoolClaudeGPT && probe == "" {
			probe = "claude-"
		}
		if r := d.reading(s.key, kind, probe); r.Known {
			a.LeftPct, a.HoursToReset = &r.LeftPct, r.HoursToReset
		}
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Key != out[j].Key {
			return out[i].Key < out[j].Key
		}
		return out[i].Pool < out[j].Pool
	})
	return out
}

func list(d *Deps, _ http.ResponseWriter, r *http.Request) (any, error) {
	cfg, err := d.Config.Fresh(r.Context())
	if err != nil {
		return nil, err
	}
	executors, err := d.Executors(r.Context())
	if err != nil {
		return nil, err
	}
	rules := []ruleView{}
	for _, rule := range cfg.ExecutorRules {
		rules = append(rules, viewOf(rule))
	}
	body := map[string]any{"rules": rules, "accounts": d.accounts(executors, cfg.ExecutorRules), "compiler": d.Use(r.Context())}
	maps.Copy(body, orderFields(cfg.PickRuleOrder))
	return body, nil
}

func orderFields(saved []string) map[string]any {
	if saved == nil {
		saved = []string{}
	}
	return map[string]any{"order": saved, "order_effective": pickrules.EffectiveOrder(saved), "order_names": config.PickRuleNames}
}

type putBody struct {
	_          struct{}                   `serde:"PutBody"`
	Order      *[]string                  `json:"order" serde:"default"`
	Key        string                     `json:"key" serde:"default"`
	Pool       string                     `json:"pool" serde:"default"`
	Model      *string                    `json:"model"`
	Text       *string                    `json:"text"`
	Fields     *config.ExecutorRuleFields `json:"fields"`
	ResetEdits *bool                      `json:"reset_edits"`
}

type compileResult struct {
	Called bool   `json:"called"`
	Error  string `json:"error,omitempty"`
}

func (d *Deps) update(ctx context.Context, edit func(rules []config.ExecutorRuleCfg) ([]config.ExecutorRuleCfg, error)) ([]config.ExecutorRuleCfg, error) {
	var after []config.ExecutorRuleCfg
	err := d.Config.Update(ctx, func(cfg *config.Config) error {
		next, err := edit(slices.Clone(cfg.ExecutorRules))
		if err != nil {
			return err
		}
		if err := config.ValidateExecutorRules(next); err != nil {
			return invalid(err.Error())
		}
		cfg.ExecutorRules, after = next, next
		return nil
	})
	return after, err
}

func put(d *Deps, w http.ResponseWriter, r *http.Request) (any, error) {
	var body putBody
	if err := readBody(w, r, &body); err != nil {
		return nil, err
	}
	if body.Order != nil {
		return putOrder(d, r, body)
	}
	id := ruleID{key: body.Key, pool: body.Pool}
	if body.Model != nil {
		id.model = *body.Model
	}
	if body.Text == nil && body.Fields == nil && (body.ResetEdits == nil || !*body.ResetEdits) {
		return nil, invalid("give text, fields or reset_edits")
	}
	var saved config.ExecutorRuleCfg
	_, err := d.update(r.Context(), func(rules []config.ExecutorRuleCfg) ([]config.ExecutorRuleCfg, error) {
		i := id.in(rules)
		if i < 0 {
			i, rules = len(rules), append(rules, config.ExecutorRuleCfg{Key: id.key, Pool: id.pool, Model: id.model})
		}
		rule := rules[i]
		if body.ResetEdits != nil && *body.ResetEdits {
			rule.Edited, rule.TextHash = nil, ""
		}
		if body.Text != nil {
			rule.Text = strings.TrimSpace(*body.Text)
		}
		if f := body.Fields; f != nil {
			next := *f
			next.NotUnderstood = rule.Fields.NotUnderstood
			if next.Use == config.RuleUseNormal {
				next.Use = ""
			}
			rule.Edited = pickrules.EditedFields(rule.Fields, next, rule.Edited)
			rule.Fields = next
		}
		if rule.Text == "" {
			rule.Fields = pickrules.KeepEdited(config.ExecutorRuleFields{}, rule.Fields, rule.Edited)
			rule.TextHash = ""
		}
		rules[i], saved = rule, rule
		return rules, nil
	})
	if err != nil {
		return nil, err
	}
	var result compileResult
	if saved.TextHash != pickrules.TextHash(saved.Text) {
		saved, result, err = d.compile(r.Context(), saved)
		if err != nil {
			return nil, err
		}
	}
	return map[string]any{"rule": viewOf(saved), "compile": result}, nil
}

func putOrder(d *Deps, r *http.Request, body putBody) (any, error) {
	if body.Key != "" || body.Pool != "" || body.Model != nil || body.Text != nil || body.Fields != nil || body.ResetEdits != nil {
		return nil, invalid("order cannot be sent with a rule's key, pool, model, text, fields or reset_edits")
	}
	order := *body.Order
	if err := config.ValidatePickRuleOrder(order); err != nil {
		return nil, invalid(err.Error())
	}
	if len(order) == 0 {
		order = nil
	}
	if err := d.Config.Update(r.Context(), func(cfg *config.Config) error {
		cfg.PickRuleOrder = order
		return nil
	}); err != nil {
		return nil, err
	}
	return orderFields(order), nil
}

func (d *Deps) compile(ctx context.Context, rule config.ExecutorRuleCfg) (config.ExecutorRuleCfg, compileResult, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), compileTimeout)
	defer cancel()
	host, kind, identity := splitKey(rule.Key)
	var name *string
	if identity != "" {
		name = &identity
	}
	models, err := d.Models(ctx, host, kind, name)
	if err != nil {
		slog.Warn("executor rules: models list is unavailable", "host", host, "kind", kind, "error", err)
		models = nil
	}
	fields, problem := pickrules.Compile(ctx, d.API, pickrules.CompileRequest{Kind: kind, Pool: rule.Pool, Models: models, Text: rule.Text})
	result := compileResult{Called: true, Error: problem}
	if problem != "" {
		return rule, result, nil
	}
	saved := rule
	_, err = d.update(ctx, func(rules []config.ExecutorRuleCfg) ([]config.ExecutorRuleCfg, error) {
		i := idOf(rule).in(rules)
		if i < 0 || rules[i].Text != rule.Text {
			return rules, nil
		}
		rules[i].Fields = pickrules.KeepEdited(fields, rules[i].Fields, rules[i].Edited)
		rules[i].TextHash = pickrules.TextHash(rule.Text)
		saved = rules[i]
		return rules, nil
	})
	return saved, result, err
}

func remove(d *Deps, _ http.ResponseWriter, r *http.Request) (any, error) {
	q := r.URL.Query()
	id := ruleID{q.Get("key"), q.Get("pool"), q.Get("model")}
	_, err := d.update(r.Context(), func(rules []config.ExecutorRuleCfg) ([]config.ExecutorRuleCfg, error) {
		i := id.in(rules)
		if i < 0 {
			return nil, errNoRule
		}
		return slices.Delete(rules, i, i+1), nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"deleted": true}, nil
}

type rankedEval struct {
	pickrules.Eval
	Rank int `json:"rank,omitempty"`
}

func ranked(evals []pickrules.Eval) []rankedEval {
	out := make([]rankedEval, len(evals))
	for i, e := range evals {
		out[i].Eval = e
		if e.Drop == "" {
			out[i].Rank = i + 1
		}
	}
	return out
}

func (d *Deps) input(c pickrules.Candidate, tie int) pickrules.Input {
	model := ""
	if c.Model != nil {
		model = *c.Model
	}
	reading := d.reading(c.Key, c.Kind, model)
	if c.Judged {
		reading.Blocked = ""
	}
	return pickrules.Input{ID: c.ID, Name: c.Name, Key: c.Key, Pool: pickrules.PoolFor(c.Kind, model), Model: model,
		State: c.State, Tie: tie, Reading: reading, Excluded: c.Excluded, Queue: c.Queue, OnTrack: c.OnTrack, OffTier: c.OffTier}
}

func preview(d *Deps, _ http.ResponseWriter, r *http.Request) (any, error) {
	cfg, err := d.Config.Fresh(r.Context())
	if err != nil {
		return nil, err
	}
	if project := r.URL.Query().Get("project_id"); project != "" {
		return d.previewProject(r.Context(), project, cfg.ExecutorRules, cfg.PickRuleOrder)
	}
	executors, err := d.Executors(r.Context())
	if err != nil {
		return nil, err
	}
	seen := map[ruleID]bool{}
	var inputs []pickrules.Input
	for _, e := range executors {
		in := d.input(e, len(inputs))
		id := ruleID{in.Key, in.Pool, in.Model}
		if seen[id] {
			continue
		}
		seen[id] = true
		inputs = append(inputs, in)
	}
	return map[string]any{
		"small": pickrules.Rank(inputs, cfg.ExecutorRules, "", cfg.PickRuleOrder),
		"hard":  pickrules.Rank(inputs, cfg.ExecutorRules, pickrules.SizeHard, cfg.PickRuleOrder),
		"order": pickrules.EffectiveOrder(cfg.PickRuleOrder),
	}, nil
}

func (d *Deps) previewProject(ctx context.Context, project string, rules []config.ExecutorRuleCfg, saved []string) (any, error) {
	executors, err := d.ProjectExecutors(ctx, project)
	if err != nil {
		return nil, err
	}
	inputs := make([]pickrules.Input, len(executors))
	for i, e := range executors {
		inputs[i] = d.input(e, e.Tie)
	}
	return map[string]any{
		"small":     ranked(pickrules.Rank(inputs, rules, "", saved)),
		"hard":      ranked(pickrules.Rank(inputs, rules, pickrules.SizeHard, saved)),
		"has_rules": len(rules) > 0,
		"order":     pickrules.EffectiveOrder(saved),
	}, nil
}

const (
	markActual  = "actual"
	markRule    = "rule"
	markNeither = "neither"
)

type summary struct {
	Total   int `json:"total"`
	Agree   int `json:"agree"`
	Marked  int `json:"marked"`
	Rule    int `json:"rule_right"`
	Actual  int `json:"actual_right"`
	Neither int `json:"neither_right"`
}

func shadow(d *Deps, _ http.ResponseWriter, r *http.Request) (any, error) {
	rows, err := d.Log.Rows()
	if err != nil {
		return nil, err
	}
	outcomes, err := joinOutcomes(r.Context(), d.Store, rows)
	if err != nil {
		slog.Warn("executor pick shadow outcomes were not joined", "error", err)
		outcomes = make([]*Outcome, len(rows))
	}
	var s summary
	s.Total = len(rows)
	for _, row := range rows {
		agree := row.Actual != "" && row.Actual == row.Choice
		if agree {
			s.Agree++
		}
		switch row.Mark {
		case markRule:
			s.Rule++
		case markActual:
			s.Actual++
		case markNeither:
			s.Neither++
		default:
			continue
		}
		s.Marked++
	}
	out := make([]shadowRow, len(rows))
	for i := range rows {
		out[i] = shadowRow{Row: rows[i], Outcome: outcomes[i]}
	}
	slices.Reverse(out)
	return map[string]any{"rows": out, "summary": s}, nil
}

type markBody struct {
	_    struct{} `serde:"MarkBody"`
	Mark string   `json:"mark"`
}

func mark(d *Deps, w http.ResponseWriter, r *http.Request) (any, error) {
	var body markBody
	if err := readBody(w, r, &body); err != nil {
		return nil, err
	}
	switch body.Mark {
	case "", markActual, markRule, markNeither:
	default:
		return nil, invalid("mark must be actual, rule, neither or empty")
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return nil, failure{http.StatusNotFound, "row"}
	}
	if err := d.Log.SetMark(id, body.Mark); errors.Is(err, pickrules.ErrNoRow) {
		return nil, failure{http.StatusNotFound, "row"}
	} else if err != nil {
		return nil, err
	}
	return map[string]any{"id": id, "mark": body.Mark}, nil
}
