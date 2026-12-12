package changelog

import (
	"fmt"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/upstreamupdate"
)

const (
	claudeURL         = "https://raw.githubusercontent.com/anthropics/claude-code/main/CHANGELOG.md"
	claudeReleasesAPI = "https://api.github.com/repos/anthropics/claude-code/releases?per_page=30"
	codexReleasesAPI  = "https://api.github.com/repos/openai/codex/releases?per_page=30"
	codexReleasesPage = "https://github.com/openai/codex/releases"
	herdrURL          = "https://raw.githubusercontent.com/herdrdev/herdr/master/CHANGELOG.md"
	herdrReleasesAPI  = "https://api.github.com/repos/herdrdev/herdr/releases?per_page=30"
	agyURL            = "https://raw.githubusercontent.com/google-antigravity/antigravity-cli/refs/heads/main/CHANGELOG.md"
	agyReleasesAPI    = "https://api.github.com/repos/google-antigravity/antigravity-cli/releases?per_page=30"
	agyPage           = "https://github.com/google-antigravity/antigravity-cli/blob/main/CHANGELOG.md"
	grokBase          = "https://storage.googleapis.com/grok-build-public-artifacts/cli/changelogs"
)

var allowedPrefixes = []string{
	"https://raw.githubusercontent.com/google-antigravity/antigravity-cli/",
	"https://api.github.com/repos/google-antigravity/antigravity-cli/",
	grokBase + "/",
	upstreamupdate.GrokStableURL,
}

func HasFeed(kind string) bool {
	switch kind {
	case "claude", "codex", "herdr", "agy", "grok":
		return true
	}
	return false
}

func releasesURL(kind string) (string, bool) {
	switch kind {
	case "agy":
		return agyReleasesAPI, true
	case "claude":
		return claudeReleasesAPI, true
	case "herdr":
		return herdrReleasesAPI, true
	}
	return "", false
}

func sourceURL(kind string) string {
	switch kind {
	case "codex":
		return codexReleasesPage
	case "herdr":
		return herdrURL
	case "agy":
		return agyPage
	case "grok":
		return upstreamupdate.GrokStableURL
	}
	return claudeURL
}

func SourceURLFor(kind, version string) string {
	if kind == "grok" {
		if url, err := grokFeedURL(version); err == nil {
			return url
		}
	}
	return sourceURL(kind)
}

func grokFeedURL(version string) (string, error) {
	parts := strings.Split(version, ".")
	strict := len(parts) == 3
	for _, p := range parts {
		strict = strict && p != "" && strings.Trim(p, "0123456789") == ""
	}
	if !strict {
		head := []rune(version)
		return "", fmt.Errorf("grok 版本看不懂：「%s」", string(head[:min(len(head), 60)]))
	}
	return grokBase + "/" + version + ".external.md", nil
}
