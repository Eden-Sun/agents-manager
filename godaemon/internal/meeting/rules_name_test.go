package meeting

import (
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall/introline"
)

func TestTheRulesAreNoQuietOrderWhenOtherTalkIsGluedOn(t *testing.T) {
	for _, name := range []string{"弱雞", "若姬"} {
		m := newNameMatcher(name, nil)
		for _, line := range []string{
			introline.Sentence(name, "") + name + "你覺得呢",
			name + "你覺得呢。" + introline.Sentence(name, ""),
			introline.Sentence(name, "請用台灣的說法") + "好，那我們開始。" + name,
		} {
			if got := m.judge(line, nil); got == matchQuiet {
				t.Error(line, got)
			}
		}
		if isBareQuietOrder(introline.Rules) || m.judge(introline.Rules, nil) != matchNone {
			t.Error("the rules alone", m.judge(introline.Rules, nil))
		}
	}
}
