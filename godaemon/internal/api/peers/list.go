package peers

import (
	"context"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/apierr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/expertcluster"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relaypolicy"
)

const apiNotDispatchable = "純 API 模型，不能接受 bot 派工"

type view struct {
	project      db.Project
	caller       *db.Bot
	acting       bool
	isSpecialist bool
	direct       map[string]struct{}
	bots         []db.Bot
}

func roleIs(b db.Bot, role string) bool { return b.Role != nil && *b.Role == role }

func dispatchLabel(direct bool) string {
	if direct {
		return "direct"
	}
	return "via_manager"
}

func (d *Deps) list(ctx context.Context, projectID string, forTrack *string) (any, *apierr.Error) {
	caller, e := d.caller(ctx, projectID)
	if e != nil {
		return nil, e
	}
	project, err := read(d.Store, func(q db.CoreConn) (*db.Project, error) { return db.ProjectByID(ctx, q, projectID) })
	if err != nil {
		return nil, apierr.Upstream(err)
	}
	if project == nil || project.DeletedAt != nil {
		return nil, &apierr.Error{Status: http.StatusNotFound, Body: map[string]any{"error": "not_found", "what": "project"}}
	}
	v := view{project: *project, caller: caller}
	if caller != nil && caller.ParentBotID == nil && (roleIs(*caller, "advisor") || roleIs(*caller, "specialist")) {
		v.acting = d.Deputy.Acting(ctx, caller.ID)
	}
	v.isSpecialist = caller != nil && !v.acting && project.Mode == "expert" && roleIs(*caller, "specialist") && caller.ParentBotID == nil
	if v.isSpecialist {
		if v.direct, err = d.Clusters.DispatchableExecutors(ctx, v.project, *caller); err != nil {
			return nil, apierr.Upstream(err)
		}
	}
	if v.bots, err = read(d.Store, func(q db.CoreConn) ([]db.Bot, error) { return db.LiveBots(ctx, q) }); err != nil {
		return nil, apierr.Upstream(err)
	}
	if forTrack != nil {
		return d.candidates(ctx, v, *forTrack)
	}
	peers, e := d.peers(ctx, v)
	if e != nil {
		return nil, e
	}
	clusters, err := d.Clusters.ProjectClusters(ctx, projectID)
	if err != nil {
		return nil, apierr.Upstream(err)
	}
	clusterJSON := make([]any, len(clusters))
	for i, c := range clusters {
		clusterJSON[i] = c.ToJSON()
	}
	out := map[string]any{"project_id": projectID, "peers": peers, "clusters": clusterJSON, "specialist_dispatch": project.SpecialistDispatch != 0}
	if v.acting {
		out["acting_deputy"] = true
	}
	return out, nil
}

