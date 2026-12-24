package main

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestPeersForTrackFallsBackAsAWholeWhenQuotaSourcesDiverge(t *testing.T) {
	e := &w72Env{bp1Env: bp1Core(t)}
	const path = "/api/projects/bp1-p/peers?for=infra"
	apibotExec(t, e.c, "UPDATE projects SET mode='expert' WHERE id='bp1-p'; UPDATE bots SET role='executor' WHERE id='bp1-a'")
	if got := w7JSON(t, e.send(http.MethodGet, path, ""), http.StatusOK); got["candidates"] == nil || len(e.upstream()) != 0 {
		t.Fatalf("candidates=%v forwards=%d", got, len(e.upstream()))
	}
	restore := w7Without(&e.c.lcObs.peers.quotas)()
	defer restore()
	if err := wireProjectPeers(e.c); err != nil {
		t.Fatal(err)
	}
	got := e.send(http.MethodGet, path, "")
	if got.Code != http.StatusBadGateway || !strings.Contains(got.Body.String(), "not_handled_in_go") || !slices.Equal(e.upstream(), []string{"GET /api/projects/bp1-p/peers"}) {
		t.Fatalf("response=%d %s forwards=%d", got.Code, got.Body, len(e.upstream()))
	}
}
