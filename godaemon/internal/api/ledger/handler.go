package ledger

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	store "github.com/Eden-Sun/agents-manager/godaemon/internal/ledger"
)

const (
	group         = "ledger"
	actorUser     = "user"
	maxTitleChars = 200
)

var deploy atomic.Pointer[store.Deploy]

func ConfigureDeploy(d *store.Deploy) bool {
	if !d.Ready() {
		return false
	}
	deploy.Store(d)
	return true
}

func ResetDeploy() { deploy.Store(nil) }

type updated struct {
	ProjectID       string  `json:"project_id"`
	SourceMessageID *string `json:"source_message_id"`
	ItemID          string  `json:"item_id"`
}

func trimmed(v *string) *string {
	if v == nil {
		return nil
	}
	if t := strings.TrimSpace(*v); t != "" {
		return &t
	}
	return nil
}

func orEmpty(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func checkTitle(raw *string) (string, error) {
	t := strings.TrimSpace(orEmpty(raw))
	if t == "" {
		return "", store.BadField("title", "required")
	}
	if utf8.RuneCountInString(t) > maxTitleChars {
		return "", store.BadField("title", "at most 200 chars")
	}
	return t, nil
}

func liveProject(ctx context.Context, d *sql.DB, projectID string) (path string, err error) {
	var deleted sql.NullString
	err = d.QueryRowContext(ctx, "SELECT path, deleted_at FROM projects WHERE id = ?", projectID).Scan(db.StrictDests(&path, &deleted)...)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && deleted.Valid) {
		return "", &apierr.Error{Status: http.StatusNotFound, Body: map[string]any{"error": "not_found", "what": "project"}}
	}
	return path, err
}

func forbidden(reason string) *apierr.Error {
	return &apierr.Error{Status: http.StatusForbidden, Body: map[string]any{"error": "forbidden", "reason": reason}}
}

func callerInProject(ctx context.Context, d *sql.DB, p auth.Principal, projectID string) error {
	switch p.Kind {
	case auth.User:
		return nil
	case auth.Bot, auth.Child:
	case auth.Unauthenticated, auth.Service:
		return forbidden("user_or_project_bot")
	}
	id, _ := p.CallerBot()
	var own string
	var deleted sql.NullString
	err := d.QueryRowContext(ctx, "SELECT project_id, deleted_at FROM bots WHERE id = ?", id).Scan(db.StrictDests(&own, &deleted)...)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && deleted.Valid) {
		return forbidden("unknown_bot")
	}
	if err != nil {
		return err
	}
	if own != projectID {
		return forbidden("cross_project")
	}
	return nil
}

func requireWriter(ctx context.Context, d *sql.DB, p auth.Principal, projectID string) (actor string, err error) {
	if err := callerInProject(ctx, d, p, projectID); err != nil {
		return "", err
	}
	if p.Kind == auth.User {
		return actorUser, nil
	}
	if p.Kind != auth.Bot {
		return "", forbidden("role_required")
	}
	ok, err := store.IsProjectManagementActor(ctx, d, projectID, p.BotID)
	if err != nil {
		return "", err
	}
	if !ok {
		e := forbidden("role_required")
		e.Body["message"] = "承諾帳本只有專案管理入口（manager、代班副管理者、母子模式的頂層 bot）與使用者能寫；其他成員與 child 只能讀"
		return "", e
	}
	return "bot:" + p.BotID, nil
}

func principalOf(r *http.Request) auth.Principal {
	p, _ := auth.FromContext(r.Context())
	return p
}

func respond(w http.ResponseWriter, r *http.Request, body any, err error) {
	var own *apierr.Error
	switch {
	case errors.Is(err, store.ErrNeedsRust):
		deps.NotWired(w, r)
	case errors.As(err, &own):
		own.Write(w)
	case err != nil:
		apierr.FromWrite(err).Write(w)
	default:
		apierr.JSON(w, http.StatusOK, body)
	}
}

func list(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("id")
	var status, owner, source *string
	if !axumbody.Path(w, r, "id") || !axumbody.Query(w, r, axumjson.Option("status", &status), axumjson.Option("owner", &owner), axumjson.Option("source_message_id", &source)) {
		return
	}
	body, err := listBody(r.Context(), deps.DB(), principalOf(r), projectID, trimmed(status), trimmed(owner), trimmed(source))
	respond(w, r, body, err)
}

