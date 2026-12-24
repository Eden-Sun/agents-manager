package lostbots

import (
	"net/http"
	"sync/atomic"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
)

var connected atomic.Pointer[func(host string) bool]

func Bind(fn func(host string) bool) { connected.Store(&fn) }

func list(w http.ResponseWriter, r *http.Request) {
	conn, database := connected.Load(), deps.DB()
	if conn == nil || database == nil {
		deps.NotWired(w, r)
		return
	}
	hosts, err := query(r.Context(), database, db.IsoIn(-lookbackSecs))
	if err != nil {
		deps.Fail(w, r, err)
		return
	}
	for i := range hosts {
		hosts[i].Connected = (*conn)(hosts[i].Host)
	}
	apierr.JSON(w, http.StatusOK, map[string]any{"hosts": hosts})
}

func init() {
	deps.Route("/api/hosts/lost-bots", deps.UserOnly, http.HandlerFunc(list))
}
