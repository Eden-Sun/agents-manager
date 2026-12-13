package trust

import (
	"errors"
	"fmt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/codexhook"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

var claudeKeys = []string{"hasTrustDialogAccepted", "hasClaudeMdExternalIncludesApproved", "hasClaudeMdExternalIncludesWarningShown"}

func StorePath(kind string, env map[string]string, home string) (string, bool) {
	dir := func(key, fallback string) string {
		if v := strings.TrimSpace(env[key]); v != "" {
			return config.ExpandHome(v, home)
		}
		return fallback
	}
	switch kinds.Harness(kind) {
	case "claude":
		return filepath.Join(dir("CLAUDE_CONFIG_DIR", home), ".claude.json"), true
	case "codex":
		return filepath.Join(dir("CODEX_HOME", home+"/.codex"), "config.toml"), true
	case "grok":
		return filepath.Join(dir("GROK_HOME", home+"/.grok"), "trusted_folders.toml"), true
	case "agy":
		return filepath.Join(dir("HOME", home), ".gemini", "antigravity-cli", "settings.json"), true
	}
	return "", false
}

func parseObject(existing, what string) (map[string]any, error) {
	if strings.TrimSpace(existing) == "" {
		return map[string]any{}, nil
	}
	v, err := serdejson.DecodeAny(existing)
	if err != nil {
		return nil, fmt.Errorf("%s is not valid JSON: %w", what, err)
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New(what + " is not a JSON object")
	}
	return obj, nil
}

func render(v any) (string, bool, error) {
	out, err := serdejson.MarshalPrettySortedString(v)
	return out + "\n", err == nil, err
}

func ClaudeMerge(existing string, paths []string) (string, bool, error) {
	root, err := parseObject(existing, "`.claude.json`")
	if err != nil {
		return "", false, err
	}
	if _, ok := root["projects"]; !ok {
		root["projects"] = map[string]any{}
	}
	projects, ok := root["projects"].(map[string]any)
	if !ok {
		return "", false, errors.New("`projects` in `.claude.json` is not an object")
	}
	changed := false
	for _, p := range paths {
		if _, ok := projects[p]; !ok {
			projects[p] = map[string]any{}
		}
		entry, ok := projects[p].(map[string]any)
		if !ok {
			return "", false, fmt.Errorf("`projects[%s]` in `.claude.json` is not an object", p)
		}
		for _, key := range claudeKeys {
			if entry[key] != true {
				entry[key] = true
				changed = true
			}
		}
	}
	if !changed {
		return "", false, nil
	}
	return render(root)
}

func CodexMerge(existing string, paths []string) (string, bool, error) {
	return codexhook.MergeTables(existing, "codex `config.toml`", "projects", paths, func(entry map[string]any) []codexhook.TableKey {
		if entry["trust_level"] == "trusted" {
			return nil
		}
		return []codexhook.TableKey{{Key: "trust_level", Value: codexhook.TOMLString("trusted")}}
	})
}

func GrokMerge(existing string, paths []string, nowSecs int64) (string, bool, error) {
	return codexhook.MergeTables(existing, "grok `trusted_folders.toml`", "folders", paths, func(entry map[string]any) []codexhook.TableKey {
		if entry["trusted"] == true {
			return nil
		}
		return []codexhook.TableKey{{Key: "trusted", Value: "true"}, {Key: "decided_at", Value: strconv.FormatInt(nowSecs, 10)}}
	})
}

func AgyMerge(existing string, paths []string) (string, bool, error) {
	root, err := parseObject(strings.TrimPrefix(existing, "\ufeff"), "agy `settings.json`")
	if err != nil {
		return "", false, err
	}
	if _, ok := root["trustedWorkspaces"]; !ok {
		root["trustedWorkspaces"] = []any{}
	}
	list, ok := root["trustedWorkspaces"].([]any)
	if !ok {
		return "", false, errors.New("`trustedWorkspaces` in agy `settings.json` is not an array")
	}
	changed := false
	for _, p := range paths {
		if !slices.Contains(list, any(p)) {
			list = append(list, p)
			changed = true
		}
	}
	if !changed {
		return "", false, nil
	}
	root["trustedWorkspaces"] = list
	return render(root)
}

func OnboardedMerge(existing string) (string, bool, error) {
	v, err := serdejson.DecodeAny(existing)
	if err != nil {
		return "", false, nil
	}
	root, ok := v.(map[string]any)
	if !ok || root["hasCompletedOnboarding"] == true {
		return "", false, nil
	}
	if _, ok := root["oauthAccount"].(map[string]any); !ok {
		return "", false, nil
	}
	root["hasCompletedOnboarding"] = true
	out, err := serdejson.MarshalPrettySortedString(root)
	return out, err == nil, err
}