func listBody(ctx context.Context, d *sql.DB, p auth.Principal, projectID string, status, owner, source *string) (any, error) {
	if err := callerInProject(ctx, d, p, projectID); err != nil {
		return nil, err
	}
	path, err := liveProject(ctx, d, projectID)
	if err != nil {
		return nil, err
	}
	rows, err := d.QueryContext(ctx, "SELECT "+store.Columns+" FROM ledger_items WHERE project_id = ? ORDER BY code_no", projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []store.Item
	for rows.Next() {
		item, err := store.Scan(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var wanted []string
	switch {
	case status == nil || *status == "all":
	case *status == "open":
		wanted = store.VisibleOpenStatuses
	default:
		for _, s := range strings.Split(*status, ",") {
			s = strings.TrimSpace(s)
			if !slices.Contains(store.Statuses, s) {
				return nil, store.BadField("status", "open, all, or comma-separated statuses")
			}
			wanted = append(wanted, s)
		}
	}
	deployState, deployKnown := deploy.Load().For(ctx, path)
	items := []store.View{}
	counts := map[string]int{"untriaged": 0, "following": 0, "clarifying": 0, "answered": 0, "done": 0, "orphaned": 0}
	for _, it := range all {
		if _, counted := counts[it.Status]; counted && it.Status != "orphaned" {
			counts[it.Status]++
		}
		if slices.Contains(store.OpenStatuses, it.Status) && it.OwnerBotID == nil {
			counts["orphaned"]++
		}
		if wanted != nil && !slices.Contains(wanted, it.Status) {
			continue
		}
		if owner != nil && !(*owner == "unassigned" && it.OwnerBotID == nil) && !(*owner != "unassigned" && it.OwnerBotID != nil && *it.OwnerBotID == *owner) {
			continue
		}
		if source != nil && (it.SourceMessageID == nil || *it.SourceMessageID != *source) {
			continue
		}
		view := it.View()
		if it.MayHaveDeployState() {
			if !deployKnown {
				return nil, store.ErrNeedsRust
			}
			view.DeployState = deployState(ctx, it)
		}
		items = append(items, view)
	}
	return map[string]any{"items": items, "counts": counts}, nil
}

type childBody struct {
	_           struct{} `serde:"ChildIn,deny_unknown_fields"`
	Title       string   `json:"title"`
	Status      *string  `json:"status"`
	OwnerBotID  *string  `json:"owner_bot_id"`
	Deliverable *string  `json:"deliverable"`
	NextStep    *string  `json:"next_step"`
	WaitFor     *string  `json:"wait_for"`
	DueAt       *string  `json:"due_at"`
}

type createBody struct {
	_               struct{}     `serde:"CreateIn,deny_unknown_fields"`
	SourceMessageID *string      `json:"source_message_id"`
	Title           *string      `json:"title"`
	Status          *string      `json:"status"`
	OwnerBotID      *string      `json:"owner_bot_id"`
	Deliverable     *string      `json:"deliverable"`
	NextStep        *string      `json:"next_step"`
	WaitFor         *string      `json:"wait_for"`
	DueAt           *string      `json:"due_at"`
	RelayRequestID  *string      `json:"relay_request_id"`
	Items           *[]childBody `json:"items"`
}

type patchBody struct {
	_               struct{} `serde:"PatchIn,deny_unknown_fields"`
	Op              *string  `json:"op"`
	ExpectedVersion int64    `json:"expected_version"`
	Title           *string  `json:"title"`
	Status          *string  `json:"status"`
	OwnerBotID      *string  `json:"owner_bot_id"`
	Deliverable     *string  `json:"deliverable"`
	NextStep        *string  `json:"next_step"`
	WaitFor         *string  `json:"wait_for"`
	DueAt           *string  `json:"due_at"`
	MergedIntoID    *string  `json:"merged_into_id"`
	CloseReason     *string  `json:"close_reason"`
	DeploySHA       *string  `json:"deploy_sha"`
}

func writePool(w http.ResponseWriter, r *http.Request) (*sql.DB, bool) {
	if !deps.CanEmit() {
		deps.NotWired(w, r)
		return nil, false
	}
	rw, err := db.SharedRW(deps.Current().DataDir)
	if err != nil {
		slog.Warn("ledger 寫入池開不起來", "error", err)
		deps.Fail(w, r, err)
		return nil, false
	}
	return rw, true
}

func create(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("id")
	var b createBody
	if !axumbody.Path(w, r, "id") || !axumbody.Read(w, r, &b) {
		return
	}
	rw, ok := writePool(w, r)
	if !ok {
		return
	}
	body, err := createItems(r.Context(), deps.DB(), rw, principalOf(r), projectID, b)
	respond(w, r, body, err)
}

func createItems(ctx context.Context, ro, rw *sql.DB, p auth.Principal, projectID string, b createBody) (any, error) {
	if _, err := liveProject(ctx, ro, projectID); err != nil {
		return nil, err
	}
	actor, err := requireWriter(ctx, ro, p, projectID)
	if err != nil {
		return nil, err
	}
	source := trimmed(b.SourceMessageID)
	if source != nil {
		var one int
		err := ro.QueryRowContext(ctx, store.MessageInProject, *source, projectID).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, store.BadField("source_message_id", "not a message of this project")
		}
		if err != nil {
			return nil, err
		}
	}
	var inputs []store.NewItem
	if b.Items != nil {
		if source == nil {
			return nil, store.BadField("source_message_id", "required when items is given")
		}
		if len(*b.Items) == 0 {
			return nil, store.BadField("items", "at least one item")
		}
		for _, c := range *b.Items {
			title, err := checkTitle(&c.Title)
			if err != nil {
				return nil, err
			}
			inputs = append(inputs, store.NewItem{Title: title, Status: trimmed(c.Status), OwnerBotID: trimmed(c.OwnerBotID),
				Deliverable: orEmpty(trimmed(c.Deliverable)), NextStep: orEmpty(trimmed(c.NextStep)), WaitFor: trimmed(c.WaitFor), DueAt: trimmed(c.DueAt)})
		}
	} else {
		title, err := checkTitle(b.Title)
		if err != nil {
			return nil, err
		}
		inputs = []store.NewItem{{Title: title, Status: trimmed(b.Status), OwnerBotID: trimmed(b.OwnerBotID),
			Deliverable: orEmpty(trimmed(b.Deliverable)), NextStep: orEmpty(trimmed(b.NextStep)), WaitFor: trimmed(b.WaitFor), DueAt: trimmed(b.DueAt),
			RelayRequestID: trimmed(b.RelayRequestID)}}
	}
	var made []store.Item
	if err := db.WithWriteTx(ctx, rw, func(tx *sql.Tx) error {
		var err error
		if b.Items != nil {
			made, err = store.SplitInTx(ctx, tx, projectID, actor, *source, inputs)
			return err
		}
		item, err := store.CommitInTx(ctx, tx, projectID, actor, source, inputs[0])
		made = []store.Item{item}
		return err
	}); err != nil {
		return nil, err
	}
	views := make([]store.View, 0, len(made))
	for _, item := range made {
		deps.EmitAfterCommit("ledger_updated", updated{projectID, source, item.ID})()
		views = append(views, item.View())
	}
	return map[string]any{"items": views}, nil
}

func patch(w http.ResponseWriter, r *http.Request) {
	projectID, ref := r.PathValue("id"), r.PathValue("item_id")
	var b patchBody
	if !axumbody.Path(w, r, "id", "item_id") || !axumbody.Read(w, r, &b) {
		return
	}
	rw, ok := writePool(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	path, err := liveProject(ctx, deps.DB(), projectID)
	if err != nil {
		respond(w, r, nil, err)
		return
	}
	caller := principalOf(r)
	actor, err := requireWriter(ctx, deps.DB(), caller, projectID)
	if err != nil {
		respond(w, r, nil, err)
		return
	}
	deployState, deployKnown := deploy.Load().For(ctx, path)
	p := store.Patch{Op: "update", DeployStateKnown: deployKnown}
	if v := trimmed(b.Op); v != nil {
		p.Op = *v
	}
	switch p.Op {
	case "update":
		p.Title, p.Status, p.Deliverable, p.NextStep, p.WaitFor = trimmed(b.Title), trimmed(b.Status), b.Deliverable, b.NextStep, b.WaitFor
		p.DueAt, p.OwnerBotID, p.CloseReason, p.DeploySHA = trimmed(b.DueAt), trimmed(b.OwnerBotID), trimmed(b.CloseReason), b.DeploySHA
	case "claim":
		if p.OwnerBotID = trimmed(b.OwnerBotID); p.OwnerBotID == nil && caller.Kind == auth.Bot {
			p.OwnerBotID = &caller.BotID
		}
		if p.OwnerBotID == nil {
			respond(w, r, nil, store.BadField("owner_bot_id", "required for claim"))
			return
		}
	case "handback":
		p.OwnerBotID = trimmed(b.OwnerBotID)
	case "merge":
		into := trimmed(b.MergedIntoID)
		if into == nil {
			respond(w, r, nil, store.BadField("merged_into_id", "required for merge"))
			return
		}
		p.MergeInto = *into
	case "cancel":
		reason := "cancelled"
		if v := trimmed(b.CloseReason); v != nil {
			reason = *v
		}
		p.CloseReason = &reason
	default:
		respond(w, r, nil, store.BadField("op", "update, claim, handback, merge or cancel"))
		return
	}
	var item store.Item
	if err := db.WithWriteTx(ctx, rw, func(tx *sql.Tx) error {
		var err error
		item, err = store.PatchInTx(ctx, tx, projectID, ref, b.ExpectedVersion, actor, p)
		return err
	}); err != nil {
		respond(w, r, nil, err)
		return
	}
	deps.EmitAfterCommit("ledger_updated", updated{projectID, item.SourceMessageID, item.ID})()
	view := item.View()
	if deployKnown {
		view.DeployState = deployState(ctx, item)
	}
	respond(w, r, view, nil)
}

func init() {
	const base = "/api/projects/{id}/ledger"
	deps.RouteGroup(base, group, deps.UserAndBot, http.HandlerFunc(list))
	deps.RouteWrite(http.MethodPost, base, group, deps.UserAndBot, http.HandlerFunc(create))
	deps.RouteWrite(http.MethodPatch, base+"/{item_id}", group, deps.UserAndBot, http.HandlerFunc(patch))
}
