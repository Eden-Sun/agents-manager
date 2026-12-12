package main

import (
	"net/http"
	"testing"
)

func TestShadowCodexResetCannotReachTheNetwork(t *testing.T) {
	c := shadowCore(t, nil)
	req, err := http.NewRequest(http.MethodGet, "https://codex-reset.com/api/forecast", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.outbound.http.RoundTrip(req)
	if err == nil {
		resp.Body.Close()
		t.Fatalf("shadow reached the reset feed (status %s); the codex reset service would dial out", resp.Status)
	}
}
