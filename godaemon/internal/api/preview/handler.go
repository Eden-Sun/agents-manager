package preview

import (
	"net/http"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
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
	if isWindows {
		writeErr(w, windowsUnsupported("preview stream"))
		return
	}
	a := wired(w)
	if a == nil {
		return
	}
	out, err := a.Service.Ticket(r.Context(), r.PathValue("id"), r.Header, r.Host)
	if err != nil {
		writeErr(w, err)
		return
	}
	apierr.JSON(w, http.StatusOK, out)
}

func wired(w http.ResponseWriter) *Assembled {
	what := "preview service"
	if a := current.Load(); a != nil && a.Missing != nil {
		if what = a.Missing(); what == "" {
			return a
		}
	}
	apierr.JSON(w, http.StatusServiceUnavailable, map[string]string{"error": "unavailable", "reason": "not_wired", "what": what})
	return nil
}
