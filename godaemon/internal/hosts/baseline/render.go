package baseline

import (
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
)

func shWords(items []string) string {
	quoted := make([]string, len(items))
	for i, w := range items {
		quoted[i] = hosts.SHQuote(w)
	}
	return strings.Join(quoted, " ")
}

func names(items []Item) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.Name
	}
	return out
}

func RenderBaselineSh(m *Manifest) string {
	toolsInner := strings.ReplaceAll(shWords(names(m.Tools)), "'", `'\''`)
	claudeKeys := make([]string, len(m.ClaudeKeys))
	for i, k := range m.ClaudeKeys {
		claudeKeys[i] = k.Name + "=" + k.Key
	}
	codexKeys := make([]string, len(m.CodexKeys))
	for i, k := range m.CodexKeys {
		check := "present"
		if k.Check == CodexTrue {
			check = "true"
		}
		codexKeys[i] = check + ":" + k.Key
	}
	agyRTK := ""
	if m.AgyRTK != "" {
		agyRTK = agyRTKProbeSH
	}
	return strings.NewReplacer(
		"__AM_TOOLS_INNER__", toolsInner,
		"__AM_TOOLS__", shWords(names(m.Tools)),
		"__AM_CLAUDE_FILES__", shWords(names(m.ClaudeFiles)),
		"__AM_CLAUDE_KEYS__", shWords(claudeKeys),
		"__AM_MAC_ONLY_PLUGINS__", shWords(m.MacOnlyPlugins),
		"__AM_CODEX_FILES__", shWords(names(m.CodexFiles)),
		"__AM_CODEX_KEYS__", shWords(codexKeys),
		"__AM_HERDR_FILES__", shWords(names(m.HerdrFiles)),
		"__AM_AGY_RTK__", agyRTK,
	).Replace(baselineSHTemplate)
}
