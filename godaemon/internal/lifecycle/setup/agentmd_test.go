package setup

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts/baseline"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestTimeZoneSectionLeadsWithTheConfiguredZoneAndItsOffset(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	s := timeZoneSection("Asia/Taipei", now)
	if !strings.HasPrefix(s, "## 使用者時區\n") {
		t.Fatal(s)
	}
	contains(t, s, "使用者時區：Asia/Taipei（目前 UTC+8）", "`(+8)`")
	contains(t, timeZoneSection("Mars/Olympus", now), "使用者時區：Asia/Taipei（目前 UTC+8）")
	for zone, want := range map[string]string{"Asia/Kolkata": "+5:30", "America/New_York": "-4", "Etc/UTC": "+0"} {
		if got, ok := utcOffsetLabel(zone, now); !ok || got != want {
			t.Error(zone, got)
		}
	}
}

func TestSourceFingerprintsIdentifyTheLoadedSnapshot(t *testing.T) {
	text := sourceDocument("~/repo/AGENTS.md", "mac_builder", "rules v1")
	contains(t, text, "主機 mac_builder；檔案 ~/repo/AGENTS.md；SHA256 ", "不代表這次 session 已重新載入")
	if !strings.HasSuffix(text, "\n\nrules v1") || text != sourceDocument("~/repo/AGENTS.md", "mac_builder", "rules v1") || text == sourceDocument("~/repo/AGENTS.md", "mac_builder", "rules v2") {
		t.Fatal(text)
	}
}

func TestSourceAnnotationsDoNotHideEmptyOrMissingFiles(t *testing.T) {
	md := collect([]mdRead{{text: sourceDocument("empty.md", "local", " \n")}, {err: errors.New("missing.md")}})
	if md.Text != "" || len(md.Problems) != 2 || len(md.Unreadable) != 1 || md.Unreadable[0] != "missing.md" || md.CLIDocsDisabled() {
		t.Fatalf("%+v", md)
	}
}

func TestTheProjectFileIsFoundByIDBeforeLabel(t *testing.T) {
	cfg := ports.AgentsConfig{InstructionsFile: "~/g.md", Projects: map[string][]string{"proj": {"/by-label.md"}}}
	if f, ok := cfg.GlobalFile(); !ok || f != "~/g.md" {
		t.Fatal(f)
	}
	argsAre(t, cfg.ProjectFiles("01P", "proj"), "/by-label.md")
	cfg.Projects["01P"] = []string{"/a.md", " ", "/b.md"}
	argsAre(t, cfg.ProjectFiles("01P", "proj"), "/a.md", "/b.md")
	if _, ok := (ports.AgentsConfig{}).GlobalFile(); ok || len((ports.AgentsConfig{}).ProjectFiles("01P", "proj")) != 0 {
		t.Fatal("unset")
	}
}

func TestUnsetMeansNotConfiguredAndAMissingFileIsReported(t *testing.T) {
	h := newHarness(t, "")
	none := collect(nil)
	if none.Configured || none.Text != "" || len(none.Problems) != 0 || none.CLIDocsDisabled() {
		t.Fatalf("%+v", none)
	}
	ok := filepath.Join(h.dir, "g.md")
	write(t, ok, "GLOBAL\n", 0o644)
	got := collect([]mdRead{h.readLocalMD(t.Context(), ok), h.readLocalMD(t.Context(), filepath.Join(h.dir, "nope.md"))})
	if !got.Configured || got.Text != "GLOBAL" || len(got.Problems) != 1 || len(got.Unreadable) != 1 || got.CLIDocsDisabled() {
		t.Fatalf("%+v", got)
	}
	contains(t, got.Unreadable[0], "nope.md 讀不到：", "(os error 2)")
	if !collect([]mdRead{h.readLocalMD(t.Context(), ok)}).CLIDocsDisabled() {
		t.Fatal("all readable")
	}
	empty := collect([]mdRead{{text: "GLOBAL"}, {text: "  \n"}})
	if len(empty.Problems) != 1 || len(empty.Unreadable) != 0 || !empty.CLIDocsDisabled() {
		t.Fatalf("%+v", empty)
	}
}

