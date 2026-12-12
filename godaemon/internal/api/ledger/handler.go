package ledger

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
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

func ConfigureDeploy(d *store.Deploy) { deploy.Store(d) }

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
	err = d.QueryRowContext(ctx, "SELECT path, deleted_at FROM projects WHERE id = ?", projectID).Scan(&path, &deleted)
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
	err := d.QueryRowContext(ctx, "SELECT project_id, deleted_at FROM bots WHERE id = ?", id).Scan(&own, &deleted)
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
		deps.Proxy(w, r)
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
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || !utf8.ValidString(projectID) {
		deps.Proxy(w, r)
		return
	}
	var params [3]*string
	for i, name := range []string{"status", "owner", "source_message_id"} {
		values := q[name]
		if len(values) > 1 || (len(values) == 1 && !utf8.ValidString(values[0])) {
			deps.Proxy(w, r)
			return
		}
		if len(values) == 1 {
			params[i] = trimmed(&values[0])
		}
	}
	body, err := listBody(r.Context(), deps.DB(), principalOf(r), projectID, params[0], params[1], params[2])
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

type createBody struct {
	source, title, status, owner, deliverable, nextStep, waitFor, dueAt, relayRequestID *string
	items                                                                               []childBody
	hasItems                                                                            bool
}

type childBody struct {
	title                                                string
	status, owner, deliverable, nextStep, waitFor, dueAt *string
}

func decodeCreate(r *http.Request) (b createBody, ok bool) {
	var raw json.RawMessage
	if !axumjson.Decode(r, map[string]axumjson.Field{
		"source_message_id": {Dst: &b.source}, "title": {Dst: &b.title}, "status": {Dst: &b.status},
		"owner_bot_id": {Dst: &b.owner}, "deliverable": {Dst: &b.deliverable}, "next_step": {Dst: &b.nextStep},
		"wait_for": {Dst: &b.waitFor}, "due_at": {Dst: &b.dueAt}, "relay_request_id": {Dst: &b.relayRequestID},
		"items": {Dst: &raw},
	}) {
		return b, false
	}
	if raw == nil || string(raw) == "null" {
		return b, true
	}
	var children []json.RawMessage
	if json.Unmarshal(raw, &children) != nil {
		return b, false
	}
	b.hasItems = true
	for _, child := range children {
		var c childBody
		if !axumjson.DecodeObject(child, map[string]axumjson.Field{
			"title": {Dst: &c.title, Required: true}, "status": {Dst: &c.status}, "owner_bot_id": {Dst: &c.owner},
			"deliverable": {Dst: &c.deliverable}, "next_step": {Dst: &c.nextStep}, "wait_for": {Dst: &c.waitFor}, "due_at": {Dst: &c.dueAt},
		}) {
			return b, false
		}
		b.items = append(b.items, c)
	}
	return b, true
}

func writePool(w http.ResponseWriter, r *http.Request) (*sql.DB, bool) {
	if deps.CanEmit() {
		rw, err := db.SharedRW(deps.Current().DataDir)
		if err == nil {
			return rw, true
		}
		slog.Warn("ledger 寫入池開不起來，轉給 Rust", "error", err)
	}
	deps.Proxy(w, r)
	return nil, false
}

func create(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("id")
	if !utf8.ValidString(projectID) {
		deps.Proxy(w, r)
		return
	}
	b, ok := decodeCreate(r)
	if !ok {
		deps.Proxy(w, r)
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
	source := trimmed(b.source)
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
	if b.hasItems {
		if source == nil {
			return nil, store.BadField("source_message_id", "required when items is given")
		}
		if len(b.items) == 0 {
			return nil, store.BadField("items", "at least one item")
		}
		for _, c := range b.items {
			title, err := checkTitle(&c.title)
			if err != nil {
				return nil, err
			}
			inputs = append(inputs, store.NewItem{Title: title, Status: trimmed(c.status), OwnerBotID: trimmed(c.owner),
				Deliverable: orEmpty(trimmed(c.deliverable)), NextStep: orEmpty(trimmed(c.nextStep)), WaitFor: trimmed(c.waitFor), DueAt: trimmed(c.dueAt)})
		}
	} else {
		title, err := checkTitle(b.title)
		if err != nil {
			return nil, err
		}
		inputs = []store.NewItem{{Title: title, Status: trimmed(b.status), OwnerBotID: trimmed(b.owner),
			Deliverable: orEmpty(trimmed(b.deliverable)), NextStep: orEmpty(trimmed(b.nextStep)), WaitFor: trimmed(b.waitFor), DueAt: trimmed(b.dueAt),
			RelayRequestID: trimmed(b.relayRequestID)}}
	}
	var made []store.Item
	if err := db.WithWriteTx(ctx, rw, func(tx *sql.Tx) error {
		var err error
		if b.hasItems {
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
	var op, title, status, owner, deliverable, nextStep, waitFor, dueAt, mergeInto, closeReason, deploySHA *string
	var expected *int64
	if !utf8.ValidString(projectID) || !utf8.ValidString(ref) || !axumjson.Decode(r, map[string]axumjson.Field{
		"op": {Dst: &op}, "expected_version": {Dst: &expected, Required: true}, "title": {Dst: &title}, "status": {Dst: &status},
		"owner_bot_id": {Dst: &owner}, "deliverable": {Dst: &deliverable}, "next_step": {Dst: &nextStep}, "wait_for": {Dst: &waitFor},
		"due_at": {Dst: &dueAt}, "merged_into_id": {Dst: &mergeInto}, "close_reason": {Dst: &closeReason}, "deploy_sha": {Dst: &deploySHA},
	}) || expected == nil {
		deps.Proxy(w, r)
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
	if v := trimmed(op); v != nil {
		p.Op = *v
	}
	switch p.Op {
	case "update":
		p.Title, p.Status, p.Deliverable, p.NextStep, p.WaitFor = trimmed(title), trimmed(status), deliverable, nextStep, waitFor
		p.DueAt, p.OwnerBotID, p.CloseReason, p.DeploySHA = trimmed(dueAt), trimmed(owner), trimmed(closeReason), deploySHA
	case "claim":
		if p.OwnerBotID = trimmed(owner); p.OwnerBotID == nil && caller.Kind == auth.Bot {
			p.OwnerBotID = &caller.BotID
		}
		if p.OwnerBotID == nil {
			respond(w, r, nil, store.BadField("owner_bot_id", "required for claim"))
			return
		}
	case "handback":
		p.OwnerBotID = trimmed(owner)
	case "merge":
		into := trimmed(mergeInto)
		if into == nil {
			respond(w, r, nil, store.BadField("merged_into_id", "required for merge"))
			return
		}
		p.MergeInto = *into
	case "cancel":
		reason := "cancelled"
		if v := trimmed(closeReason); v != nil {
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
		item, err = store.PatchInTx(ctx, tx, projectID, ref, *expected, actor, p)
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
