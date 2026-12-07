package releasetriagecheck

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	claudeChangelogURL = "https://raw.githubusercontent.com/anthropics/claude-code/main/CHANGELOG.md"
	claudeReleasesAPI  = "https://api.github.com/repos/anthropics/claude-code/releases?per_page=30"
	codexReleasesAPI   = "https://api.github.com/repos/openai/codex/releases?per_page=30"
	herdrChangelogURL  = "https://raw.githubusercontent.com/herdrdev/herdr/master/CHANGELOG.md"
	herdrReleasesAPI   = "https://api.github.com/repos/herdrdev/herdr/releases?per_page=30"
	agyChangelogURL    = "https://raw.githubusercontent.com/google-antigravity/antigravity-cli/refs/heads/main/CHANGELOG.md"
	agyReleasesAPI     = "https://api.github.com/repos/google-antigravity/antigravity-cli/releases?per_page=30"
	grokStableURL      = "https://storage.googleapis.com/grok-build-public-artifacts/cli/stable"
	grokChangelogBase  = "https://storage.googleapis.com/grok-build-public-artifacts/cli/changelogs"
	npmClaudeLatestURL = "https://registry.npmjs.org/@anthropic-ai/claude-code/latest"
	agyManifestBase    = "https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests"
	agyDownloadPrefix  = "https://storage.googleapis.com/antigravity-public/antigravity-cli/"
)

var allowedFeedPrefixes = []string{
	"https://raw.githubusercontent.com/google-antigravity/antigravity-cli/",
	"https://api.github.com/repos/google-antigravity/antigravity-cli/",
	"https://storage.googleapis.com/grok-build-public-artifacts/cli/changelogs/",
	grokStableURL,
}

type FeedSource struct {
	AgyChangelog string
	AgyReleases  string
	GrokStable   string
	GrokBase     string
	Allowed      []string
}

func officialFeedSource() FeedSource {
	return FeedSource{
		AgyChangelog: agyChangelogURL,
		AgyReleases:  agyReleasesAPI,
		GrokStable:   grokStableURL,
		GrokBase:     grokChangelogBase,
		Allowed:      append([]string(nil), allowedFeedPrefixes...),
	}
}

func isOfficialFeedURL(url string) bool {
	return isAllowed(allowedFeedPrefixes, url)
}

func feedURL(kind string) (url string, isCodex bool, ok bool) {
	switch kind {
	case "claude":
		return claudeChangelogURL, false, true
	case "codex":
		return codexReleasesAPI, true, true
	case "herdr":
		return herdrChangelogURL, false, true
	case "agy":
		return agyChangelogURL, false, true
	case "grok":
		return grokStableURL, false, true
	}
	return "", false, false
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

func isStrictGrokVersion(v string) bool {
	parts := strings.Split(v, ".")
	if v == "" || len(parts) != 3 {
		return false
	}
	for _, p := range parts {
		if p == "" {
			return false
		}
		for i := 0; i < len(p); i++ {
			if p[i] < '0' || p[i] > '9' {
				return false
			}
		}
	}
	return true
}

func grokFeedURL(base, version string) (string, error) {
	if !isStrictGrokVersion(version) {
		head := version
		if utf8.RuneCountInString(head) > 60 {
			head = string([]rune(head)[:60])
		}
		return "", fmt.Errorf("grok 版本看不懂：「%s」", head)
	}
	return base + "/" + version + ".external.md", nil
}
