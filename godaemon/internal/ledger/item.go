package ledger

import (
	"slices"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

var (
	Statuses            = []string{"untriaged", "answered", "following", "clarifying", "done", "cancelled", "merged"}
	OpenStatuses        = []string{"untriaged", "following", "clarifying"}
	VisibleOpenStatuses = []string{"untriaged", "following", "clarifying", "answered"}
)

const accountableRole = "manager"

type Item struct {
	ID                string  `json:"id"`
	ProjectID         string  `json:"project_id"`
	CodeNo            int64   `json:"code_no"`
	SourceMessageID   *string `json:"source_message_id"`
	SourceTurnID      *string `json:"source_turn_id"`
	Ordinal           int64   `json:"ordinal"`
	Title             string  `json:"title"`
	Status            string  `json:"status"`
	AccountableRole   string  `json:"accountable_role"`
	OwnerBotID        *string `json:"owner_bot_id"`
	PromisedByBotID   *string `json:"promised_by_bot_id"`
	RelayRequestID    *string `json:"relay_request_id"`
	AssignmentID      *string `json:"assignment_id"`
	Deliverable       string  `json:"deliverable"`
	NextStep          string  `json:"next_step"`
	WaitFor           *string `json:"wait_for"`
	DueAt             *string `json:"due_at"`
	MergedIntoID      *string `json:"merged_into_id"`
	CloseReason       *string `json:"close_reason"`
	DeploySHA         *string `json:"deploy_sha"`
	Version           int64   `json:"version"`
	LastRemindedVer   *int64  `json:"last_reminded_version"`
	LastRemindedStage *string `json:"last_reminded_stage"`
	LastRemindedAt    *string `json:"last_reminded_at"`
	LastRemindedCount int64   `json:"last_reminded_count"`
	CreatedAt         string  `json:"created_at"`
	UpdatedAt         string  `json:"updated_at"`
}

type View struct {
	Item
	Code        string  `json:"code"`
	DeployState *string `json:"deploy_state,omitempty"`
}

const Columns = `id, project_id, code_no, source_message_id, source_turn_id, ordinal, title, status, accountable_role, owner_bot_id, promised_by_bot_id, relay_request_id, assignment_id, deliverable, next_step, wait_for, due_at, merged_into_id, close_reason, deploy_sha, version, last_reminded_version, last_reminded_stage, last_reminded_at, last_reminded_count, created_at, updated_at`

func Scan(row interface{ Scan(...any) error }) (Item, error) {
	var l Item
	err := row.Scan(db.StrictDests(&l.ID, &l.ProjectID, &l.CodeNo, &l.SourceMessageID, &l.SourceTurnID, &l.Ordinal, &l.Title, &l.Status, &l.AccountableRole, &l.OwnerBotID, &l.PromisedByBotID, &l.RelayRequestID, &l.AssignmentID, &l.Deliverable, &l.NextStep, &l.WaitFor, &l.DueAt, &l.MergedIntoID, &l.CloseReason, &l.DeploySHA, &l.Version, &l.LastRemindedVer, &l.LastRemindedStage, &l.LastRemindedAt, &l.LastRemindedCount, &l.CreatedAt, &l.UpdatedAt)...)
	return l, err
}

func (i Item) View() View {
	return View{Item: i, Code: "L" + strconv.FormatInt(i.CodeNo, 10)}
}

func DeliverableSHAs(text string) []string {
	var out []string
	for _, token := range strings.FieldsFunc(text, func(c rune) bool { return !isASCIIAlnum(c) }) {
		if low := strings.ToLower(token); isSHA(token) && !slices.Contains(out, low) {
			out = append(out, low)
		}
	}
	return out
}

func (i Item) MayHaveDeployState() bool {
	return i.Status == "answered" && ((i.DeploySHA != nil && *i.DeploySHA != "") || len(DeliverableSHAs(i.Deliverable)) > 0)
}

func isASCIIAlnum(c rune) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func isSHA(s string) bool {
	return len(s) >= 7 && len(s) <= 40 && strings.Trim(s, "0123456789abcdefABCDEF") == ""
}