func TestComposeAndRemoteInstructionsScript(t *testing.T) {
	if Compose("R", "") != "R" || Compose("R", "M") != "R\n\nM" {
		t.Fatal("compose")
	}
	s := remoteInstructionsScript("/home/u/bots/b 1/instructions.md", "line 'one'\n", 0)
	contains(t, s, "F='/home/u/bots/b 1/instructions.md'", "<<'AM_AGENT_MD_EOF'\nline 'one'\nAM_AGENT_MD_EOF\n", `mv "$F.new" "$F"`)
}

func TestLoadAgentMDOrdersGlobalThenProjectAndSkipsTheRepoAgentsMD(t *testing.T) {
	h := newHarness(t, "")
	write(t, filepath.Join(h.home, "g.md"), "GLOBAL", 0o644)
	repo := filepath.Join(h.dir, "repo")
	write(t, filepath.Join(repo, "AGENTS.md"), "AGENTS", 0o644)
	write(t, filepath.Join(repo, "extra.md"), "EXTRA", 0o644)
	h.cfg.SetSnapshot(ports.ConfigSnapshot{Agents: ports.AgentsConfig{InstructionsFile: "~/g.md", Projects: map[string][]string{"proj": {repo + "/AGENTS.md", repo + "/extra.md"}}}})
	md := mustLoadMD(t, h, localProject(), nil)
	if !strings.HasPrefix(md.Text, "## 使用者時區\n") || !(strings.Index(md.Text, "GLOBAL") < strings.Index(md.Text, "AGENTS\n")) {
		t.Fatal(md.Text)
	}
	skipped := mustLoadMD(t, h, localProject(), &repo)
	if strings.Contains(skipped.Text, "AGENTS\n") || !strings.Contains(skipped.Text, "EXTRA") {
		t.Fatal(skipped.Text)
	}
	unknown := localProject()
	unknown.Host = "gone"
	got := mustLoadMD(t, h, unknown, nil)
	if len(got.Unreadable) != 2 || got.CLIDocsDisabled() {
		t.Fatalf("%+v", got)
	}
	contains(t, got.Unreadable[0], "未知主機 `gone`")
}

func TestARemoteProjectsFileIsReadOnItsHost(t *testing.T) {
	h := newHarness(t, "")
	h.exec.handler = replies(func(s string) (string, error) {
		if strings.Contains(s, "F='/home/remote/repo/CLAUDE.md'") {
			return "AM_MD_OK\nREMOTE RULES\n", nil
		}
		return "AM_MD_MISSING\n", nil
	})
	box, _ := h.hosts.Lookup(t.Context(), "box")
	if got := h.readRemoteMD(t.Context(), box, "~/repo/CLAUDE.md"); got.err != nil || strings.TrimSpace(got.text) != "REMOTE RULES" {
		t.Fatalf("%+v", got)
	}
	err := h.readRemoteMD(t.Context(), box, "/nope.md").err
	contains(t, err.Error(), "/nope.md", "box")
}

func TestUnreadableAlertIsQueuedOncePerHourAndEmitted(t *testing.T) {
	h := newHarness(t, "")
	h.PushUnreadableAlert(t.Context(), testBot("claude"), []string{"a", "b"})
	h.PushUnreadableAlert(t.Context(), testBot("claude"), []string{"a", "b"})
	if len(h.inbox.payloads) != 1 || len(h.events.EventsSnapshot()) != 1 || h.events.EventsSnapshot()[0].Kind != "supervisor_changed" {
		t.Fatalf("%d %d", len(h.inbox.payloads), len(h.events.EventsSnapshot()))
	}
	equal(t, h.inbox.payloads[0]["detail"], "bot `n`（b）啟動時有 agent md 讀不到：a；b")
	if baseline.ShortHash(nil) != "cbf29ce48422" || baseline.ShortHash([]byte("a")) != "af63dc4c8601" {
		t.Error("fnv-1a")
	}
}

