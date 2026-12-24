package ws

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/wsticket"
)

type mintRequest struct {
	Purpose string `json:"purpose"`
	BotID   string `json:"bot_id"`
	Host    string `json:"host"`
	PaneID  string `json:"pane_id"`
}

func (h *Handler) ServeMintTicket(w http.ResponseWriter, r *http.Request) {
	if h.o.Tickets == nil || h.o.UIToken == nil {
		reject(w, http.StatusServiceUnavailable, "tickets unavailable")
		return
	}
	p, ok := auth.FromContext(r.Context())
	if !ok || p.Kind != auth.User {
		reject(w, http.StatusForbidden, "user principal required")
		return
	}
	var in mintRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in); err != nil {
		reject(w, http.StatusBadRequest, "bad request")
		return
	}
	token, err := h.o.UIToken.Current()
	if err != nil || token == "" {
		reject(w, http.StatusServiceUnavailable, "tickets unavailable")
		return
	}
	id, err := h.o.Tickets.Mint(wsticket.Binding{
		Purpose: wsticket.Purpose(in.Purpose),
		BotID:   in.BotID,
		Host:    in.Host,
		PaneID:  in.PaneID,
	}, "user", "", token)
	if errors.Is(err, wsticket.ErrInvalidBinding) {
		reject(w, http.StatusBadRequest, "bad request")
		return
	}
	if err != nil {
		reject(w, http.StatusServiceUnavailable, "tickets unavailable")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"ticket":%q,"expires_in_secs":%d}`, id, int(wsticket.TTL/time.Second))
}
