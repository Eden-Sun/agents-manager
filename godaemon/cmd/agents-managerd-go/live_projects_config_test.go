package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	apicore "github.com/Eden-Sun/agents-manager/godaemon/internal/api/core"
)

func TestLiveConfigStoreIsTheDataDirFileAndProjectCreationKeepsItsComments(t *testing.T) {
	seed := "# 我的設定\n[server]\nlisten = '127.0.0.1:9' # 手改的\n"
	c := liveProjectsCore(t, seed)
	want := filepath.Join(c.opts.dataDir, "config.toml")
	if got := c.hosts.cfg.Path(); !pathsEqual(got, want) {
		t.Fatalf("the live config store sits on %q, want %q", got, want)
	}
	project := t.TempDir()
	err := apiConfigWriter{c}.CreateProject(context.Background(), apicore.NewProjectCfg{ID: "p-live", Path: project, Label: "live", Host: "local"})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	if runtime.GOOS == "windows" {
		project, err = filepath.EvalSymlinks(project)
		if err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(want)
	if err != nil {
		t.Fatal(err)
	}
	for _, keep := range []string{"# 我的設定", "# 手改的", "p-live", project} {
		if !strings.Contains(string(raw), keep) {
			t.Fatalf("%q missing from the written config:\n%s", keep, raw)
		}
	}
}
