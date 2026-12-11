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

func TestResponderFilesAreReplacedNotTruncatedInPlace(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "AGM-responder")
	keep := filepath.Join(root, "responder-keep")
	for _, d := range []string{filepath.Join(dir, "bin"), keep} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	keepPersona, keepAgm := filepath.Join(keep, "persona.md"), filepath.Join(keep, "agm")
	for keepFile, link := range map[string]string{keepPersona: filepath.Join(dir, "persona.md"), keepAgm: filepath.Join(dir, "bin", "agm")} {
		if err := os.WriteFile(keepFile, []byte("KEEP"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(keepFile, link); err != nil {
			t.Fatal(err)
		}
	}
	cli := []byte("#!/bin/sh\necho agm\n")
	in := DeployInput{Dir: dir, Port: 7788, DataDir: root, BotID: "bot-x", Persona: "新人設", CLI: cli}
	if _, err := DeployFiles(context.Background(), localfs.New(), in); err != nil {
		t.Fatal(err)
	}
	md, err := os.ReadFile(filepath.Join(dir, "CLAUDE.md"))
	if err != nil || string(md) != SharedAgentMD() || strings.Contains(string(md), "bot-x") || strings.Contains(string(md), dir) {
		t.Fatal("CLAUDE.md 是共用的、不帶 id 也不帶目錄", err)
	}
	for _, f := range []string{keepPersona, keepAgm} {
		if got, _ := os.ReadFile(f); string(got) != "KEEP" {
			t.Fatalf("%s 不能被原地改寫：%q", f, got)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "persona.md")); string(got) != "新人設" {
		t.Fatalf("persona.md 的內容：%q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "bin", "agm")); string(got) != string(cli) {
		t.Fatalf("bin/agm 的內容：%q", got)
	}
	st, err := os.Stat(filepath.Join(dir, "bin", "agm"))
	if err != nil || st.Mode().Perm() != 0o755 {
		t.Fatalf("bin/agm 要 0755：%v %v", st.Mode(), err)
	}
	for _, d := range []string{dir, filepath.Join(dir, "bin")} {
		entries, _ := os.ReadDir(d)
		for _, e := range entries {
			if strings.Contains(e.Name(), ".tmp") {
				t.Fatalf("殘留暫存檔：%s", e.Name())
			}
		}
	}
}

func TestAGMTextFilesAreWrittenWithFixedMode0644(t *testing.T) {
	dir := t.TempDir()
	in := DeployInput{Dir: dir, Port: 7788, DataDir: "/data", BotID: "patrol", Persona: "人設", CLI: []byte("#!/bin/sh\n")}
	if _, err := DeployFiles(context.Background(), localfs.New(), in); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"CLAUDE.md", "persona.md", "runtime.json", "handoff.md"} {
		st, err := os.Stat(filepath.Join(dir, name))
		if err != nil || st.Mode().Perm() != 0o644 {
			t.Fatalf("%s 照 Rust 固定 0644（am_base::atomic_file Mode::Exact）：%v %v", name, st.Mode(), err)
		}
	}
}

func TestDeployingIntoAnEmptyOrRelativeDirWritesNothing(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	ctx := context.Background()
	for _, dir := range []string{"", "supervisor/AGM"} {
		if _, err := DeployFiles(ctx, localfs.New(), DeployInput{Dir: dir, Port: 1, BotID: "patrol", Persona: "p", CLI: []byte("x")}); err == nil {
			t.Fatalf("patrol dir %q must be refused", dir)
		}
		if _, err := DeployResponderFiles(ctx, localfs.New(), dir, 1, "/data", "resp", nil, "p", []byte("x")); err == nil {
			t.Fatalf("responder dir %q must be refused", dir)
		}
	}
	if entries, err := os.ReadDir(cwd); err != nil || len(entries) != 0 {
		t.Fatalf("nothing may land in the working directory: %v %v", entries, err)
	}
}