func TestInstructionFilesAreWrittenNextToTheShimDir(t *testing.T) {
	h := newHarness(t, "")
	bot := filepath.Join(h.dir, "bots", "b")
	shim := bot + "/bin"
	path, ok := h.InstallPersona(t.Context(), testBot("claude"), localProject(), &shim, "P")
	if !ok || path != bot+"/persona.md" || read(t, path) != "P" || modeOf(t, path) != 0o755 {
		t.Fatal(path, ok)
	}
	path, ok = h.InstallAgyPersona(t.Context(), testBot("agy"), localProject(), &shim, "P")
	if !ok || modeOf(t, path) != 0o600 {
		t.Fatal("agy persona is private")
	}
	for name, install := range map[string]func() (string, bool){
		ChildFile: func() (string, bool) {
			return h.InstallChildInstructions(t.Context(), testBot("claude"), localProject(), &shim, "C")
		},
		GrokRulesFile: func() (string, bool) {
			return h.InstallGrokRules(t.Context(), testBot("grok"), localProject(), &shim, "G")
		},
	} {
		if p, ok := install(); !ok || p != bot+"/"+name {
			t.Error(name, p, ok)
		}
	}
	if _, ok := h.InstallPersona(t.Context(), testBot("claude"), localProject(), nil, "P"); ok {
		t.Fatal("no shim dir")
	}
	h.exec.handler = replies(func(string) (string, error) { return "AM_AGENT_MD_OK\n", nil })
	if p, ok := h.InstallAgyPersona(t.Context(), testBot("agy"), boxProject(), ptr("/r/bots/b/bin"), "P"); !ok || p != "/r/bots/b/persona.md" {
		t.Fatal(p)
	}
	contains(t, h.exec.calls[0], "umask 077", `chmod '600' "$F"`)
	if _, ok := h.InstallPersona(t.Context(), testBot("claude"), boxProject(), ptr("/r/bots/b/bin"), "x\nAM_AGENT_MD_EOF\ny"); ok {
		t.Fatal("terminator must be refused")
	}
}

const initialProfile = "# retain header\ndeveloper_instructions = \"old\" # retain inline\nmodel = \"fixture-model\"\n\n# retain table\n[hooks.state.\"file:fixture:session_start:0:0\"]\ntrusted_hash = \"fixture-trust-no-secret\"\nenabled = true\n# retain trailer\n\n"

