package peers

import (
	"context"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/pickrules"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kidscache"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/expertcluster"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/runners/relay"
)

const (
	group           = "peers"
	agentGetTimeout = 2 * time.Second
	liveProbeLimit  = 8
)

type Clusters interface {
	DispatchableExecutors(ctx context.Context, project db.Project, specialist db.Bot) (map[string]struct{}, error)
	ProjectClusters(ctx context.Context, projectID string) ([]expertcluster.Cluster, error)
}

type Deputy interface {
	Acting(ctx context.Context, botID string) bool
}

type Agents interface {
	AgentGet(ctx context.Context, fence ports.HostFence, session ports.SessionID, target string) (*ports.HerdrAgentInfo, error)
}

type Hosts interface {
	Fence(ctx context.Context, host ports.HostID) (*ports.HostFence, error)
	IsCurrent(ctx context.Context, fence ports.HostFence) (bool, error)
}

type Quotas interface {
	Get(key string) (quota.Quota, bool)
	NoFiveHour(key string) bool
}

type Clock interface {
	Now() time.Time
}

type Deps struct {
	CacheClock kidscache.StatuslineReader
	Store      *db.CoreStore
	Clusters   Clusters
	Deputy     Deputy
	Agents     Agents
	Hosts      Hosts
	Quotas     Quotas
	Picks      pickrules.Shadow
	Identities quota.Identities
	Clock      Clock
}

func (d Deps) ready() bool {
	if d.Store == nil || d.Clusters == nil || d.Deputy == nil || d.Agents == nil || d.Hosts == nil ||
		d.Quotas == nil || d.Identities == nil || d.Clock == nil {
		return false
	}
	if c, ok := d.Clusters.(*expertcluster.Deps); ok &&
		(c == nil || c.Store == nil || c.Quotas == nil || c.Identities == nil || c.FiveHour == nil || c.Deputy == nil) {
		return false
	}
	if r, ok := d.Deputy.(*relay.Deps); ok && (r == nil || r.Store == nil || r.Locks == nil) {
		return false
	}
	return true
}

var current atomic.Pointer[Deps]

func Configure(d Deps) bool {
	if !d.ready() {
		current.Store(nil)
		return false
	}
	current.Store(&d)
	return true
}

func Reset() { current.Store(nil) }

func init() {
	deps.RouteGroup("/api/projects/{id}/peers", group, deps.UserAndBot, http.HandlerFunc(serve))
}

func serve(w http.ResponseWriter, r *http.Request) {
	if !axumbody.Path(w, r, "id") {
		return
	}
	var forTrack *string
	if !axumbody.Query(w, r, axumjson.Option("for", &forTrack)) {
		return
	}
	d := current.Load()
	if d == nil {
		deps.Proxy(w, r)
		return
	}
	body, e := d.list(r.Context(), r.PathValue("id"), forTrack)
	if e != nil {
		writeJSON(w, e.Status, e.Body)
		return
	}
	writeJSON(w, http.StatusOK, body)
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	apierr.SortedJSON(w, status, body)
}

func forbidden(reason string) *apierr.Error {
	body := map[string]any{"error": "forbidden"}
	if reason != "" {
		body["reason"] = reason
	}
	return &apierr.Error{Status: http.StatusForbidden, Body: body}
}

func (d *Deps) caller(ctx context.Context, projectID string) (*db.Bot, *apierr.Error) {
	p, _ := auth.FromContext(ctx)
	switch p.Kind {
	case auth.User:
		return nil, nil
	case auth.Bot, auth.Child:
		id, _ := p.CallerBot()
		bot, err := read(d.Store, func(q db.CoreConn) (*db.Bot, error) { return db.Fetch[db.Bot](ctx, q, id) })
		if err != nil {
			return nil, apierr.Upstream(err)
		}
		if bot == nil || bot.DeletedAt != nil {
			return nil, forbidden("")
		}
		if bot.ProjectID != projectID {
			return nil, forbidden("cross_project")
		}
		return bot, nil
	case auth.Unauthenticated, auth.Service:
	}
	return nil, forbidden("")
}
