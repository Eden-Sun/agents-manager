package config

import (
	"strings"
	"testing"
)

func TestTheMeetingProjectIsKept(t *testing.T) {
	if got := mustParse(t, "").Meeting.Project; got != "" {
		t.Errorf("default %q", got)
	}
	if got := mustParse(t, "[meeting]\nproject = \" p-1 \"\n").Meeting; got.Project != "p-1" || got.Name != MeetingNameDefault {
		t.Errorf("%+v", got)
	}
}

func TestTheMeetingNameIsOneShortLine(t *testing.T) {
	for text, want := range map[string]string{
		"": MeetingNameDefault, "[meeting]\nname = \"  \"\n": MeetingNameDefault,
		"[meeting]\nname = \" 小克 \"\n":                            "小克",
		"[meeting]\nname = \"Mo\\n@file \\\"x\"\n":                "Mofile x",
		"[meeting]\nname = \"" + strings.Repeat("字", 50) + "\"\n": strings.Repeat("字", meetingNameMaxRunes),
	} {
		if got := mustParse(t, text).Meeting.Name; got != want {
			t.Errorf("%q: %q", text, got)
		}
	}
}
