package responder

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdrshim"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/personadoc"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

func parityResponderFile(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestTheDeployedResponderPersonaAndRuntimeContainOnlyTheirOwnRole(t *testing.T) {
	root := t.TempDir()
	dir := Dir(root)
	manager := "patrol"
	text := PersonaBody(personadoc.Responder())
	if _, err := DeployResponderFiles(t.Context(), localfs.New(), dir, 7788, root, "responder", &manager, text, []byte(herdrshim.AgmShim())); err != nil {
		t.Fatal(err)
	}
	persona := string(parityResponderFile(t, filepath.Join(dir, "persona.md")))
	if !strings.HasPrefix(persona, "你是 AGM 的協調者") || !strings.Contains(persona, "cc0/haiku/low") || !strings.Contains(persona, "你不裁示") || strings.Contains(persona, "Remote Control") {
		t.Fatalf("unexpected responder persona: %.120q", persona)
	}
	raw := parityResponderFile(t, filepath.Join(dir, "runtime.json"))
	var runtime map[string]any
	want := map[string]any{"daemon_url": "http://127.0.0.1:7788", "role": "responder", "self_bot_id": "responder", "responder_bot_id": "responder", "manager_bot_id": "patrol", "data_dir": root, "supervisor_id": "AGM"}
	if err := json.Unmarshal(raw, &runtime); err != nil || !reflect.DeepEqual(runtime, want) || bytes.Contains(bytes.ToLower(raw), []byte("token")) {
		t.Fatalf("runtime = %s, %v", raw, err)
	}
}

func TestApplyingResponderPersonaChangesOnlyTheOwnedPersonaAndPreservesUserBytes(t *testing.T) {
	d, c, ctx := configEnv(t)
	first, err := EnsureEnv(ctx, d, EnvRequest{})
	if err != nil {
		t.Fatal(err)
	}
	const otherPersona = "  user authored\r\n\t文字 and spacing  \n"
	const sentinel = "fixture-secret-value"
	if err := c.svc.UpdateAndProject(ctx, func(cfg *config.Config) error {
		for i := range cfg.Projects {
			for j := range cfg.Projects[i].Bots {
				bot := &cfg.Projects[i].Bots[j]
				if bot.Name == "AGM" {
					text := otherPersona
					bot.Persona = &text
				}
				if bot.ID != nil && *bot.ID == first.BotID {
					bot.Env = map[string]string{"FIXTURE_CREDENTIAL": sentinel}
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	raw := parityResponderFile(t, c.path)
	const userSection = "\n[supervisor]\nnotify_interval_secs = 719  # user formatting\n"
	if err := os.WriteFile(c.path, append(raw, []byte(userSection)...), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := Dir(d.DataDir)
	userFiles := map[string][]byte{
		filepath.Join(dir, "CLAUDE.md"):    []byte("user custom\r\n\t instructions "),
		filepath.Join(dir, "handoff.md"):   []byte("  unfinished\r\n\t notes  "),
		filepath.Join(dir, "runtime.json"): parityResponderFile(t, filepath.Join(dir, "runtime.json")),
	}
	for path, contents := range userFiles {
		if err := os.WriteFile(path, contents, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const next = "  new persona\r\n\n\t文字  \n"
	version, err := SetPersona(ctx, d.Store, next, nil)
	if err != nil || version < 1 {
		t.Fatalf("persona version = %d, %v", version, err)
	}
	if err := ApplyPersona(ctx, PersonaDeps{Store: d.Store, FS: d.FS, Config: c.svc, DataDir: d.DataDir}, next); err != nil {
		t.Fatal(err)
	}
	cfg, err := c.cfg.Get()
	if err != nil {
		t.Fatal(err)
	}
	var seen int
	for _, p := range cfg.Projects {
		for _, b := range p.Bots {
			switch {
			case b.Name == "AGM":
				if b.Persona == nil || *b.Persona != otherPersona {
					t.Fatal("patrol user persona changed")
				}
				seen++
			case b.ID != nil && *b.ID == first.BotID:
				if b.Persona == nil || *b.Persona != next || b.Env["FIXTURE_CREDENTIAL"] != sentinel {
					t.Fatal("responder config did not keep the exact persona and unchanged environment")
				}
				seen++
			}
		}
	}
	if seen != 2 || !bytes.Contains(parityResponderFile(t, c.path), []byte(userSection)) {
		t.Fatal("user-authored config disappeared or was reformatted")
	}
	row, err := store.GetRole(ctx, d.Store, store.RoleResponder)
	if err != nil || row.PersonaText == nil || *row.PersonaText != next || row.PersonaVersion != version {
		t.Fatalf("role persona was not stored: %v", err)
	}
	written := parityResponderFile(t, filepath.Join(dir, "persona.md"))
	if string(written) != next || strings.Contains(string(written), sentinel) {
		t.Fatal("deployed persona content changed or contains a credential")
	}
	for path, want := range userFiles {
		if got := parityResponderFile(t, path); !bytes.Equal(got, want) {
			t.Fatalf("persona sync changed %s", filepath.Base(path))
		}
	}
	if strings.Contains(string(userFiles[filepath.Join(dir, "runtime.json")]), sentinel) {
		t.Fatal("runtime contains a credential")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp") {
			t.Fatalf("temporary file left behind: %s", e.Name())
		}
	}
}
