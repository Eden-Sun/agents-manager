package runaux

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
)

const (
	ClaudeAliasProbeTimeout = 60 * time.Second
	claudeAliasFile         = "claude-aliases.json"
)

var claudeAliases = []string{"opus", "sonnet", "fable"}

type ClaudeVersions interface {
	InstalledClaudeVersion(ctx context.Context, host string) (string, bool)
}

type HostScript func(ctx context.Context, host, script string) (ports.ExecResult, error)

type claudeAliasHost struct {
	Version string            `json:"version"`
	Models  map[string]string `json:"models"`
}

type claudeAliasState struct {
	Hosts  map[string]claudeAliasHost `json:"hosts"`
	Pushed []string                   `json:"pushed"`
}

type ClaudeAliasWatch struct {
	Files    ports.LocalFS
	DataDir  string
	Hosts    HostNamer
	Versions ClaudeVersions
	Exec     HostScript
	Push     PushSink

	state *claudeAliasState
}

func claudeAliasScript(alias string) string {
	return tools.LoginAbsSh("claude") + `; [ -n "$p" ] || exit 127; d=$(mktemp -d) || exit 1; cd "$d" || exit 1; ` +
		`env -u CLAUDE_CONFIG_DIR -u ANTHROPIC_MODEL "$p" -p --model ` + alias +
		` --output-format json --no-session-persistence --setting-sources '' --strict-mcp-config --tools '' --system-prompt . . </dev/null; ` +
		`rc=$?; cd /; rm -rf "${d:?}"; exit $rc`
}

func parseClaudeAliasModel(alias, out string) (string, error) {
	at := strings.Index(out, "{")
	if at < 0 {
		return "", errors.New("claude 沒有回 JSON")
	}
	v, ok := decodeJSON(strings.TrimSpace(out[at:]))
	if !ok {
		return "", errors.New("claude 回的 JSON 解不開")
	}
	if failed, _ := boolAt(v, "is_error"); failed {
		return "", errors.New("claude 回報 is_error")
	}
	root, _ := asMap(v)
	usage, _ := asMap(root["modelUsage"])
	var found []string
	for key, entry := range usage {
		id := key
		if canonical, ok := strAt(entry, "canonicalModel"); ok {
			id = canonical
		}
		if strings.HasPrefix(id, "claude-"+alias+"-") {
			found = append(found, id)
		}
	}
	if len(found) != 1 {
		return "", fmt.Errorf("modelUsage 裡對得上 %s 的模型有 %d 個", alias, len(found))
	}
	return found[0], nil
}

func (w *ClaudeAliasWatch) probe(ctx context.Context, host, alias string) (string, error) {
	res, err := w.Exec(ports.WithExecBudget(ctx, ClaudeAliasProbeTimeout), host, claudeAliasScript(alias))
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("claude 結束碼 %d", res.ExitCode)
	}
	return parseClaudeAliasModel(alias, res.Stdout)
}

func (w *ClaudeAliasWatch) load(ctx context.Context) *claudeAliasState {
	st := &claudeAliasState{}
	if data, err := w.Files.ReadFile(ctx, filepath.Join(w.DataDir, claudeAliasFile), maxLastKnownBytes); err == nil {
		if err := serdejson.UnmarshalString(string(data), st); err != nil {
			st = &claudeAliasState{}
		}
	}
	if st.Pushed == nil {
		st.Pushed = []string{}
	}
	if st.Hosts == nil {
		st.Hosts = map[string]claudeAliasHost{}
	}
	return st
}

func (w *ClaudeAliasWatch) save(ctx context.Context) {
	text, err := encodeJSON(w.state)
	if err == nil {
		err = w.Files.WriteFileAtomic(ctx, filepath.Join(w.DataDir, claudeAliasFile), []byte(text), 0o600)
	}
	if err != nil {
		slog.Warn("claude alias 狀態寫不進去", "error", err.Error())
	}
}

func (w *ClaudeAliasWatch) Run(ctx context.Context) {
	if w.state == nil {
		w.state = w.load(ctx)
	}
	for _, host := range w.Hosts.Names(ctx) {
		version, ok := w.Versions.InstalledClaudeVersion(ctx, host)
		prev := w.state.Hosts[host]
		if !ok || prev.Version == version {
			continue
		}
		next := claudeAliasHost{Version: version, Models: map[string]string{}}
		for alias, model := range prev.Models {
			next.Models[alias] = model
		}
		var payloads []map[string]any
		for _, alias := range claudeAliases {
			model, err := w.probe(ctx, host, alias)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				slog.Warn("claude alias 探測失敗，略過", "host", host, "alias", alias, "version", version, "error", err.Error())
				continue
			}
			old := next.Models[alias]
			next.Models[alias] = model
			change := alias + " → " + model
			if old == "" || old == model || slices.Contains(w.state.Pushed, change) {
				continue
			}
			w.state.Pushed = append(w.state.Pushed, change)
			payloads = append(payloads, map[string]any{
				"title": "新模型上線",
				"body":  "Claude：" + change,
				"tag":   "new-model:claude-alias:" + alias + ":" + model,
				"url":   "/",
			})
		}
		w.state.Hosts[host] = next
		w.save(ctx)
		if len(payloads) > 0 && w.Push.SettingEnabled(ctx, newModelsSwitchKey) {
			for _, p := range payloads {
				w.Push.SendPlain(ctx, p)
			}
		}
	}
}
