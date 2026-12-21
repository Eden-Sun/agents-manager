package miscreads

import (
	"net/http"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
)

type serviceTier struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

type staticModel struct {
	ID            string        `json:"id"`
	DisplayName   string        `json:"display_name"`
	Description   string        `json:"description"`
	IsDefault     bool          `json:"is_default"`
	DefaultEffort string        `json:"default_effort"`
	Efforts       []string      `json:"efforts"`
	ServiceTiers  []serviceTier `json:"service_tiers"`
}

type staticList struct {
	Kind      string        `json:"kind"`
	Host      string        `json:"host"`
	Source    string        `json:"source"`
	FetchedAt string        `json:"fetched_at"`
	Models    []staticModel `json:"models"`
}

type kindDisabled struct {
	Error  string `json:"error"`
	Reason string `json:"reason"`
	Host   string `json:"host"`
	Kind   string `json:"kind"`
}

var displayNames = map[string]string{
	config.APIBotModel:       "Claude Opus 5.6",
	config.APIBotOpus55Model: "Claude Opus 5.5",
	config.APIBotFableModel:  "Claude Fable 5.2",
	"gpt-6.2-astra":          "GPT-6.2 Astra",
	"gpt-6.2-sol":            "GPT-6.2 Sol",
	"gpt-6-luna":             "GPT-6 Luna",
}

func apiBotModels(kind string) (staticList, bool) {
	def, effort, ok := config.APIBotDefaults(kind)
	if !ok {
		return staticList{}, false
	}
	ids := config.OpenAIAPIBotModels
	tiers := []serviceTier{}
	if kind == kinds.ClaudeAPI {
		ids = []string{config.APIBotModel, config.APIBotOpus55Model, config.APIBotFableModel}
	}
	rows := make([]staticModel, 0, len(ids))
	for _, id := range ids {
		name, known := displayNames[id]
		efforts := config.EffortsForKind(kind)
		if kind == kinds.OpenAIAPI {
			var listed bool
			efforts, listed = config.OpenAIAPIEffortsForModel(id)
			known = known && listed
		}
		if !known {
			return staticList{}, false
		}
		rowTiers := tiers
		if kind == kinds.ClaudeAPI && config.APIBotFastSupported(id) {
			rowTiers = []serviceTier{{ID: "fast", Name: "fast", Description: "speed=fast（單價 2 倍）"}}
		}
		rows = append(rows, staticModel{ID: id, DisplayName: name, IsDefault: id == def, DefaultEffort: effort, Efforts: efforts, ServiceTiers: rowTiers})
	}
	return staticList{Kind: kind, Host: localHost, Source: "static", FetchedAt: db.Now(), Models: rows}, true
}

func models(w http.ResponseWriter, r *http.Request) {
	if current.Load() != nil {
		serve(listModels).ServeHTTP(w, r)
		return
	}
	q := plainQuery(r)
	if _, err := modelsQuery(r); err != nil || flag(q["refresh"]) {
		deps.Proxy(w, r)
		return
	}
	if list, ok := apiBotModels(q["kind"]); ok {
		write(w, http.StatusOK, list)
		return
	}
	host := localHost
	if strings.TrimSpace(q["host"]) != "" {
		host = q["host"]
	} else if flag(q["self_host"]) {
		deps.Proxy(w, r)
		return
	}
	if host != localHost || !slices.Contains(config.CLIKinds, q["kind"]) || !localKindDisabled(r, q["kind"]) {
		deps.Proxy(w, r)
		return
	}
	write(w, http.StatusConflict, kindDisabled{Error: "conflict", Reason: "kind_disabled", Host: host, Kind: q["kind"]})
}

func modelsQuery(r *http.Request) (string, error) {
	var kind string
	err := axumjson.Query(r, axumjson.Need("kind", &kind), axumjson.Option("host", new(*string)), axumjson.Option("self_host", new(*string)),
		axumjson.Option("refresh", new(*string)), axumjson.Option("identity", new(*string)))
	return kind, err
}

func localKindDisabled(r *http.Request, kind string) bool {
	var disabled int64
	err := deps.DB().QueryRowContext(r.Context(), `SELECT disabled FROM kind_prefs WHERE host = ? AND kind = ?`, localHost, kind).Scan(db.StrictDests(&disabled)...)
	return err == nil && disabled != 0
}
