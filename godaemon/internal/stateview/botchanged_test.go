package stateview

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/relay/expertcluster"
)

type clusterSources struct{ *fakeSources }

func (c clusterSources) ClusterNames(projectID string, bots []db.Bot, runs map[string]db.Run) map[string]string {
	return expertcluster.NamesByBot(expertcluster.ClustersOf(bots, runs, projectID))
}

func TestBotChangedPayloadReportsRoleTrackPendingAndProjectClusters(t *testing.T) {
	e := newEnv(t)
	b1 := e.bot("p", "alfa")
	b2 := e.bot("p", "bravo")
	e.exec("UPDATE projects SET mode='expert', deputy_bot_id=NULL WHERE id='p'")
	e.exec("UPDATE bots SET role='executor', track=NULL WHERE id IN (?,?)", b1, b2)
	run1 := e.run(b1)
	e.exec("UPDATE runs SET runtime_role_policy='p:local:expert:specialist' WHERE id=?", run1)

	builder := Builder{Store: e.store, Sources: clusterSources{e.src}}
	payload, ok := builder.BotChangedPayload(e.ctx, b1)
	if !ok {
		t.Fatal("BotChangedPayload returned false")
	}
	if payload["bot_id"] != b1 || payload["project_id"] != "p" || payload["project_deputy"] != nil {
		t.Fatalf("unexpected top payload = %+v", payload)
	}
	patch, _ := payload["patch"].(map[string]any)
	clusters, _ := payload["project_clusters"].(map[string]any)
	if patch["role"] != "executor" || patch["track"] != nil || patch["role_pending"] != true || patch["policy_pending"] != true || patch["cluster"] != "claude" {
		t.Fatalf("unexpected patch = %+v", patch)
	}
	if clusters[b1] != "claude" || clusters[b2] != "claude" {
		t.Fatalf("unexpected project_clusters = %+v", clusters)
	}
}