func patch(t *testing.T, previous, instructions string) string {
	t.Helper()
	out, err := patchCodexProfile("fixture.toml", previous, instructions)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func profile(t *testing.T, previous, instructions, tier string) string {
	t.Helper()
	out, err := codexProfile("fixture.toml", previous, instructions, tier)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCodexProfileCarriesTheServiceTier(t *testing.T) {
	for _, previous := range []string{"", initialProfile, "service_tier = \"fast\"\n"} {
		for _, tier := range []string{"priority", "default"} {
			var doc map[string]any
			if _, err := toml.Decode(profile(t, previous, "new", tier), &doc); err != nil {
				t.Fatal(err)
			}
			if doc["service_tier"] != tier || doc["developer_instructions"] != "new" {
				t.Fatal(doc)
			}
		}
	}
}

func TestCodexProfileEffortIsSetReplacedAndRemoved(t *testing.T) {
	h := newHarness(t, "")
	bot := testBot("codex")
	home := filepath.Join(h.dir, "codex-effort")
	path := filepath.Join(home, CodexProfileName(bot.ID)+".config.toml")
	write(t, path, initialProfile, 0o600)
	for _, effort := range []string{"High", "low", ""} {
		bot.Effort = ptr(effort)
		if err := h.SetCodexProfileEffort(t.Context(), bot, localProject(), home); err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if _, err := toml.Decode(read(t, path), &doc); err != nil {
			t.Fatal(err)
		}
		if got, _ := doc[codexEffortKey].(string); got != strings.ToLower(effort) {
			t.Fatal(effort, doc)
		}
	}
	same(t, "removed cleanly", read(t, path), initialProfile)
}

func TestProjectSetsCodexTier(t *testing.T) {
	h := newHarness(t, "")
	project := localProject()
	project.Path = filepath.Join(h.dir, "tier-project")
	path := filepath.Join(project.Path, ".codex", "config.toml")
	if tier, effort := h.ProjectCodexOverrides(t.Context(), testBot("codex"), project, ""); tier || effort {
		t.Fatal("no project config")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]bool{"model = \"x\"\n": false, "service_tier = \"fast\"\n": true, "model_reasoning_effort = \"low\"\n": true, "[broken": true} {
		write(t, path, text, 0o600)
		if tier, effort := h.ProjectCodexOverrides(t.Context(), testBot("codex"), project, ""); (tier || effort) != want {
			t.Error(text, tier, effort)
		}
	}
}

func TestTOMLStringsMatchToml_edit(t *testing.T) {
	var cases []struct{ Input, Token string }
	data, err := os.ReadFile("testdata/toml_edit_strings.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &cases); err != nil || len(cases) == 0 {
		t.Fatal(err)
	}
	for _, c := range cases {
		same(t, fmt.Sprintf("toml token %q", c.Input), tomlEditString(c.Input), c.Token)
	}
}

func TestProfilePatchChangesOnlyTheInstructionValue(t *testing.T) {
	swap := func(s string) string {
		return strings.Replace(s, `developer_instructions = "old"`, `developer_instructions = "new"`, 1)
	}
	same(t, "patched", patch(t, initialProfile, "new"), swap(initialProfile))
	same(t, "unchanged", patch(t, initialProfile, "old"), initialProfile)
	for _, original := range []string{strings.ReplaceAll(initialProfile, "\n", "\r\n"), strings.TrimRight(initialProfile, "\n"), utf8BOM + initialProfile} {
		same(t, "variant", patch(t, original, "new"), swap(original))
	}
	text := "line 'one'\nline \\\"two\""
	out := patch(t, "# header\nmodel = \"fixture\"\n", text)
	var doc map[string]any
	if _, err := toml.Decode(out, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["developer_instructions"] != text || doc["hooks"] != nil {
		t.Fatal(out)
	}
	contains(t, out, "# header\nmodel = \"fixture\"\n")
	same(t, "multiline old value", patch(t, "a = [\n 1, # ]\n]\ndeveloper_instructions = \"\"\"\nx # y\n\"\"\" # keep\nz = 1\n", "n"), "a = [\n 1, # ]\n]\ndeveloper_instructions = \"n\" # keep\nz = 1\n")
}

func TestProfileParseErrorsNameThePathAndLineButNeverEchoSource(t *testing.T) {
	bad := "developer_instructions = \"old\"\n# trusted_hash = \"FIXTURE_DO_NOT_ECHO\"\n[broken =\n"
	_, err := patchCodexProfile("/fixture/profile.toml", bad, "new")
	if err == nil || strings.Contains(err.Error(), "FIXTURE_DO_NOT_ECHO") {
		t.Fatal(err)
	}
	contains(t, err.Error(), "/fixture/profile.toml", "第 3 行", "修好這個檔或刪掉它，就會重新產生")
	for _, bad := range []string{"developer_instructions = 7\n", "[developer_instructions]\nold = true\n"} {
		if _, err := patchCodexProfile("fixture.toml", bad, "new"); err == nil {
			t.Error(bad)
		}
	}
}

func TestProfileLocalInstall(t *testing.T) {
	h := newHarness(t, "")
	bot := testBot("codex")
	home := filepath.Join(h.dir, "codex-profile")
	path := filepath.Join(home, CodexProfileName(bot.ID)+".config.toml")
	name, err := h.InstallCodexProfile(t.Context(), bot, localProject(), home, "new")
	if err != nil || name != "am-bot-b" {
		t.Fatal(name, err)
	}
	same(t, "fresh", read(t, path), profile(t, "", "new", "default"))
	if modeOf(t, path) != 0o600 {
		t.Fatal("mode")
	}
	if _, err := h.localProfileSnapshot(t.Context(), home); err == nil {
		t.Fatal("a directory read error is not NotFound")
	}
	write(t, path, initialProfile, 0o600)
	if _, err := h.InstallCodexProfile(t.Context(), bot, localProject(), home, "new"); err != nil {
		t.Fatal(err)
	}
	same(t, "preserved", read(t, path), profile(t, initialProfile, "new", "default"))
	before, _ := os.Stat(path)
	if _, err := h.InstallCodexProfile(t.Context(), bot, localProject(), home, "new"); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(path)
	if !os.SameFile(before, after) {
		t.Fatal("unchanged profile must not be rewritten")
	}
	for _, broken := range []string{"# FIXTURE_DO_NOT_ECHO\n[broken =\n", "\xff\xfe"} {
		write(t, path, broken, 0o600)
		_, err := h.InstallCodexProfile(t.Context(), bot, localProject(), home, "new")
		if err == nil || strings.Contains(err.Error(), "FIXTURE_DO_NOT_ECHO") {
			t.Fatal(err)
		}
		same(t, "kept", read(t, path), broken)
	}
	if CodexProfileName("a.b/中") != "am-bot-a_b__" {
		t.Error(CodexProfileName("a.b/中"))
	}
}

func framed(data []byte) string {
	return "AM_PROFILE_PRESENT\n" + base64.StdEncoding.EncodeToString(data) + "\nAM_PROFILE_END\n"
}

func TestProfileRemoteEnvelope(t *testing.T) {
	for reply, want := range map[string]string{"AM_PROFILE_MISSING\n": "", framed([]byte(initialProfile)): initialProfile} {
		got, err := decodeRemoteProfile("fixture", reply)
		if err != nil || got != want {
			t.Fatal(got, err)
		}
	}
	for _, reply := range []string{"", "AM_PROFILE_MISSING", "AM_PROFILE_MISSING\nextra", "AM_PROFILE_READ_ERROR\n", "AM_PROFILE_PRESENT\n", "AM_PROFILE_PRESENT\nnot-base64\nAM_PROFILE_END\n", framed([]byte{0xff, 0xfe})} {
		if _, err := decodeRemoteProfile("fixture", reply); err == nil {
			t.Errorf("%q accepted", reply)
		}
	}
}

func TestProfileRemoteFailuresNeverPublish(t *testing.T) {
	for _, failure := range []string{"", "AM_PROFILE_READ_ERROR\n", "AM_PROFILE_PRESENT\nYWJj", framed([]byte("# FIXTURE_DO_NOT_ECHO\n[broken =\n"))} {
		h := newHarness(t, "")
		writes := 0
		h.exec.handler = replies(func(s string) (string, error) {
			if strings.Contains(s, "AM_PROFILE_WRITTEN") {
				writes++
				return "AM_PROFILE_WRITTEN\n", nil
			}
			if failure == "" {
				return "", errors.New("FIXTURE_DO_NOT_ECHO transport")
			}
			return failure, nil
		})
		_, err := h.InstallCodexProfile(t.Context(), testBot("codex"), boxProject(), "/fixture/codex", "new")
		if err == nil || writes != 0 {
			t.Fatal(err, writes)
		}
		contains(t, err.Error(), "box:./am-bot-")
		for _, banned := range []string{"FIXTURE_DO_NOT_ECHO", "/fixture/codex", "trusted_hash", "hooks.state"} {
			if strings.Contains(err.Error(), banned) {
				t.Error(err)
			}
		}
	}
}

func TestProfileRemoteExistingAndMissingTakeDistinctPaths(t *testing.T) {
	for _, previous := range []string{"", initialProfile} {
		h := newHarness(t, "")
		h.exec.handler = replies(func(s string) (string, error) {
			if strings.Contains(s, "AM_PROFILE_WRITTEN") {
				return "AM_PROFILE_WRITTEN\n", nil
			}
			if previous == "" {
				return "AM_PROFILE_MISSING\n", nil
			}
			return framed([]byte(previous)), nil
		})
		if _, err := h.InstallCodexProfile(t.Context(), testBot("codex"), boxProject(), "/fixture/codex", "new"); err != nil {
			t.Fatal(err)
		}
		if len(h.exec.calls) != 2 || strings.Contains(h.exec.calls[1], "fixture-trust-no-secret") != (previous != "") {
			t.Fatal(h.exec.calls)
		}
		contains(t, h.exec.calls[0], "AM_PROFILE_PRESENT")
	}
}

func TestProfileScriptsPreserveExactBytes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "profile ' spaced.toml")
	shell := func(script string) string {
		out, err := exec.CommandContext(context.Background(), "sh", "-c", script).Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	same(t, "missing", shell(remoteProfileReadScript(path)), "AM_PROFILE_MISSING\n")
	updated := patch(t, initialProfile, "new\nAM_AGENT_MD_EOF\nend")
	same(t, "written", shell(remoteProfileWriteScript(path, updated)), "AM_PROFILE_WRITTEN\n")
	same(t, "content", read(t, path), updated)
	back, err := decodeRemoteProfile(path, shell(remoteProfileReadScript(path)))
	if err != nil || back != updated {
		t.Fatal(err)
	}
	before, _ := os.Stat(path)
	shell(remoteProfileWriteScript(path, updated))
	after, _ := os.Stat(path)
	if !os.SameFile(before, after) || modeOf(t, path) != 0o600 {
		t.Fatal("rewritten or loose")
	}
	blocked := filepath.Join(dir, "directory.toml")
	if err := os.Mkdir(blocked, 0o755); err != nil {
		t.Fatal(err)
	}
	same(t, "directory", shell(remoteProfileReadScript(blocked)), "AM_PROFILE_READ_ERROR\n")
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Error(e.Name())
		}
	}
}

