package spawnhints

import (
	"slices"
	"testing"
)

func bash(response any) map[string]any {
	return map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Bash", "tool_response": response}
}

func stdout(s string) map[string]any { return bash(map[string]any{"stdout": s, "stderr": ""}) }

const started = `{"id":"cli:agent:start","result":{"agent":{"pane_id":"w1:p2"}}}`

func TestAgentStartAndPaneSplitResponsesYieldThePane(t *testing.T) {
	if got := ExtractPaneIDs(stdout(started)); !slices.Equal(got, []string{"w1:p2"}) {
		t.Fatal(got)
	}
	split := `{"id":"cli:pane:split","result":{"pane":{"pane_id":"w1:p3","tab_id":"w1:t1"}}}`
	if got := ExtractPaneIDs(stdout(split)); !slices.Equal(got, []string{"w1:p3"}) {
		t.Fatal(got)
	}
}

func TestSeveralJSONResponsesYieldEveryDistinctSpawnedPane(t *testing.T) {
	out := started + "\n" + started + "\n" +
		`{"id":"cli:pane:split","result":{"pane":{"pane_id":"w1:p3"}}}` + "\n" +
		`{"id":"cli:agent:start","result":{"agent":{"pane_id":"w1:p4"}}}` + "\n"
	if got := ExtractPaneIDs(stdout(out)); !slices.Equal(got, []string{"w1:p2", "w1:p3", "w1:p4"}) {
		t.Fatal(got)
	}
}

func TestMerelyInspectingAPaneIsNotASpawn(t *testing.T) {
	for _, id := range []string{"cli:pane:get", "cli:pane:current", "cli:pane:list", "cli:agent:get", "cli:agent:list"} {
		out := `{"id":"` + id + `","result":{"pane":{"pane_id":"w1:p2"}}}`
		if got := ExtractPaneIDs(stdout(out)); len(got) != 0 {
			t.Fatal(id, got)
		}
	}
}

func TestAHerdrErrorResponseYieldsNoHint(t *testing.T) {
	out := `{"error":{"code":"agent_pane_busy","message":"..."},"id":"cli:agent:start"}`
	if got := ExtractPaneIDs(stdout(out)); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestUnrelatedBashOutputAndNonBashToolsYieldNoHint(t *testing.T) {
	if got := ExtractPaneIDs(stdout("total 0\ndrwxr-xr-x  2 x  x  64 Jan  1 00:00 .\n")); len(got) != 0 {
		t.Fatal(got)
	}
	read := map[string]any{"tool_name": "Read", "tool_response": map[string]any{"stdout": started}}
	if got := ExtractPaneIDs(read); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestAFlattenedStringToolResponseStillWorks(t *testing.T) {
	if got := ExtractPaneIDs(bash(started)); !slices.Equal(got, []string{"w1:p2"}) {
		t.Fatal(got)
	}
}
