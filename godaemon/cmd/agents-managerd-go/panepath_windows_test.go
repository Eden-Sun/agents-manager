package main

import (
	"os"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

func TestWindowsPanePathReflectsInstallAfterWiring(t *testing.T) {
	const first = `C:\First Directory\bin`
	t.Setenv("PATH", first+";"+os.Getenv("PATH"))
	c := liveHostCore(t, "", nil)
	if _, err := c.conn.Exec(`INSERT INTO projects (id, path, label, host, created_at) VALUES ('p', ?, 'p', 'local', 't')`, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	const updated = first + `;D:\Late Install\bin`
	if err := os.Setenv("PATH", updated); err != nil {
		t.Fatal(err)
	}
	bot := db.Bot{ID: "b", ProjectID: "p", Kind: "claude"}
	shim := `C:\agents-manager\bots\b\bin`
	for _, dir := range []*string{&shim, nil} {
		env, err := c.lcRun.run.Setup.PaneEnv(t.Context(), bot, "local", "run", "agent", dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := env["PATH"]; got != os.Getenv("PATH") || !strings.HasPrefix(got+";", updated+";") {
			t.Fatalf("pane PATH = %q, want live PATH starting with %q", got, updated)
		}
	}
}
