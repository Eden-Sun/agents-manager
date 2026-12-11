package preview

import (
	"errors"
	"net/http"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	pv "github.com/Eden-Sun/agents-manager/godaemon/internal/preview"
)

type Assembled struct {
	Missing func() string
	Proxy   *pv.Proxy
	Service *pv.Service
}

var current atomic.Pointer[Assembled]

func Install(a *Assembled) {
	current.Store(a)
}

func Reset(a *Assembled) {
	current.CompareAndSwap(a, nil)
}

func Current() *Assembled {
	return current.Load()
}

func init() {
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/preview/ticket", "preview", deps.UserOnly, http.HandlerFunc(serveTicket))
}

func serveTicket(w http.ResponseWriter, r *http.Request) {
	a := current.Load()
	if a == nil || a.Missing == nil {
		apierr.JSON(w, http.StatusServiceUnavailable, map[string]string{"error": "unavailable", "reason": "not_wired", "what": "preview service"})
		return
	}
	if what := a.Missing(); what != "" {
		apierr.JSON(w, http.StatusServiceUnavailable, map[string]string{"error": "unavailable", "reason": "not_wired", "what": what})
		return
	}
	out, err := a.Service.Ticket(r.Context(), r.PathValue("id"), r.Header, r.Host)
	if err != nil {
		var lc *ports.LcError
		if errors.As(err, &lc) {
			(&apierr.Error{Status: lc.HTTPStatus(), Body: lc.Body}).Write(w)
			return
		}
		apierr.Upstream(err).Write(w)
		return
	}
	apierr.JSON(w, http.StatusOK, out)
}
