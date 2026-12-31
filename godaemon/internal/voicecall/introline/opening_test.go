package introline

import (
	"strings"
	"testing"
)

func TestTheOneLineOpeningIsRecognisedWithTheMishearingsOfTheTrial(t *testing.T) {
	style := "請用台灣的說法"
	for _, swaps := range [][][2]string{{{"姬", "基"}}, {{"姬", "基"}, {"詞", "持"}}, {{"姬", "基"}, {"片", "偏"}, {"者", "這"}}, {{"姬", "基"}, {"換", "幻"}, {"由", "有"}}} {
		line := Sentence("若姬", style)
		for _, swap := range swaps {
			line = strings.Replace(line, swap[0], swap[1], 1)
		}
		if !Is("若姬", style, line) {
			t.Error(line)
		}
	}
}
