package contract

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
)

const RoleFixture = "fixtures/role_matrix.json"

const RoleShareToken = "zr-share-visitor-token-0123456789abcdefghijk"

const roleStamp = "2026-12-01T00:00:00.000Z"

type RolePrincipal struct {
	Name, BotID, Token string
}

var RolePrincipals = []RolePrincipal{
	{Name: "user"},
	{Name: "self", BotID: "$BOT_B", Token: "zr-token-b"},
	{Name: "other", BotID: "$BOT_A", Token: "$BOT_A_TOKEN"},
	{Name: "child"},
	{Name: "executor", BotID: "zr-exe", Token: "zr-token-exe"},
	{Name: "manager", BotID: "zr-mgr", Token: "zr-token-mgr"},
	{Name: "deputy", BotID: "zr-dep", Token: "zr-token-dep"},
	{Name: "specialist", BotID: "zr-spc", Token: "zr-token-spc"},
	{Name: "advisor", BotID: "zr-adv", Token: "zr-token-adv"},
	{Name: "agm", BotID: "zr-agm", Token: "zr-token-agm"},
	{Name: "caged", BotID: "zr-cage", Token: "zr-token-cage"},
	{Name: "share"},
	{Name: "none"},
	{Name: "stopped", BotID: "zr-stp", Token: "zr-token-stp"},
	{Name: "stale", BotID: "zr-stp", Token: "zr-token-stp-before-rotation"},
}

func RoleSeedSQL(botB, projectB string) []string {
	sum := sha256.Sum256([]byte(RoleShareToken))
	bot := func(id, project, role string) string {
		r := "NULL"
		if role != "" {
			r = "'" + role + "'"
		}
		token := strings.Replace(id, "zr-", "zr-token-", 1)
		return fmt.Sprintf("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at,managed_by,role) VALUES('%s','%s','%s','claude','%s','%s','user',%s)", id, project, id, token, roleStamp, r)
	}
	return []string{
		fmt.Sprintf("UPDATE bots SET hook_token='zr-token-b' WHERE id='%s'", botB),
		fmt.Sprintf("INSERT INTO projects(id,path,label,created_at) VALUES('zr-pagm','/tmp/zr-pagm','zr-pagm','%s')", roleStamp),
		bot("zr-exe", projectB, "executor"),
		bot("zr-mgr", projectB, "manager"),
		bot("zr-dep", projectB, "advisor"),
		bot("zr-spc", projectB, "specialist"),
		bot("zr-adv", projectB, "advisor"),
		bot("zr-agm", "zr-pagm", ""),
		bot("zr-cage", projectB, ""),
		bot("zr-stp", projectB, ""),
		fmt.Sprintf("UPDATE projects SET mode='expert', deputy_bot_id='zr-dep', deputy_after_sec=180 WHERE id='%s'", projectB),
		fmt.Sprintf("INSERT OR IGNORE INTO supervisors(id,identity,effort,active_model,created_at,updated_at) VALUES('AGM','cc0','low','fable','%s','%s')", roleStamp, roleStamp),
		"UPDATE supervisors SET bot_id='zr-agm', project_id='zr-pagm' WHERE id='AGM'",
		fmt.Sprintf("INSERT INTO shared_bots(bot_id,profile,workspace,created_at) VALUES('zr-cage','restricted','/tmp/zr-cage','%s')", roleStamp),
		fmt.Sprintf("INSERT INTO bot_shares(bot_id,token_hash,token_hint,created_at,token) VALUES('zr-cage','%s','zr-s','%s','%s')", hex.EncodeToString(sum[:]), roleStamp, RoleShareToken),
		fmt.Sprintf("INSERT INTO runs(id,bot_id,state,started_at,ended_at) VALUES('zr-stp-run','zr-stp','stopped','%s','%s')", roleStamp, roleStamp),
		fmt.Sprintf("INSERT INTO relay_requests(id,from_bot_id,to_bot_id,client_request_id,prompt_text,attachments_json,state,created_at,redirected_from,redirected_at) VALUES('zr-dep-relay','zr-exe','zr-dep','zr-dep-crid','x','[]','pending','%s','zr-mgr','%s')", roleStamp, roleStamp),
	}
}

