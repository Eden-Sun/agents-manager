//go:build linux

package main

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/remotelab"
)

func TestLiveRemoteProjectPathChangeProbesTheHost(t *testing.T) {
	lab := remotelab.Start(t)
	labHost := lab.HostCfg().Name
	const tok = "relocate-remote-tok"
	c, h := setupLiveRemoteHarness(t, lab, tok)

	oldProj := filepath.Join(lab.Home, "relocate-old")
	newProj := filepath.Join(lab.Home, "relocate-new")
	for _, d := range []string{oldProj, newProj} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	seedProjectAndBot(t, c, "p-rel", labHost, oldProj, "b-rel")
	if err := c.hosts.cfg.Update(context.Background(), func(cfg *config.Config) error {
		projectID, host := "p-rel", labHost
		p := config.NewProject(oldProj, projectID)
		p.ID, p.Host, p.Bots = &projectID, &host, []config.BotCfg{}
		cfg.Projects = append(cfg.Projects, p)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	w := doJSONReq(h, http.MethodPatch, "/api/projects/p-rel", tok, map[string]any{"path": newProj})
	if w.Code == http.StatusServiceUnavailable || w.Code >= 500 {
		t.Fatalf("remote project path change refused: %d %s", w.Code, w.Body.String())
	}
	if w.Code != http.StatusOK && w.Code != http.StatusAccepted {
		t.Fatalf("remote project path change: %d %s", w.Code, w.Body.String())
	}
}
