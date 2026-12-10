package start

import (
	_ "embed"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
)

//go:embed assets/stage.sh
var stageTemplate string

//go:embed assets/companion.sh
var companionTemplate string

func remoteStageScript(oldProjects, newProjects, cwdKey, fname string, stem *string) string {
	companion := ""
	if stem != nil {
		companion = remoteCompanionScript(*stem)
	}
	return strings.NewReplacer(
		"{old}", herdr.ShQuote(oldProjects),
		"{new}", herdr.ShQuote(newProjects),
		"{key}", herdr.ShQuote(cwdKey),
		"{name}", herdr.ShQuote(fname),
		"{companion}", companion,
	).Replace(stageTemplate)
}

func remoteCompanionScript(stem string) string {
	return strings.ReplaceAll(companionTemplate, "{stem}", herdr.ShQuote(stem))
}

func parseStageOutput(out string) string {
	if strings.Contains(out, "AM_SAME") || strings.Contains(out, "AM_STAGED") {
		return ""
	}
	return "transcript_missing"
}