var roleRefreshProbes = []RoleRequest{
	{Method: http.MethodGet, Path: "/api/quota", Target: "/api/quota?refresh=1", Body: "{}"},
	{Method: http.MethodGet, Path: "/api/models", Target: "/api/models?kind=codex&refresh=1", Body: "{}"},
}

type RoleRequest struct {
	Method    string `json:"method"`
	Path      string `json:"path"`
	Principal string `json:"principal"`
	Target    string `json:"target"`
	Body      string `json:"body"`
}

type RoleRow struct {
	RoleRequest
	Status int    `json:"status"`
	Reason string `json:"reason,omitempty"`
}

var writeMissing = strings.NewReplacer(
	"$BOT_B", "zr-missing-bot", "$PROJECT_B", "zr-missing-project",
	"/hosts/local/", "/hosts/zr-missing-host/", "/hosts/local", "/hosts/zr-missing-host",
	"/identities/cc0", "/identities/zr-missing-identity",
	"turn-b", "zr-missing-turn", "att-b", "zr-missing-att", "asg-b", "zr-missing-asg", "inbox-b", "zr-missing-inbox",
	"pane-b", "zr-missing-pane", "L-probe", "zr-missing-item", "draft-key", "zr-missing-draft",
)

func RoleRequests(cases []Case) []RoleRequest {
	seen := map[string]bool{}
	var base []RoleRequest
	for _, c := range cases {
		if c.Principal != "bot" || c.Upgrade || strings.HasPrefix(c.Path, "/internal/") {
			continue
		}
		r := RoleRequest{Method: c.Method, Path: c.Path, Target: c.Target, Body: c.Body}
		if c.Method != http.MethodGet && c.Method != http.MethodHead {
			r.Target, r.Body = writeMissing.Replace(c.Target), writeMissing.Replace(c.Body)
			if c.Method == http.MethodPost && c.Path == "/api/bots/{id}/share" {
				r.Body = `{"enabled":false}`
			} else if c.Method == http.MethodPost && c.Path == "/api/pending-questions/translate" {
				r.Body = `{"questions":[]}`
			} else if r.Target == c.Target && !strings.HasPrefix(c.Path, "/relay/") && !strings.HasPrefix(c.Path, "/hook/") && !strings.HasPrefix(c.Path, "/build-slots/") {
				r.Body = "{"
			}
		}
		key := r.Method + " " + r.Target
		if seen[key] {
			continue
		}
		seen[key] = true
		base = append(base, r)
	}
	base = append(base, roleRefreshProbes...)
	out := make([]RoleRequest, 0, len(base)*len(RolePrincipals))
	for _, p := range RolePrincipals {
		for _, r := range base {
			r.Principal = p.Name
			out = append(out, r)
		}
	}
	return out
}

type RoleIDs struct {
	BaseURL, BotA, BotAToken, BotB, ProjectB, UIToken, ChildSpawn, ChildToken string
}

