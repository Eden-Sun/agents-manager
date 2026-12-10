package preview

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/mgr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	pv "github.com/Eden-Sun/agents-manager/godaemon/internal/preview"
)

type Runtime struct {
	Hosts    *mgr.Manager
	Access   pv.ExternalAccess
	Store    *db.CoreStore
	Envs     pv.Envs
	Events   pv.Events
	Settings pv.Settings
	Lifetime context.Context
}

type Assembled struct {
	Proxy   *pv.Proxy
	Service *pv.Service
}

var current atomic.Pointer[Assembled]

func Assemble(rt Runtime) (*Assembled, error) {
	if rt.Hosts == nil {
		return nil, errors.New("api/preview：Hosts 必填")
	}
	proxy, err := pv.NewProxy(mgr.Tunnel{M: rt.Hosts}, rt.Access)
	if err != nil {
		return nil, err
	}
	svc, err := pv.New(pv.Deps{Store: rt.Store, Envs: rt.Envs, Proxy: proxy, Events: rt.Events, Settings: rt.Settings, Lifetime: rt.Lifetime})
	if err != nil {
		return nil, err
	}
	svc.EnableRemoteAttach()
	return &Assembled{Proxy: proxy, Service: svc}, nil
}

func Configure(rt Runtime) error {
	a, err := Assemble(rt)
	if err != nil {
		return err
	}
	current.Store(a)
	return nil
}

func Install(a *Assembled) {
	current.Store(a)
}

func Reset() {
	current.Store(nil)
}

func Current() *Assembled {
	return current.Load()
}

func init() {
	deps.RouteWrite(http.MethodPost, "/api/bots/{id}/preview/ticket", "preview", deps.UserOnly, http.HandlerFunc(serveTicket))
}

func serveTicket(w http.ResponseWriter, r *http.Request) {
	a := current.Load()
	if a == nil {
		deps.Proxy(w, r)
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