func (d *Deps) peers(ctx context.Context, v view) ([]map[string]any, *apierr.Error) {
	shared, err := read(d.Store, func(q db.CoreConn) ([]string, error) { return queryAll[string](ctx, q, sqlSharedBots) })
	if err != nil {
		return nil, apierr.Upstream(err)
	}
	sharedIDs := make(map[string]struct{}, len(shared))
	for _, id := range shared {
		sharedIDs[id] = struct{}{}
	}
	var members []db.Bot
	var runs []*db.Run
	for _, bot := range v.bots {
		if bot.ProjectID != v.project.ID || roleIs(bot, "scheduler") {
			continue
		}
		run, err := d.activeRun(ctx, bot.ID)
		if err != nil {
			return nil, apierr.Upstream(err)
		}
		members, runs = append(members, bot), append(runs, run)
	}
	seen := d.liveStatuses(ctx, v.project.Host, runs)
	peers := []map[string]any{}
	for i, bot := range members {
		run := runs[i]
		status := "unknown"
		var observedAt, nativeSession *string
		runState := "stopped"
		if run != nil {
			runState, nativeSession = run.State, run.NativeSessionID
		}
		if seen[i].ok {
			status, observedAt = seen[i].status, &seen[i].at
		}
		open, err := queryOne[int64](ctx, d.Store, sqlOpenRequests, bot.ID)
		if err != nil {
			open = nil
		}
		isAPI := kinds.IsAPI(bot.Kind)
		isAPIAdvisor := isAPI && relaypolicy.APIBotConsultable(&v.project, &bot, v.caller)
		_, isShared := sharedIDs[bot.ID]
		peer := map[string]any{
			"id": bot.ID, "name": bot.Name, "kind": bot.Kind, "role": bot.Role, "track": bot.Track, "model": bot.Model,
			"manager_use": bot.ManagerUse == 1, "dispatchable": (!isAPI || isAPIAdvisor) && !isShared, "host": v.project.Host,
			"run_state": runState, "agent_status": status, "observed_at": observedAt, "status_stale": true,
			"open_requests": open, "native_session_id": nativeSession,
		}
		if isAPI {
			peer["billing"] = "api"
			if !isAPIAdvisor {
				peer["dispatch_reason"] = apiNotDispatchable
			}
		}
		if isShared {
			peer["dispatch_reason"] = relaypolicy.SharedBotNotDispatchable
			peer["shared"] = true
		}
		if roleIs(bot, "executor") {
			peer["tier"] = expertcluster.TierOf(bot.Kind, bot.Model)
			if v.isSpecialist {
				_, ok := v.direct[bot.ID]
				peer["dispatch"] = dispatchLabel(ok)
			}
		}
		peers = append(peers, peer)
	}
	isSpecialist := func(p map[string]any) bool {
		role, _ := p["role"].(*string)
		return role != nil && *role == "specialist"
	}
	sort.SliceStable(peers, func(i, j int) bool { return !isSpecialist(peers[i]) && isSpecialist(peers[j]) })
	return peers, nil
}

func (d *Deps) activeRun(ctx context.Context, botID string) (*db.Run, error) {
	return read(d.Store, func(q db.CoreConn) (*db.Run, error) { return db.ActiveRun(ctx, q, botID) })
}

type liveSeen struct {
	status, at string
	ok         bool
}

func (d *Deps) liveStatuses(ctx context.Context, host string, runs []*db.Run) []liveSeen {
	out := make([]liveSeen, len(runs))
	slots := make(chan struct{}, liveProbeLimit)
	var wg sync.WaitGroup
	for i, run := range runs {
		if run == nil || run.HerdrSession == nil || run.PaneID == nil {
			continue
		}
		slots <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			defer gosafe.Recover("peers.Deps.liveStatuses")
			if status, ok := d.liveStatus(ctx, host, run); ok {
				out[i] = liveSeen{status: status, at: db.Now(), ok: true}
			}
		}()
	}
	wg.Wait()
	return out
}

func (d *Deps) liveStatus(ctx context.Context, host string, run *db.Run) (string, bool) {
	if run == nil || run.HerdrSession == nil || run.PaneID == nil {
		return "", false
	}
	fence, err := d.Hosts.Fence(ctx, host)
	if err != nil || fence == nil {
		return "", false
	}
	agent := d.agentGet(ctx, *fence, *run.HerdrSession, *run.PaneID)
	if agent == nil || agent.PaneID != *run.PaneID {
		return "", false
	}
	if ok, err := d.Hosts.IsCurrent(ctx, *fence); err != nil || !ok {
		return "", false
	}
	return agent.Status, true
}

func (d *Deps) agentGet(ctx context.Context, fence ports.HostFence, session, pane string) *ports.HerdrAgentInfo {
	ctx, cancel := context.WithTimeout(ctx, agentGetTimeout)
	defer cancel()
	got := make(chan *ports.HerdrAgentInfo, 1)
	go func() {
		defer gosafe.Recover("peers.Deps.agentGet")
		agent, err := d.Agents.AgentGet(ctx, fence, session, pane)
		if err != nil {
			agent = nil
		}
		got <- agent
	}()
	select {
	case agent := <-got:
		return agent
	case <-ctx.Done():
		return nil
	}
}

func withinAnHour(now, completed time.Time) bool {
	return int64(now.Sub(completed)/time.Minute) <= 60
}
