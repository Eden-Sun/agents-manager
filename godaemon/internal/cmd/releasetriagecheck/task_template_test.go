package releasetriagecheck

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

type testEntryVerdict struct {
	EntryID string `json:"entry_id"`
	Verdict string `json:"verdict"`
	Reason  string `json:"reason"`
	Module  string `json:"module"`
}

type testProposal struct {
	EntryIDs    []string `json:"entry_ids"`
	Verdict     *string  `json:"verdict"`
	Title       string   `json:"title"`
	Goal        string   `json:"goal"`
	Suggestion  string   `json:"suggestion"`
	Acceptance  string   `json:"acceptance"`
	DuplicateOf *int64   `json:"duplicate_of"`
}

type testSubmission struct {
	Kind        string             `json:"kind"`
	Version     string             `json:"version"`
	Verdicts    []testEntryVerdict `json:"verdicts"`
	Issues      []testProposal     `json:"issues"`
	DispatchGen *int64             `json:"dispatch_gen"`
}

func decodeSubmission(raw []byte) (testSubmission, error) {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		return testSubmission{}, err
	}
	for _, k := range []string{"kind", "version", "verdicts"} {
		if _, ok := keys[k]; !ok {
			return testSubmission{}, fmt.Errorf("missing %s", k)
		}
	}
	var s testSubmission
	if err := json.Unmarshal(raw, &s); err != nil {
		return testSubmission{}, err
	}
	for _, v := range s.Verdicts {
		switch v.Verdict {
		case "guard", "adopt", "upgrade-arg", "none":
		default:
			return testSubmission{}, fmt.Errorf("unknown verdict %q", v.Verdict)
		}
	}
	return s, nil
}

func TestTheTaskTemplateTeachesASubmissionTheDaemonAccepts(t *testing.T) {
	b, err := os.ReadFile("../../../../scripts/ops/release-triage-task.md")
	if err != nil {
		t.Fatal(err)
	}
	md := string(b)
	parts := strings.SplitN(md, "```json\n", 3)
	if len(parts) < 2 {
		t.Fatal("模板要有一段 ```json 範例")
	}
	jsonBlock, _, ok := strings.Cut(parts[1], "\n```")
	if !ok {
		t.Fatal("模板的 json 區塊沒有收尾")
	}
	var keys map[string]any
	if err := json.Unmarshal([]byte(jsonBlock), &keys); err != nil {
		t.Fatalf("範例要是合法 JSON: %v", err)
	}
	for _, k := range []string{"kind", "version", "dispatch_gen"} {
		if keys[k] == nil {
			t.Fatalf("範例缺 %s", k)
		}
	}
	sub, err := decodeSubmission([]byte(jsonBlock))
	if err != nil {
		t.Fatalf("範例要能解成 Submission: %v", err)
	}
	if sub.Kind != "claude" || sub.Version != "2.1.280" || sub.DispatchGen == nil || *sub.DispatchGen != 1 {
		t.Fatalf("submission = %+v", sub)
	}
	if strings.Contains(md, "涵蓋本次所有版本") {
		t.Fatal("模板不能再教一份 JSON 夾多版")
	}
	if !strings.Contains(md, "release-triage show --kind") {
		t.Fatal("模板要教怎麼取 dispatch_gen")
	}
}

func TestSubmissionDecodeRejectsAnUnknownVerdict(t *testing.T) {
	if _, err := decodeSubmission([]byte(`{"kind":"claude","version":"1","verdicts":[{"entry_id":"a","verdict":"maybe"}]}`)); err == nil {
		t.Fatal("unknown verdict accepted")
	}
	if _, err := decodeSubmission([]byte(`{"kind":"claude","version":"1"}`)); err == nil {
		t.Fatal("missing verdicts accepted")
	}
}
