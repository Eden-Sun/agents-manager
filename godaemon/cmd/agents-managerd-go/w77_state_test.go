package main

import (
	"context"
	"net/http"
	"reflect"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
)

func w77LimitHit(t *testing.T, state map[string]any, id string) any {
	t.Helper()
	for _, project := range state["projects"].([]any) {
		for _, b := range project.(map[string]any)["bots"].([]any) {
			bot := b.(map[string]any)
			if bot["id"] == id {
				return bot["limit_hit"]
			}
		}
	}
	t.Fatalf("bot %s absent from state", id)
	return nil
}

func TestStateReadsQuotaAndLateInputsFromItsCore(t *testing.T) {
	e := b1Core(t)
	c := e.c
	state := func() map[string]any {
		return w7JSON(t, e.as(map[string]string{"X-AM-Token": bp1UIToken}, http.MethodGet, "/api/state"), http.StatusOK)
	}
	before := state()
	if hit := w77LimitHit(t, before, "b7-b"); hit != nil {
		t.Fatalf("unseeded quota = %v", hit)
	}
	if before["restart_batch"] != nil {
		t.Fatalf("unexpected restart batch: %v", before["restart_batch"])
	}

	store := quota.NewStore(t.TempDir(), c.run.peers.quotaIDs, c.run.peers.quotaHosts, c.run.quotaCache, nil)
	if !store.RestoreLimitHit("local", "claude", quota.LimitHit{At: "2026-12-12T00:00:00Z", Message: "quota from this core"}) {
		t.Fatal("failed to seed quota")
	}
	c.run.quotaStore = store
	c.api.state.RestartBatch = func() (string, bool) { return "late-restart", true }
	hUpdates := map[string]any{"target": "late-herdr-update"}
	deploy := map[string]any{"phase": "late-deploy-wait"}
	c.api.state.HerdrUpdates = func(context.Context) any { return hUpdates }
	c.api.state.DeployWait = func(context.Context) any { return deploy }

	after := state()
	if got := w77LimitHit(t, after, "b7-b"); !reflect.DeepEqual(got, map[string]any{"message": "quota from this core", "until": nil, "bucket": nil}) {
		t.Errorf("new store's limit hit = %#v", got)
	}
	if got := w77LimitHit(t, after, "b1-kid"); got != nil {
		t.Errorf("child limit hit = %#v", got)
	}
	for k, want := range map[string]any{"restart_batch": "late-restart", "herdr_updates": hUpdates, "deploy_wait": deploy} {
		if !reflect.DeepEqual(after[k], want) {
			t.Errorf("%s = %#v, want %#v", k, after[k], want)
		}
	}
}
