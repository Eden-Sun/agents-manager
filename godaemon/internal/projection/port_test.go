package projection

import (
	"errors"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestTheMapPortEditsTheSameConfigAndProjectsIt(t *testing.T) {
	e, store := seeded(t, "b1", "b2")
	port := Port{Service: e.svc(store), Mode: ports.ModeReplay}
	if port.PortMode() != ports.ModeReplay {
		t.Fatal(port.PortMode())
	}
	before := e.text()
	stop := errors.New("stop")
	if err := port.UpdateAndProject(bg, func(map[string]any) error { return stop }); !errors.Is(err, stop) {
		t.Fatalf("%v", err)
	}
	if e.text() != before {
		t.Fatal("a refused edit writes nothing")
	}
	if err := port.UpdateAndProject(bg, func(cfg map[string]any) error {
		project := cfg["projects"].([]any)[0].(map[string]any)
		if project["id"] != "p1" || project["host"] != "remote" || len(project["bots"].([]any)) != 2 {
			t.Errorf("%v", project)
		}
		project["label"] = "renamed"
		project["bots"].([]any)[1].(map[string]any)["name"] = "bravo"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.text(), "renamed") || e.liveProjects()[0].Label != "renamed" {
		t.Fatalf("the edit must reach the file and the DB:\n%s", e.text())
	}
	if got := flat(e.rows("SELECT id, name FROM bots WHERE deleted_at IS NULL ORDER BY id")); got != "b1|b1,b2|bravo" {
		t.Fatal(got)
	}
	err := port.UpdateAndProject(bg, func(cfg map[string]any) error {
		cfg["projects"].([]any)[0].(map[string]any)["bots"] = []any{}
		return nil
	})
	if refusedOf(err) == nil || len(e.liveBots()) != 2 {
		t.Fatalf("the removal gate also guards the map port: %v", err)
	}
}
