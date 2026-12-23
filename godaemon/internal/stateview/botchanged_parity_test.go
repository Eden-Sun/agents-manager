package stateview

import (
	"context"
	"reflect"
	"sort"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type paritySources struct{ clusterSources }

func (paritySources) PolicyRevNow(_ context.Context, _ db.Bot, _ map[string]any, isShare bool) (string, bool) {
	if isShare {
		return "rev-share", true
	}
	return "rev-plain", true
}

func (paritySources) Config(ctx context.Context) (Config, error) {
	return Config{CreateRequestIDs: map[string]string{}, AutoLowPriority: func(string, *string) bool { return true }}, nil
}

func parityFixture(t *testing.T) (*env, Builder, map[string]string) {
	t.Helper()
	e := newEnv(t)
	ids := map[string]string{
		"share-bot-without-link": e.bot("p", "alfa"),
		"linked-without-profile": e.bot("p", "bravo"),
		"plain":                  e.bot("p", "charlie"),
		"no-run":                 e.bot("p", "delta"),
	}
	e.exec("UPDATE projects SET mode='expert', deputy_bot_id=? , deputy_after_sec=90 WHERE id='p'", ids["plain"])
	e.exec("UPDATE bots SET kind='codex', role='executor', model='m-1', effort='high', runtime_override_json='{\"model\":\"m-2\"}', args_json='[\"--x\"]', env_json='{\"K\":\"v\"}' WHERE id=?", ids["share-bot-without-link"])
	e.exec("UPDATE bots SET role='specialist', track='ui' WHERE id=?", ids["linked-without-profile"])
	e.exec("UPDATE bots SET role='executor' WHERE id IN (?,?)", ids["plain"], ids["no-run"])
	e.exec("INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES (?, 'restricted', '/tmp/ws', '2026-09-15T00:00:00.000Z')", ids["share-bot-without-link"])
	e.exec("INSERT INTO bot_shares (bot_id, token_hash, token_hint, created_at) VALUES (?, 'synthetic-hash', 'syn', '2026-09-15T00:00:00.000Z')", ids["linked-without-profile"])
	for name, rev := range map[string]string{"share-bot-without-link": "rev-share", "linked-without-profile": "rev-plain", "plain": "rev-plain"} {
		run := e.run(ids[name])
		e.exec("UPDATE runs SET policy_rev=?, runtime_role_policy=? WHERE id=?", rev, "p:local:expert:"+map[string]string{"share-bot-without-link": "executor", "linked-without-profile": "specialist", "plain": "executor"}[name], run)
	}
	e.exec("INSERT INTO projects (id,path,label,host,mode,created_at) VALUES ('other','/tmp/other','other','local','expert','2026-09-15T00:00:00.000Z')")
	e.exec("UPDATE bots SET role='executor' WHERE id IN (?,?)", e.bot("other", "echo"), e.bot("other", "golf"))
	e.exec("UPDATE bots SET role='executor', deleted_at='2026-09-16T00:00:00.000Z' WHERE id=?", e.bot("p", "foxtrot"))
	return e, Builder{Store: e.store, Sources: paritySources{clusterSources{e.src}}}, ids
}

func TestBotChangedPatchAgreesWithTheStateBotObjectOnEverySharedField(t *testing.T) {
	e, builder, ids := parityFixture(t)
	state, err := builder.StateJSON(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for name, id := range ids {
		payload, ok := builder.BotChangedPayload(e.ctx, id)
		if !ok {
			t.Fatalf("%s: no bot_changed payload", name)
		}
		patch, _ := payload["patch"].(map[string]any)
		full := botByID(t, state, id)
		clusters, _ := payload["project_clusters"].(map[string]any)
		if want := map[string]any{ids["plain"]: "claude", ids["no-run"]: "claude"}; !reflect.DeepEqual(clusters, want) {
			t.Errorf("%s: project_clusters %v, want only this project's live executors %v", name, clusters, want)
		}
		if len(patch) < 30 {
			t.Fatalf("%s: patch lost fields, has %d", name, len(patch))
		}
		keys := make([]string, 0, len(patch))
		for k := range patch {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			want, present := full[k]
			if !present {
				t.Errorf("%s: patch field %q is not in the state bot object", name, k)
				continue
			}
			if !reflect.DeepEqual(patch[k], want) {
				t.Errorf("%s: field %q: patch %#v, state %#v", name, k, patch[k], want)
			}
		}
	}
}

func TestBotChangedDecidesPolicyPendingFromTheShareProfileNotTheShareLink(t *testing.T) {
	e, builder, ids := parityFixture(t)
	for _, name := range []string{"share-bot-without-link", "linked-without-profile"} {
		payload, ok := builder.BotChangedPayload(e.ctx, ids[name])
		if !ok {
			t.Fatalf("%s: no payload", name)
		}
		patch := payload["patch"].(map[string]any)
		if patch["policy_pending"] != false || patch["role_pending"] != false {
			t.Errorf("%s: launched with the current policy, yet patch says policy_pending=%v role_pending=%v", name, patch["policy_pending"], patch["role_pending"])
		}
		if want := name == "linked-without-profile"; patch["share_enabled"] != want {
			t.Errorf("%s: share_enabled=%v, want %v", name, patch["share_enabled"], want)
		}
	}
}
