package main

import (
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"
)

func TestAnOpenShareStreamDoesNotHoldShutdownUntilTheHTTPDeadline(t *testing.T) {
	address := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	s, err := liveShareStart(t, address)
	if err != nil {
		t.Fatal(err)
	}
	s.core.httpWait = 4 * time.Second
	s.core.share.sources.botLinks = fakeBotLinks{}
	token := shareBotOn(t, s.core, "syntheticshare", "synthetic-project", "local", t.TempDir())
	client := &http.Client{Timeout: 30 * time.Second}
	res, err := client.Get("http://" + address + "/s/" + token + "/api/events")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("events: %d %s", res.StatusCode, body)
	}
	began := time.Now()
	s.core.state.Stop()
	s.cancel()
	<-s.done
	if took := time.Since(began); took >= 3*time.Second {
		t.Fatalf("shutdown waited %v for an open share stream", took)
	}
}
