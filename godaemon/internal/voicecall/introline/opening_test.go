package introline

import (
	"strings"
	"testing"
)

func TestTheOneLineOpeningIsRecognisedWithTheMishearingsOfTheTrial(t *testing.T) {
	style := "請用台灣的說法"
	line := Sentence("若姬", style)
	for _, swap := range [][2]string{{"姬", "基"}, {"叫", "教"}, {"相近", "像金"}, {"有", "由"}, {"者", "這"}} {
		line = strings.Replace(line, swap[0], swap[1], 1)
	}
	if !Is("若姬", style, line) {
		t.Fatal(line)
	}
}
