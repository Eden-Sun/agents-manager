package responder

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func TestTheRemoteControlPairIsRemovedAndNothingElseIsTouched(t *testing.T) {
	cases := []struct {
		in  []string
		out []string
		hit bool
	}{
		{[]string{"--remote-control", "AGM", "--model", "x"}, []string{"--model", "x"}, true},
		{[]string{"--remote-control=AGM", "y"}, []string{"y"}, true},
		{[]string{"--remote-control", "--verbose"}, []string{"--verbose"}, true},
		{[]string{"--model", "x"}, nil, false},
	}
	for _, c := range cases {
		out, hit := WithoutRemoteControl(c.in)
		if hit != c.hit || !reflect.DeepEqual(out, c.out) {
			t.Errorf("%v → %v %v, want %v %v", c.in, out, hit, c.out, c.hit)
		}
	}
}

func TestCandidatesStayAliasesSoAModelReleaseCannotStrandTheSupervisor(t *testing.T) {
	if Candidate("opus") != "opus" || Candidate("sonnet") != "sonnet" {
		t.Fatal("已知的別名原樣保留")
	}
	if Candidate("claude-opus-9-9") != "fable" {
		t.Fatal("不認得的值一律當 fable（舊行為）")
	}
	if OtherCandidate("fable") != "opus" || OtherCandidate("opus") != "fable" {
		t.Fatal("fable 與 opus 互換")
	}
}

func TestTheRuntimeFileNamesTheManagerAndCarriesNoSecret(t *testing.T) {
	resp := "resp"
	v := PatrolRuntimeJSON(7788, "patrol", &resp, "/data")
	if v["role"] != "patrol" || v["self_bot_id"] != "patrol" || v["responder_bot_id"] != "resp" || v["daemon_url"] != "http://127.0.0.1:7788" {
		t.Fatalf("runtime = %v", v)
	}
	for k := range v {
		if strings.Contains(strings.ToLower(k), "token") {
			t.Fatalf("runtime 不得含 token：%s", k)
		}
	}
	if PatrolRuntimeJSON(1, "patrol", nil, "")["responder_bot_id"] != nil {
		t.Fatal("沒有協調者時 responder_bot_id 為 null")
	}
}

func TestSharedProjectInstructionsDoNotAssignARoleOrIdToAnyBot(t *testing.T) {
	md := SharedAgentMD()
	if !strings.Contains(md, "此檔由巡檢與協調者共用，不用來判定你的角色、bot id 或工作目錄。") {
		t.Fatal("共用指示檔的開頭要寫明不判定角色")
	}
	if regexp.MustCompile(`01[0-9A-HJKMNP-TV-Z]{24}`).MatchString(md) {
		t.Fatal("共用指示檔不得寫死任何 bot id")
	}
}

func TestSharedAgentTextIsVerbatimFromSetupRS(t *testing.T) {
	src, err := os.ReadFile("../../../../crates/am-supervisor/src/supervisor/setup.rs")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), SharedAgentMD()) {
		t.Fatal("shared agent md drifted from setup.rs")
	}
}

func TestDeployFilesLeavesNoTempFilesBehind(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	cli := []byte("#!/usr/bin/env python3\nprint('agm')\n")
	in := DeployInput{Dir: dir, Port: 7788, DataDir: "/data", BotID: "patrol", Persona: "人設", CLI: cli}
	if _, err := DeployFiles(ctx, localfs.New(), in); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !reflect.DeepEqual(sortedCopy(names), []string{"CLAUDE.md", "bin", "handoff.md", "persona.md", "runtime.json"}) {
		t.Fatalf("entries = %v", names)
	}
	got, err := os.ReadFile(filepath.Join(dir, "bin", "agm"))
	if err != nil || string(got) != string(cli) {
		t.Fatal("CLI 要逐位元組寫入")
	}
	if _, err := os.Stat(filepath.Join(dir, "handoff.md")); err != nil {
		t.Fatal(err)
	}
}

func TestHandoffBelongsToThePatrolOnceItExists(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	handoff := filepath.Join(dir, "handoff.md")
	if err := os.WriteFile(handoff, []byte("巡檢寫的摘要"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := DeployFiles(ctx, localfs.New(), DeployInput{Dir: dir, Port: 1, BotID: "patrol", Persona: "p", CLI: []byte("x")}); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(handoff)
	if string(got) != "巡檢寫的摘要" {
		t.Fatalf("handoff 被覆寫：%q", got)
	}
}

func TestThePatrolRuntimeFileLearnsAboutAResponderSetUpLater(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "AGM")
	ctx := context.Background()
	in := DeployInput{Dir: dir, Port: 7788, DataDir: "/data", BotID: "patrol", Persona: "p", CLI: []byte("x")}
	if err := WriteRuntimeJSON(ctx, localfs.New(), in); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "runtime.json")); err == nil {
		t.Fatal("巡檢目錄還不存在：什麼都不做")
	}
	if _, err := DeployFiles(ctx, localfs.New(), in); err != nil {
		t.Fatal(err)
	}
	resp := "resp"
	in.ResponderID = &resp
	if err := WriteRuntimeJSON(ctx, localfs.New(), in); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "runtime.json"))
	if !strings.Contains(string(raw), `"responder_bot_id": "resp"`) {
		t.Fatalf("runtime = %s", raw)
	}
}

func sortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}