func (ids RoleIDs) Request(r RoleRequest) (*http.Request, error) {
	fill := strings.NewReplacer("$BOT_A_TOKEN", ids.BotAToken, "$BOT_A", ids.BotA, "$BOT_B", ids.BotB, "$PROJECT_B", ids.ProjectB)
	req, err := http.NewRequest(r.Method, ids.BaseURL+fill.Replace(r.Target), strings.NewReader(fill.Replace(r.Body)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "contract-roles")
	switch r.Principal {
	case "user":
		req.Header.Set("X-AM-Token", ids.UIToken)
	case "child":
		req.Header.Set("X-AM-Child-Spawn-Id", ids.ChildSpawn)
		req.Header.Set("X-AM-Child-Token", ids.ChildToken)
	case "share":
		req.Header.Set("X-AM-Token", RoleShareToken)
	case "none":
	default:
		p, ok := rolePrincipal(r.Principal)
		if !ok {
			return nil, fmt.Errorf("unknown principal %q", r.Principal)
		}
		req.Header.Set("X-AM-Bot-Id", fill.Replace(p.BotID))
		req.Header.Set("X-AM-Bot-Token", fill.Replace(p.Token))
	}
	return req, nil
}

func rolePrincipal(name string) (RolePrincipal, bool) {
	for _, p := range RolePrincipals {
		if p.Name == name {
			return p, true
		}
	}
	return RolePrincipal{}, false
}

func ReasonOf(body []byte) string {
	var v struct {
		Reason any `json:"reason"`
		Error  any `json:"error"`
		What   any `json:"what"`
	}
	if json.Unmarshal(body, &v) != nil {
		return ""
	}
	if v.What == "route" {
		return "route_not_found"
	}
	if s, ok := v.Reason.(string); ok && s != "" {
		return s
	}
	if s, ok := v.Error.(string); ok {
		return s
	}
	return ""
}

func Verdict(method string, status int, reason string) string {
	switch {
	case status == http.StatusUnauthorized:
		return "401"
	case status == http.StatusForbidden:
		return "403 " + reason
	case status == http.StatusNotFound && method == http.MethodGet:
		return "404"
	}
	return "pass"
}

func (r RoleRow) Key() string { return r.Principal + " " + r.Method + " " + r.Target }

func LoadRoleRows(path string) ([]RoleRow, error) {
	var rows []RoleRow
	err := readJSON(path, &rows)
	return rows, err
}

func WriteRoleRows(path string, rows []RoleRow) error {
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Key() < rows[j].Key() })
	var b strings.Builder
	b.WriteString("[\n")
	for i, r := range rows {
		line, err := json.Marshal(r)
		if err != nil {
			return err
		}
		b.Write(line)
		if i < len(rows)-1 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}
	b.WriteString("]\n")
	return os.WriteFile(path, []byte(b.String()), 0o644)
}

func CompareRoleRows(want []RoleRow, got map[string]RoleRow) []string {
	var diffs []string
	for _, w := range want {
		g, ok := got[w.Key()]
		if !ok {
			diffs = append(diffs, w.Key()+": not sent")
			continue
		}
		if Verdict(w.Method, w.Status, w.Reason) != Verdict(g.Method, g.Status, g.Reason) {
			diffs = append(diffs, fmt.Sprintf("%s: Rust %d %s, Go %d %s", w.Key(), w.Status, w.Reason, g.Status, g.Reason))
		}
	}
	return diffs
}

var refusedBeforeTheBody = map[string]string{
	"/api/deploy/now":                          "ui_only",
	"/api/update-chain":                        "ui_only",
	"/api/services/daemon-swap/restart-window": "service_only",
	"/api/services/herdr-upgrade/notify":       "service_only",
	"/api/supervisor/herdr-maintenance/open":   "role_required",
	"/api/supervisor/herdr-maintenance/end":    "role_required",
}

func IsStricterGoAuthz(r RoleRow) bool {
	if r.Status != http.StatusForbidden {
		return false
	}
	switch {
	case r.Method == http.MethodGet && (r.Path == "/api/bots/{id}/composer-draft" || r.Path == "/api/bots/{id}/pending-question"):
		return (r.Principal == "self" || r.Principal == "manager") && r.Reason == "user_only"
	case r.Method == http.MethodPost && r.Path == "/api/hosts/{name}/herdr-update":
		return r.Principal != "user" && r.Principal != "none" && r.Principal != "share" && r.Principal != "stale" && r.Reason == "ui_only"
	case r.Method == http.MethodPost && refusedBeforeTheBody[r.Path] != "":
		return r.Principal != "user" && r.Principal != "none" && r.Principal != "share" && r.Principal != "stale" && r.Reason == refusedBeforeTheBody[r.Path]
	case r.Principal == "child" && r.Method == http.MethodGet && (r.Path == "/api/search/messages" || r.Path == "/api/supervisor" || strings.HasPrefix(r.Path, "/api/supervisor/")):
		return r.Reason == "user_only" || r.Reason == "role_required"
	}
	return false
}
