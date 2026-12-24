package reconcile

import (
	"encoding/json"
	"testing"
)

func TestASnapshotWhosePanesIsNotAListIsRefused(t *testing.T) {
	for _, raw := range []string{`{"panes":{},"workspaces":[]}`, `{"panes":"x","workspaces":[]}`, `{"panes":7,"workspaces":[]}`} {
		if _, err := parseSnapshot("h", json.RawMessage(raw)); err == nil {
			t.Fatalf("%s must not be read as a host with no panes", raw)
		}
	}
	for _, raw := range []string{`{"panes":[],"workspaces":[]}`, `{"panes":null,"workspaces":[]}`} {
		if s, err := parseSnapshot("h", json.RawMessage(raw)); err != nil || len(s.panes) != 0 {
			t.Fatalf("%s is a host with no panes: %v", raw, err)
		}
	}
}
