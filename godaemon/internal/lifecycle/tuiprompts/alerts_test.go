package tuiprompts

import (
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/lcaux"
)

type alertClassifier struct{}

func (alertClassifier) HeldMessagePromptStart(screen string) (int, bool) {
	return HeldMessagePromptStart(screen)
}

func (alertClassifier) HasColdResumeChoice(screen string) bool {
	_, ok := ColdResumeChoice(screen)
	return ok
}

func (alertClassifier) DaemonDismissesSurvey() bool { return DaemonDismissesSurvey() }

func (alertClassifier) IsFeedbackSurvey(screen string) bool { return IsFeedbackSurvey(screen) }

func (alertClassifier) IsSwitchModelDialog(screen string) bool { return IsSwitchModelDialog(screen) }

func TestNotPressingMeansTheSurveyMustBeAlertable(t *testing.T) {
	_, alertable := lcaux.AlertableQuestion(survey, alertClassifier{})
	if !DaemonDismissesSurvey() && !alertable {
		t.Error("不按鍵就一定要吵人")
	}
}

func TestTheQuotePrefixSurvivesNormLineSoNoMatcherSeesADialog(t *testing.T) {
	for _, fixture := range []string{dangerousRm, dangerousRmOneRow, dangerousRm2286Multiline, permission2286Bash} {
		quoted := lcaux.QuoteLines(fixture)
		for _, line := range splitLines(quoted) {
			if !strings.HasPrefix(line, lcaux.QuotePrefix) {
				t.Errorf("quoted line %q lacks %q", line, lcaux.QuotePrefix)
			}
		}
		assertNoDialogRecognised(t, quoted+"\n", "引用文直接印在畫面尾端")
		assertNoDialogRecognised(t, lcaux.AlertMessageFor("kid", fixture), "整則通知直接印在畫面尾端")
	}
}
