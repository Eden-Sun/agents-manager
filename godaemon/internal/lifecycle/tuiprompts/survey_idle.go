package tuiprompts

func SurveyComposerIsIdle(screen string) bool {
	var kept []string
	for _, l := range splitLines(screen) {
		if flatten(l) != "" {
			kept = append(kept, l)
		}
	}
	return ComposerIsIdle(kept[max(len(kept)-surveyTailLines, 0):])
}
