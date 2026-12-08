package tuiprompts

import (
	"hash/fnv"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
)

const (
	surveyTailLines     = 14
	surveyQuestionLines = 3
	surveyOptionGap     = 3
	surveyQuestion      = "how is claude doing"
	pressKeysOnSurvey   = true
)

var surveyLabels = []string{"dismiss", "bad", "fine", "good"}

func hasSurveyOption(line string, number int, label string) bool {
	needle := strconv.Itoa(number) + ":"
	offset := 0
	for {
		idx := strings.Index(line[offset:], needle)
		if idx < 0 {
			return false
		}
		start := offset + idx
		boundary := true
		if start > 0 {
			r := lastRune(line[:start])
			boundary = !isASCIIAlnum(r)
		}
		rest := strings.TrimLeftFunc(line[start+len(needle):], unicode.IsSpace)
		labelEnd := byteIndexAfterRunes(rest, len([]rune(label)))
		labelBoundary := true
		if labelEnd < len(rest) {
			labelBoundary = !isASCIIAlpha(firstRuneOf(rest[labelEnd:]))
		}
		if boundary && asciiEqualFold(rest[:labelEnd], label) && labelBoundary {
			return true
		}
		offset = start + len(needle)
	}
}

func surveyOptions(line string) [4]bool {
	f := flatten(line)
	var out [4]bool
	for n, label := range surveyLabels {
		out[n] = hasSurveyOption(f, n, label)
	}
	return out
}

func surveySpanWhere(screen string, composerOK func(string) bool) (int, int, bool) {
	type keptLine struct {
		n    int
		raw  string
		flat string
	}
	var kept []keptLine
	for n, l := range splitLines(screen) {
		if f := flatten(l); f != "" {
			kept = append(kept, keptLine{n, l, f})
		}
	}
	from := max(len(kept)-surveyTailLines, 0)
	rawTail := make([]string, 0, len(kept)-from)
	tail := make([]string, 0, len(kept)-from)
	for _, k := range kept[from:] {
		rawTail = append(rawTail, k.raw)
		tail = append(tail, k.flat)
	}
	for start := range tail {
		for end := start + 1; end <= min(len(tail), start+surveyQuestionLines); end++ {
			if !strings.Contains(strings.Join(tail[start:end], " "), surveyQuestion) {
				continue
			}
			optionEnd := min(len(tail), end+surveyOptionGap)
			var found [4]bool
			lastRow := -1
			for i := start; i < optionEnd; i++ {
				if !isOptionRow(tail[i]) {
					continue
				}
				for slot, present := range surveyOptions(tail[i]) {
					found[slot] = found[slot] || present
				}
				lastRow = i
			}
			count := 0
			for _, p := range found {
				if p {
					count++
				}
			}
			if count < 3 || lastRow < 0 {
				continue
			}
			below, ok := composerRowBelow(rawTail[lastRow+1:])
			if !ok || !composerOK(below) {
				continue
			}
			questionRow := start
			for j := end - 1; j >= start; j-- {
				if strings.Contains(strings.Join(tail[j:end], " "), surveyQuestion) {
					questionRow = j
					break
				}
			}
			return kept[from+questionRow].n, kept[from+lastRow].n, true
		}
	}
	return 0, 0, false
}

func IsFeedbackSurvey(screen string) bool {
	_, _, ok := FeedbackSurveySpan(screen)
	return ok
}

func FeedbackSurveySpan(screen string) (int, int, bool) {
	return surveySpanWhere(screen, func(rest string) bool {
		return rest == "❯" || rest == "›" || rest == ">"
	})
}

func StrayZeroUnderSurvey(screen string) bool {
	_, _, ok := surveySpanWhere(screen, func(rest string) bool {
		return rest == "❯0" || rest == "›0" || rest == ">0"
	})
	if !ok {
		return false
	}
	text, ok := composer.ComposerTextWhole("claude", screen)
	return ok && strings.TrimFunc(text, unicode.IsSpace) == "0"
}

type SurveyFingerprintState struct {
	Fingerprint     uint64
	AttemptComplete bool
	StrayCleanups   uint8
}

func SurveyFingerprint(text string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(text))
	return h.Sum64()
}

func DaemonDismissesSurvey() bool {
	return pressKeysOnSurvey
}

func lastRune(s string) rune {
	r, _ := utf8.DecodeLastRuneInString(s)
	return r
}

func firstRuneOf(s string) rune {
	r, _ := utf8.DecodeRuneInString(s)
	return r
}
