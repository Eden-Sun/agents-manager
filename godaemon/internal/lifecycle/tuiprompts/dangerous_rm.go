package tuiprompts

import (
	"slices"
	"strings"
	"unicode"
)

const (
	rmDialogTailLines = 16
	rmWarningLookback = 40
	rmCommandLookback = 200
)

type DangerousRm struct {
	Warning          string
	Target           string
	Command          string
	CommandTruncated bool
	CommandRows      int
	YesNoOnYes       bool
	Unverified       bool
	Rmdir            bool
}

var rmFooters = []string{
	"Esc to cancel · Tab to amend",
	"Esc to cancel · Tab to amend · ctrl+x r to report unwanted prompt",
	"tab to amend · ctrl+x r to report unwanted prompt · esc to cancel",
}

var unverifiedRm = []string{
	"dangerous rm operation not ruled out",
	"claude code can't be sure",
	"checking this command took too long, and it may remove files",
	"this command could not be checked for dangerous rm operations",
	"this command could not be fully checked for dangerous rm operations",
	"this shell -c script runs rm and could not be checked",
	"this command passes a shell -c script that runs rm",
}

func rmWarningEnd(norm []string, warn, question int) int {
	for i := warn + 1; i < question; i++ {
		if strings.HasPrefix(norm[i], "⚠") || strings.Contains(norm[i], "will automatically deny") || strings.Contains(norm[i], "will automatically block") {
			return i
		}
	}
	return question
}

func yesNoOnYes(after []string) bool {
	if len(after) != 3 || !slices.Contains(rmFooters, stripBox(after[2])) {
		return false
	}
	for i, want := range []string{"Yes", "No"} {
		n, cursor, ok := menuRow(after[i])
		_, label, _ := strings.Cut(stripBox(after[i]), ". ")
		if !ok || n != i+1 || cursor != (i == 0) || strings.TrimSpace(label) != want {
			return false
		}
	}
	return true
}

func DangerousRmPrompt(screen string) (DangerousRm, bool) {
	return dangerousRmPromptInner(DialogView(screen))
}

func dangerousRmPromptInner(screen string) (DangerousRm, bool) {
	raw := nonBlankLines(screen)
	start := max(len(raw)-rmWarningLookback, 0)
	tailRaw := raw[start:]
	if ComposerIsIdle(tailOf(raw, rmDialogTailLines)) {
		return DangerousRm{}, false
	}
	norm := normAll(tailRaw)
	question := -1
	for i, l := range norm {
		if strings.HasPrefix(l, "do you want to proceed") {
			question = i
		}
	}
	if question < 0 || len(tailRaw)-question > rmDialogTailLines {
		return DangerousRm{}, false
	}
	if after := norm[question+1:]; !(lineStartsWith(after, "1. yes") && lineStartsWith(after, "2. no")) {
		return DangerousRm{}, false
	}
	warn, unverified, rmdir := -1, false, false
	for i := question - 1; i >= 0 && !isDashRule(tailRaw[i]) && !isComposerRule(tailRaw[i]) && norm[i] != "bash command"; i-- {
		text := strings.Join(norm[i:rmWarningEnd(norm, i, question)], " ")
		unverified = slices.ContainsFunc(unverifiedRm, func(p string) bool { return strings.HasPrefix(text, p) })
		rmdir = strings.HasPrefix(text, "dangerous rmdir operation")
		if unverified || rmdir || strings.HasPrefix(text, "dangerous rm operation") {
			warn = i
			break
		}
	}
	if warn < 0 {
		return DangerousRm{}, false
	}
	warning := stripBox(tailRaw[warn])
	for _, l := range tailRaw[warn+1 : rmWarningEnd(norm, warn, question)] {
		warning += " " + stripBox(l)
	}
	target := ""
	if _, t, found := strings.Cut(warning, ": "); found && !unverified {
		t, _, _ = strings.Cut(t, " in `")
		target = strings.TrimSpace(t)
	}

	absWarn := start + warn
	above := raw[max(absWarn-rmCommandLookback, 0):absWarn]
	commandRows := 0
	gutterOrFirst := func(block []string) string {
		var gutter []string
		defer func() {
			if commandRows = len(gutter); commandRows == 0 {
				commandRows = len(block)
			}
		}()
		for _, l := range block {
			if strings.HasPrefix(strings.TrimLeftFunc(l, unicode.IsSpace), "│") {
				gutter = append(gutter, stripGutter(l))
			}
		}
		if len(gutter) == 0 {
			if len(block) == 0 {
				return ""
			}
			return stripBox(block[0])
		}
		return strings.Join(gutter, "\n")
	}

	command := ""
	commandTruncated := false
	found := false
	for h := len(above) - 1; h >= 0; h-- {
		if normLine(above[h]) != "bash command" {
			continue
		}
		block := above[h+1:]
		if rules := dashRules(block); len(rules) >= 2 {
			block = block[rules[0]+1 : rules[1]]
		}
		command = gutterOrFirst(block)
		found = true
		break
	}
	if !found {
		if rules := dashRules(above); len(rules) > 0 {
			closeAt := rules[len(rules)-1]
			openAt := -1
			if len(rules) >= 2 {
				openAt = rules[len(rules)-2] + 1
			}
			commandTruncated = openAt < 0
			lo := max(openAt, 0)
			var gutter []string
			for _, l := range above[lo:closeAt] {
				if strings.HasPrefix(strings.TrimLeftFunc(l, unicode.IsSpace), "│") {
					gutter = append(gutter, stripGutter(l))
				}
			}
			if len(gutter) > 0 {
				command = strings.Join(gutter, "\n")
				commandRows = len(gutter)
			}
		}
	}
	return DangerousRm{
		Warning:          warning,
		Target:           target,
		Command:          command,
		CommandTruncated: commandTruncated && command != "",
		CommandRows:      commandRows,
		YesNoOnYes:       yesNoOnYes(tailRaw[question+1:]),
		Unverified:       unverified,
		Rmdir:            rmdir,
	}, true
}

func dashRules(lines []string) []int {
	var out []int
	for i, l := range lines {
		if isDashRule(l) {
			out = append(out, i)
		}
	}
	return out
}

func isDashRule(line string) bool {
	t := strings.TrimSpace(line)
	return t != "" && strings.Trim(t, "╌") == ""
}

func stripBox(line string) string {
	t := strings.TrimSpace(line)
	t = strings.TrimLeft(t, "│┃▎")
	t = strings.TrimSpace(t)
	t = strings.TrimRight(t, "│┃")
	return strings.TrimSpace(t)
}

func stripGutter(line string) string {
	t := strings.TrimLeft(strings.TrimLeftFunc(line, unicode.IsSpace), "│┃▎")
	if rest, ok := strings.CutPrefix(t, " "); ok {
		t = rest
	}
	return strings.TrimRightFunc(t, unicode.IsSpace)
}
