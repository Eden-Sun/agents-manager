package core

import (
	"context"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

type RecheckChanges struct {
	Status          bool `json:"status"`
	Turn            bool `json:"turn"`
	ComposerWarning bool `json:"composer_warning"`
}

type RecheckStatus struct {
	State       string `json:"state"`
	AgentStatus string `json:"agent_status"`
}

type RecheckResult struct {
	RunID           string         `json:"run_id"`
	Outcome         string         `json:"outcome"`
	Reason          string         `json:"reason"`
	TurnID          *string        `json:"turn_id"`
	Changed         RecheckChanges `json:"changed"`
	Before          RecheckStatus  `json:"before"`
	After           RecheckStatus  `json:"after"`
	QueuedScheduled bool           `json:"queued_scheduled"`
	BackgroundJobs  uint32         `json:"background_jobs"`
	BackgroundSecs  *int64         `json:"background_secs"`
	BackgroundStuck bool           `json:"background_stuck"`
	ScreenSummary   *[]string      `json:"screen_summary,omitempty"`
	Suggest         *string        `json:"suggest,omitempty"`
}

type Rechecker interface {
	Recheck(ctx context.Context, bot string) (RecheckResult, error)
}

func init() {
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/recheck-status", Group, deps.UserAndBot, ready(recheckStatus))
}

func recheckStatus(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	out, err := rt.Recheck.Recheck(context.WithoutCancel(r.Context()), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if out.ScreenSummary != nil && *out.ScreenSummary == nil {
		out.ScreenSummary = &[]string{}
	}
	apierr.JSON(w, http.StatusOK, out)
}
