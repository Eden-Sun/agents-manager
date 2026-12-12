package upstreamupdate

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const (
	NpmClaudeLatest   = "https://registry.npmjs.org/@anthropic-ai/claude-code/latest"
	npmClaudePage     = "https://www.npmjs.com/package/@anthropic-ai/claude-code"
	codexReleasesPage = "https://github.com/openai/codex/releases"
	herdrReleasesPage = "https://github.com/herdrdev/herdr/releases"
	HerdrReleasesAPI  = "https://api.github.com/repos/herdrdev/herdr/releases?per_page=30"
	GrokStableURL     = "https://storage.googleapis.com/grok-build-public-artifacts/cli/stable"
	GrokUpdateCommand = "grok update"
	AgyManifestBase   = "https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests"
	MuseChannelURL    = "https://api.meta.ai/muse-code/channels/muse-stable"
	MuseInstall       = "MUSE_NO_AUTO_UPDATE=0 MUSE_SYNC_UPDATE=1 muse --version"
)

var Kinds = [6]string{"claude", "codex", "herdr", "grok", "agy", "muse"}

func versionString(s string) (string, bool) {
	parts, ok := rstime.ParseVersion(s)
	if !ok {
		return "", false
	}
	out := make([]string, len(parts))
	for i, n := range parts {
		out[i] = strconv.FormatUint(n, 10)
	}
	return strings.Join(out, "."), true
}

func cliVersionString(line string) (string, bool) {
	for _, t := range strings.Fields(line) {
		if !strings.Contains(t, ".") {
			continue
		}
		if v, ok := versionString(t); ok {
			return v, true
		}
	}
	return "", false
}

func compareVersions(a, b string) int {
	av, aok := rstime.ParseVersion(a)
	bv, bok := rstime.ParseVersion(b)
	if !aok || !bok {
		if aok == bok {
			return 0
		}
		if aok {
			return 1
		}
		return -1
	}
	return slices.Compare(av, bv)
}

func maxVersion(candidates []string) (string, bool) {
	best, found := "", false
	for _, c := range candidates {
		if !found || compareVersions(c, best) >= 0 {
			best, found = c, true
		}
	}
	return best, found
}

func SourceURL(kind string) string {
	if kind == "codex" {
		return codexReleasesPage
	}
	if kind == "herdr" {
		return herdrReleasesPage
	}
	if kind == "grok" {
		return GrokStableURL
	}
	if kind == "agy" {
		return AgyManifestBase
	}
	if kind == "muse" {
		return MuseChannelURL
	}
	return npmClaudePage
}

func NpmLatest(raw string) (string, error) {
	var doc any
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return "", fmt.Errorf("讀 npm registry 回應失敗：%v", err)
	}
	root, _ := doc.(map[string]any)
	v, ok := root["version"].(string)
	if !ok {
		return "", errors.New("npm registry 回應沒有 version")
	}
	out, ok := versionString(v)
	if !ok {
		return "", fmt.Errorf("npm registry 的 version 看不懂：「%s」", v)
	}
	return out, nil
}

func GrokLatest(body string) (string, error) {
	t := strings.TrimSpace(body)
	oneToken := t != "" && len(strings.Fields(t)) == 1
	if v, ok := versionString(t); ok && oneToken && strings.Contains(v, ".") && v == strings.TrimLeft(t, "v") {
		return v, nil
	}
	head := []rune(t)
	if len(head) > 60 {
		head = head[:60]
	}
	return "", fmt.Errorf("grok 的 stable 指標看不懂：「%s」", string(head))
}

func museCore(raw string) (string, bool) {
	core, _, _ := strings.Cut(raw, "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return "", false
	}
	for _, p := range parts {
		if p == "" || len(p) > 9 || strings.Trim(p, "0123456789") != "" {
			return "", false
		}
	}
	return core, true
}

func MuseLatest(body string) (string, error) {
	var doc any
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		return "", fmt.Errorf("讀 muse channel 回應失敗：%v", err)
	}
	root, _ := doc.(map[string]any)
	raw, ok := root["version"].(string)
	if !ok {
		return "", errors.New("muse channel 回應沒有 version")
	}
	core, ok := museCore(raw)
	if !ok {
		head := []rune(raw)
		return "", fmt.Errorf("muse channel 的 version 看不懂：「%s」", string(head[:min(len(head), 60)]))
	}
	return core, nil
}

func rustLines(s string) []string {
	if s == "" {
		return nil
	}
	lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}
	return lines
}

func changelogVersions(md string) []string {
	var out []string
	for _, line := range rustLines(md) {
		rest, ok := strings.CutPrefix(line, "## ")
		if !ok {
			indented, found := strings.CutPrefix(strings.TrimLeftFunc(line, unicode.IsSpace), "## ")
			if !found {
				continue
			}
			if _, isVersion := versionString(strings.TrimSpace(indented)); !isVersion {
				continue
			}
			rest = indented
		}
		if v, ok := versionString(strings.TrimSpace(rest)); ok {
			out = append(out, v)
		}
	}
	return out
}

func CodexReleasesToMD(raw string) (string, error) {
	var doc any
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return "", fmt.Errorf("讀 releases 失敗：%v", err)
	}
	arr, ok := doc.([]any)
	if !ok {
		return "", errors.New("releases 不是陣列")
	}
	var b strings.Builder
	for _, item := range arr {
		r, _ := item.(map[string]any)
		if draft, _ := r["draft"].(bool); draft {
			continue
		}
		if pre, _ := r["prerelease"].(bool); pre {
			continue
		}
		tag, _ := r["tag_name"].(string)
		for strings.HasPrefix(tag, "rust-") {
			tag = strings.TrimPrefix(tag, "rust-")
		}
		ver, ok := versionString(tag)
		if !ok || strings.Contains(strings.TrimLeft(tag, "v"), "-") {
			continue
		}
		body, _ := r["body"].(string)
		fmt.Fprintf(&b, "## %s\n\n%s\n\n", ver, strings.TrimSpace(body))
	}
	if b.Len() == 0 {
		return "", errors.New("releases 裡沒有正式版")
	}
	return b.String(), nil
}

func CodexLatest(releasesMD string) (string, error) {
	best, ok := maxVersion(changelogVersions(releasesMD))
	if !ok {
		return "", errors.New("GitHub releases 裡沒有正式版")
	}
	return best, nil
}

func HerdrLatest(releasesJSON string) (string, error) {
	md, err := CodexReleasesToMD(releasesJSON)
	if err != nil {
		return "", err
	}
	return CodexLatest(md)
}
