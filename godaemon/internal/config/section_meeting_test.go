package config

import (
	"strings"
	"testing"
)

func TestTheMeetingProjectIsKept(t *testing.T) {
	if got := mustParse(t, "").Meeting.Project; got != "" {
		t.Errorf("default %q", got)
	}
	if got := mustParse(t, "[meeting]\nproject = \" p-1 \"\n").Meeting; got.Project != "p-1" || got.Name != MeetingNameDefault || got.Style != MeetingStyleDefault {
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

func TestTheMeetingStyleDefaultsAndClamps(t *testing.T) {
	for text, want := range map[string]string{
		"":                            MeetingStyleDefault,
		"[meeting]\nname = \"小克\"\n":  MeetingStyleDefault,
		"[meeting]\nstyle = \"\"\n":   "",
		"[meeting]\nstyle = \"  \"\n": "",
		"[meeting]\nstyle = \" 溫柔一點 \"\n":                          "溫柔一點",
		"[meeting]\nstyle = \"a\\nb \\\"c'd\"\n":                   "ab cd",
		"[meeting]\nstyle = \"" + strings.Repeat("字", 80) + "\"\n": strings.Repeat("字", meetingStyleMaxRunes),
	} {
		if got := mustParse(t, text).Meeting.Style; got != want {
			t.Errorf("%q: got %q, want %q", text, got, want)
		}
	}
	if !ValidMeetingStyle("") || !ValidMeetingStyle(MeetingStyleDefault) || !ValidMeetingStyle(strings.Repeat("字", 60)) {
		t.Error("valid styles rejected")
	}
	for _, bad := range []string{strings.Repeat("字", 61), "a\nb", `a"b`, "a'b", "a“b"} {
		if ValidMeetingStyle(bad) {
			t.Errorf("bad style accepted: %q", bad)
		}
	}
}
