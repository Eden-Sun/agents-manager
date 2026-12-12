package policy

import (
	"reflect"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/persona"
)

func ptr(s string) *string { return &s }

func TestARunningSessionIsNeverClaimedToHaveLoadedAnything(t *testing.T) {
	old := "2026-09-12T10:00:00Z"
	newer := "2026-09-12T12:00:00Z"
	if got := LoadedState(nil, ptr(newer)); got != LoadedNotRunning {
		t.Fatalf("no run: %v", got)
	}
	if got := LoadedState(ptr(old), ptr(newer)); got != LoadedStale {
		t.Fatalf("stale: %v", got)
	}
	if got := LoadedState(ptr(newer), ptr(old)); got != LoadedStartedWithCurrent {
		t.Fatalf("started with current: %v", got)
	}
	if got := LoadedState(ptr("rubbish"), ptr(newer)); got != LoadedNotRunning {
		t.Fatalf("broken clock proves nothing: %v", got)
	}
	if LoadedStartedWithCurrent.AsStr() != "unverified" {
		t.Fatalf("AsStr")
	}
	if !LoadedStale.NeedsRestart() {
		t.Fatal("stale must restart")
	}
	if LoadedStartedWithCurrent.NeedsRestart() {
		t.Fatal("started with it is not must restart")
	}
	if LoadedNotRunning.NeedsRestart() {
		t.Fatal("not running must not restart")
	}
}

func TestNoUpgradeOnceTheStoredCopyAlreadyHoldsTheEmbeddedText(t *testing.T) {
	oldH := persona.Hash("舊內嵌版")
	newH := persona.Hash("新內嵌版")
	if UpgradeAvailable(newH, &oldH, newH) {
		t.Fatal("stored == embedded: nothing to upgrade")
	}
	if UpgradeAvailable(newH, &newH, newH) {
		t.Fatal("seed == embedded == stored")
	}
}

func TestAnUpgradeIsOfferedWhenTheEmbeddedTextMovedPastTheSeedAndTheStoredCopy(t *testing.T) {
	oldH := persona.Hash("舊內嵌版")
	newH := persona.Hash("新內嵌版")
	if !UpgradeAvailable(oldH, &oldH, newH) {
		t.Fatal("upgrade expected")
	}
}

func TestNoUpgradeWithoutASeedOrWhenTheSeedIsAlreadyCurrent(t *testing.T) {
	newH := persona.Hash("新內嵌版")
	manual := persona.Hash("手動改過")
	if UpgradeAvailable(manual, nil, newH) {
		t.Fatal("no seed")
	}
	if UpgradeAvailable(manual, &newH, newH) {
		t.Fatal("seed already current")
	}
}

func TestBuildInputsDeclareThePersonaAndTheDaemonCrates(t *testing.T) {
	want := []string{"daemon", "crates", "web", "docs/goals/agm-supervisor-persona.md", "docs/goals/agm-responder-persona.md", "scripts/agm.py"}
	for _, w := range want {
		found := false
		for _, b := range BuildInputs {
			if b == w {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s missing from BuildInputs", w)
		}
	}
	if len(BuildInputs) != 10 {
		t.Fatalf("len = %d", len(BuildInputs))
	}
	j := BuildInputsJSON()
	if !reflect.DeepEqual(j["paths"], BuildInputs) {
		t.Fatalf("paths = %v", j["paths"])
	}
	if len(j["embedded"].([]map[string]string)) != 3 {
		t.Fatalf("embedded = %v", j["embedded"])
	}
}
