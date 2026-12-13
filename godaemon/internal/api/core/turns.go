package core

import (
	"context"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Withdrawer interface {
	WithdrawTurn(ctx context.Context, turn ports.TurnID) (start.WithdrawnPrompt, error)
	WithdrawTurnBySender(ctx context.Context, turn ports.TurnID, sender string) error
}

type Abandoner interface {
	AbandonTurn(ctx context.Context, turn ports.TurnID) error
}

type QueuedTurnSender interface {
	SendQueuedTurnNow(ctx context.Context, turn ports.TurnID, expectRun string) (ports.PromptOut, error)
}

func init() {
	deps.RouteWrite(http.MethodPost, "/api/turns/{id}/withdraw", Group, deps.UserAndBot, ready(withdrawTurn))
	deps.RouteWrite(http.MethodPost, "/api/turns/{id}/abandon", Group, deps.UserAndBot, ready(abandonTurn))
	deps.RouteWrite(http.MethodPost, "/api/turns/{id}/send-now", Group, deps.UserOnly, ready(sendTurnNow))
}

func withdrawTurn(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	turn := r.PathValue("id")
	if p := principal(r); p.Kind == auth.Bot {
		if err := rt.Withdraw.WithdrawTurnBySender(r.Context(), turn, p.BotID); err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"withdrawn": true})
		return
	}
	if rt.Relay != nil {
		done, err := rt.Relay.WithdrawTurnByUser(r.Context(), turn)
		if err != nil {
			writeErr(w, err)
			return
		}
		if done {
			writeJSON(w, http.StatusOK, map[string]any{"text": "", "attachments": []string{}})
			return
		}
	}
	restored, err := rt.Withdraw.WithdrawTurn(r.Context(), turn)
	if err != nil {
		writeErr(w, err)
		return
	}
	attachments := restored.Attachments
	if attachments == nil {
		attachments = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"text": restored.Text, "attachments": attachments})
}

func abandonTurn(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	if err := rt.Abandon.AbandonTurn(r.Context(), r.PathValue("id")); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{})
}

func sendTurnNow(w http.ResponseWriter, r *http.Request, rt *Runtime) {
	var b struct {
		_           struct{} `serde:"SendTurnNowIn"`
		ExpectRunID string   `json:"expect_run_id"`
	}
	if !decodeJSON(w, r, &b) {
		return
	}
	if b.ExpectRunID == "" {
		writeErr(w, bad("expect_run_id must not be empty"))
		return
	}
	if rt.TurnNow == nil {
		writeErr(w, notWired("TurnNow"))
		return
	}
	out, err := rt.TurnNow.SendQueuedTurnNow(r.Context(), r.PathValue("id"), b.ExpectRunID)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
