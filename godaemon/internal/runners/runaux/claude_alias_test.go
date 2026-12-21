package runaux

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type aliasFakes struct {
	version map[string]string
	models  map[string]string
	fail    bool
	enabled bool
	calls   int
	pushes  []map[string]any
}

func (f *aliasFakes) Names(context.Context) []string { return []string{"local", "m4p"} }

func (f *aliasFakes) InstalledClaudeVersion(_ context.Context, host string) (string, bool) {
	v, ok := f.version[host]
	return v, ok
}

func (f *aliasFakes) SettingEnabled(_ context.Context, key string) bool {
	return key == "new_models" && f.enabled
}

func (f *aliasFakes) SendPlain(_ context.Context, p map[string]any) { f.pushes = append(f.pushes, p) }

func (f *aliasFakes) exec(_ context.Context, _, script string) (ports.ExecResult, error) {
	f.calls++
	if f.fail {
		return ports.ExecResult{}, errors.New("boom")
	}
	for alias, model := range f.models {
		if strings.Contains(script, "--model "+alias+" ") {
			return ports.ExecResult{Stdout: `{"is_error":false,"modelUsage":{"claude-haiku-5-5":{},"` + model + `[1m]":{"canonicalModel":"` + model + `"}}}`}, nil
		}
	}
	return ports.ExecResult{ExitCode: 1}, nil
}

func newAliasFakes() *aliasFakes {
	return &aliasFakes{
		enabled: true,
		version: map[string]string{"local": "2.1.353"},
		models:  map[string]string{"opus": "claude-opus-5-5", "sonnet": "claude-sonnet-5-6", "fable": "claude-fable-5-2"},
	}
}

func aliasWatch(f *aliasFakes, dir string) *ClaudeAliasWatch {
	return &ClaudeAliasWatch{Files: localfs.New(), DataDir: dir, Hosts: f, Versions: f, Exec: f.exec, Push: f}
}

func TestClaudeAliasRecordsFirstThenPushesOnceOnChange(t *testing.T) {
	f, dir := newAliasFakes(), t.TempDir()
	aliasWatch(f, dir).Run(context.Background())
	if f.calls != 3 || len(f.pushes) != 0 {
		t.Fatal("first run only records", f.calls, f.pushes)
	}
	info, err := localfs.New().Stat(context.Background(), dir+"/claude-aliases.json")
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal(info, err)
	}
	w := aliasWatch(f, dir)
	w.Run(context.Background())
	if f.calls != 3 {
		t.Fatal("same version must not probe again after reload", f.calls)
	}
	f.version["local"], f.models["opus"] = "2.1.354", "claude-opus-5-6"
	w.Run(context.Background())
	if len(f.pushes) != 1 || f.pushes[0]["title"] != "新模型上線" || f.pushes[0]["body"] != "Claude：opus → claude-opus-5-6" ||
		f.pushes[0]["tag"] != "new-model:claude-alias:opus:claude-opus-5-6" {
		t.Fatal(f.pushes)
	}
	f.models["opus"] = "claude-opus-5-5"
	f.version["m4p"] = "2.1.353"
	w.Run(context.Background())
	f.models["opus"], f.version["m4p"] = "claude-opus-5-6", "2.1.354"
	w.Run(context.Background())
	if len(f.pushes) != 1 {
		t.Fatal("a second host must not repeat the same change", f.pushes)
	}
}

func TestClaudeAliasFailedProbeKeepsTheOldModelAndStaysQuiet(t *testing.T) {
	f, dir := newAliasFakes(), t.TempDir()
	w := aliasWatch(f, dir)
	w.Run(context.Background())
	f.version["local"], f.fail = "2.1.354", true
	w.Run(context.Background())
	w.Run(context.Background())
	if f.calls != 6 || len(f.pushes) != 0 {
		t.Fatal("one attempt per version, no push", f.calls, f.pushes)
	}
	f.version["local"], f.fail, f.models["opus"] = "2.1.355", false, "claude-opus-5-6"
	w.Run(context.Background())
	if len(f.pushes) != 1 {
		t.Fatal(f.pushes)
	}
}

func TestClaudeAliasSwitchOffRecordsWithoutPushing(t *testing.T) {
	f, dir := newAliasFakes(), t.TempDir()
	f.enabled = false
	w := aliasWatch(f, dir)
	w.Run(context.Background())
	f.version["local"], f.models["opus"] = "2.1.354", "claude-opus-5-6"
	w.Run(context.Background())
	f.enabled = true
	f.version["local"] = "2.1.355"
	w.Run(context.Background())
	if len(f.pushes) != 0 {
		t.Fatal(f.pushes)
	}
}

func TestClaudeAliasParseRejectsErrorsAndForeignModels(t *testing.T) {
	for _, out := range []string{
		"", "not json", `{"is_error":true,"modelUsage":{"claude-opus-5-6":{}}}`, `{"modelUsage":{"claude-haiku-5-5":{}}}`,
	} {
		if got, err := parseClaudeAliasModel("opus", out); err == nil {
			t.Fatal(out, got)
		}
	}
}
