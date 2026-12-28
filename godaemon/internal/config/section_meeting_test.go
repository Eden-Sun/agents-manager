package config

import (
	"strings"
	"testing"
)

func TestTheMeetingProjectIsKept(t *testing.T) {
	if got := mustParse(t, "").Meeting.Project; got != "" {
		t.Errorf("default %q", got)
	}
	got := mustParse(t, "[meeting]\nproject = \" p-1 \"\n").Meeting
	if got.Project != "p-1" || got.Name != MeetingNameDefault || len(got.Roles) != 2 || got.Roles[0].Name != MeetingNameDefault || got.Roles[0].Style != MeetingStyleDefault || got.Roles[1].Name != MeetingNameBDefault || got.Roles[1].Style != MeetingStyleBDefault {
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
		got := mustParse(t, text).Meeting
		if got.Name != want || got.Roles[0].Name != want {
			t.Errorf("%q: %+v", text, got)
		}
	}
}

func TestTheMeetingRolesDefaultClampAndDiffer(t *testing.T) {
	got := mustParse(t, "[meeting]\nname = \"小克\"\n").Meeting
	if got.Roles[0].Name != "小克" || got.Roles[0].Style != MeetingStyleDefault || got.Roles[1].Name != MeetingNameBDefault || got.Roles[1].Style != MeetingStyleBDefault {
		t.Errorf("legacy name migration: %+v", got.Roles)
	}
	got = mustParse(t, "[[meeting.roles]]\nid = \"a\"\nname = \" 弱雞 \"\nstyle = \"\"\n[[meeting.roles]]\nid = \"b\"\nname = \"弱雞\"\nstyle = \"a\\nb \\\"c'd\"\n").Meeting
	if got.Roles[0].Style != "" || got.Roles[1].Name == got.Roles[0].Name || got.Roles[1].Style != "ab cd" {
		t.Errorf("roles clamp/dedup: %+v", got.Roles)
	}
	if !ValidMeetingStyle("") || !ValidMeetingStyle(MeetingStyleDefault) || !ValidMeetingStyle(MeetingStyleBDefault) || !ValidMeetingStyle(strings.Repeat("字", 60)) {
		t.Error("valid styles rejected")
	}
	for _, bad := range []string{strings.Repeat("字", 61), "a\nb", `a"b`, "a'b", "a“b"} {
		if ValidMeetingStyle(bad) {
			t.Errorf("bad style accepted: %q", bad)
		}
	}
}