func mustLoadMD(t *testing.T, h *harness, project db.Project, skip *string) AgentMD {
	t.Helper()
	md, err := h.LoadAgentMD(t.Context(), project, skip)
	if err != nil {
		t.Fatal(err)
	}
	return md
}

func TestLoadAgentMDRefusesWithoutTheAgentsConfig(t *testing.T) {
	h := newHarness(t, "")
	write(t, filepath.Join(h.home, "g.md"), "GLOBAL", 0o644)
	h.cfg.SetSnapshot(ports.ConfigSnapshot{Agents: ports.AgentsConfig{InstructionsFile: "~/g.md"}})
	h.cfg.SetError(ports.NewPortError(ports.PortFailed, "config.toml 壞了"))
	if md, err := h.LoadAgentMD(t.Context(), localProject(), nil); !errors.Is(err, &ports.PortError{Kind: ports.PortFailed}) || md.Text != "" {
		t.Fatalf("AgentsFresh 失敗要原樣回錯、不回預設時區：%q %v", md.Text, err)
	}
	d := h.Deps
	d.Config = nil
	if md, err := d.LoadAgentMD(t.Context(), localProject(), nil); !errors.Is(err, &ports.PortError{Kind: ports.PortUnavailable}) || md.Text != "" {
		t.Fatalf("沒接 ConfigReader 要回 PortUnavailable：%q %v", md.Text, err)
	}
}
