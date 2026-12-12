package baseline

import (
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	MergeKey    = "merge_key"
	Manual      = "manual"
	WriteFile   = "write_file"
	InstallTool = "install_tool"

	NeedsSudo     = "needs_sudo"
	Interactive   = "interactive"
	OSUnknown     = "os_unknown"
	NoValue       = "no_value"
	NoTemplate    = "no_template"
	NoInstaller   = "no_installer"
	InvalidJSON   = "invalid_json"
	Secret        = "secret"
	ParentMissing = "parent_missing"
	Unknown       = "unknown"
)

type FixAction struct {
	ID       string  `json:"id"`
	Action   string  `json:"action"`
	Severity string  `json:"severity"`
	Target   string  `json:"target"`
	Key      *string `json:"key,omitempty"`
	Value    any     `json:"value,omitempty"`
	Reason   string  `json:"reason,omitempty"`
	Command  *string `json:"command,omitempty"`
}

func (a FixAction) fixable() bool {
	return a.Action == MergeKey || a.Action == WriteFile || a.Action == InstallTool
}

type Plan struct {
	Actions []FixAction `json:"actions"`
	PlanRev string      `json:"plan_rev"`
}

func (p Plan) Fixable() []string {
	out := []string{}
	for _, a := range p.Actions {
		if a.fixable() {
			out = append(out, a.ID)
		}
	}
	return out
}

func manual(id, severity, target string, key *string, reason string) FixAction {
	return FixAction{ID: id, Action: Manual, Severity: severity, Target: target, Key: key, Reason: reason}
}

func Build(m *Manifest, values *Values, issues []Issue) Plan {
	return BuildOn(m, values, issues, nil)
}

func BuildOn(m *Manifest, values *Values, issues []Issue, os *string) Plan {
	ids := make(map[string]bool, len(issues))
	for _, i := range issues {
		ids[i.ID] = true
	}
	seen := map[string]bool{}
	actions := []FixAction{}
	for _, i := range issues {
		if seen[i.ID] {
			continue
		}
		seen[i.ID] = true
		if a, ok := actionFor(m, values, ids, i, os); ok {
			actions = append(actions, a)
		}
	}
	rev, err := serdejson.Marshal(actions)
	if err != nil {
		rev = nil
	}
	return Plan{Actions: actions, PlanRev: ShortHash(rev)}
}

func actionFor(m *Manifest, values *Values, ids map[string]bool, i Issue, os *string) (FixAction, bool) {
	id, sev := i.ID, i.Severity
	if id == "agy.rtk_rewrite" {
		return FixAction{ID: id, Action: WriteFile, Severity: sev, Target: "agy/rtk-rewrite"}, true
	}
	if id == "gitconfig.token" {
		return manual(id, sev, "git/.gitconfig", nil, Secret), true
	}
	if tool, ok := strings.CutPrefix(id, "tool."); ok {
		return toolAction(values, id, sev, tool, os), true
	}
	if key, ok := strings.CutPrefix(id, "codex.config.toml:"); ok {
		if slices.ContainsFunc(strings.Split(key, "."), codexForbidden) {
			return FixAction{}, false
		}
		target := "codex/config.toml"
		if ids["codex.config.toml"] {
			return manual(id, sev, target, &key, ParentMissing), true
		}
		if findCodexKey(m.CodexKeys, key) == nil {
			return manual(id, sev, target, &key, Unknown), true
		}
		if v, ok := values.Codex[key]; ok {
			return FixAction{ID: id, Action: MergeKey, Severity: sev, Target: target, Key: &key, Value: v}, true
		}
		return manual(id, sev, target, &key, NoValue), true
	}
	for _, c := range []struct {
		cli   string
		files []Item
	}{{"codex", m.CodexFiles}, {"herdr", m.HerdrFiles}} {
		if file, ok := strings.CutPrefix(id, c.cli+"."); ok {
			reason := Unknown
			if findItem(c.files, file) != nil {
				reason = NoTemplate
			}
			return manual(id, sev, c.cli+"/"+file, nil, reason), true
		}
	}
	if rest, ok := strings.CutPrefix(id, "claude."); ok {
		return claudeAction(m, values, ids, i, rest), true
	}
	return manual(id, sev, "", nil, Unknown), true
}

func toolAction(values *Values, id, sev, tool string, os *string) FixAction {
	target := "tool/" + tool
	install, ok := values.Installs[tool]
	if !ok {
		return manual(id, sev, target, nil, NoInstaller)
	}
	var command *string
	sudo := false
	switch {
	case os != nil && *os == "Darwin":
		command = install.Darwin
	case os != nil && *os == "Linux":
		command, sudo = install.Linux, install.LinuxSudo
	default:
		return manual(id, sev, target, nil, OSUnknown)
	}
	if command == nil {
		return manual(id, sev, target, nil, NoInstaller)
	}
	if sudo {
		a := manual(id, sev, target, nil, NeedsSudo)
		a.Command = command
		return a
	}
	return FixAction{ID: id, Action: InstallTool, Severity: sev, Target: target, Command: command}
}

func rsplitOnce(s, sep string) (before, after string, ok bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return "", "", false
	}
	return s[:i], s[i+len(sep):], true
}

func claudeAction(m *Manifest, values *Values, ids map[string]bool, i Issue, rest string) FixAction {
	id, sev := i.ID, i.Severity
	if ident, name, ok := rsplitOnce(rest, ".settings.json:"); ok {
		target := "claude:" + ident + "/settings.json"
		if name == "json" {
			return manual(id, sev, target, nil, InvalidJSON)
		}
		k := findClaudeKey(m.ClaudeKeys, name)
		if k == nil {
			return manual(id, sev, target, &name, Unknown)
		}
		key := k.Key
		if ids["claude."+ident+".settings.json"] {
			return manual(id, sev, target, &key, ParentMissing)
		}
		if v, ok := values.Claude[name]; ok {
			return FixAction{ID: id, Action: MergeKey, Severity: sev, Target: target, Key: &key, Value: v}
		}
		return manual(id, sev, target, &key, NoValue)
	}
	if ident, plugin, ok := rsplitOnce(rest, ".plugin:"); ok {
		key := "enabledPlugins." + plugin
		return manual(id, sev, "claude:"+ident+"/settings.json", &key, Interactive)
	}
	for _, f := range m.ClaudeFiles {
		if ident, ok := strings.CutSuffix(rest, "."+f.Name); ok {
			target := "claude:" + ident + "/" + f.Name
			if _, ok := values.Templates[f.Name]; ok {
				return FixAction{ID: id, Action: WriteFile, Severity: sev, Target: target}
			}
			return manual(id, sev, target, nil, NoTemplate)
		}
	}
	return manual(id, sev, "", nil, Unknown)
}
