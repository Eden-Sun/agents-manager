package config

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MeetingNameDefault   = "弱雞"
	meetingNameMaxRunes  = 20
	MeetingStyleDefault  = "請用柔和的女聲，用台灣的說法"
	meetingStyleMaxRunes = 60
)

type MeetingCfg struct {
	Name       string   `toml:"name"`
	NameSounds []string `toml:"name_sounds,omitempty"`
	Project    string   `toml:"project,omitempty"`
	Style      string   `toml:"style"`
}

func DefaultMeetingCfg() MeetingCfg {
	return MeetingCfg{Name: MeetingNameDefault, Style: MeetingStyleDefault}
}

func (m *MeetingCfg) clamp() {
	m.Project = strings.TrimSpace(m.Project)
	if m.Name = plainMeetingName(m.Name); m.Name == "" {
		m.Name = MeetingNameDefault
	}
	if r := []rune(m.Name); len(r) > meetingNameMaxRunes {
		m.Name = strings.TrimSpace(string(r[:meetingNameMaxRunes]))
	}
	m.Style = plainMeetingStyle(m.Style)
	if r := []rune(m.Style); len(r) > meetingStyleMaxRunes {
		m.Style = strings.TrimSpace(string(r[:meetingStyleMaxRunes]))
	}
}

func plainMeetingName(text string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune("@\"“”", r) {
			return -1
		}
		return r
	}, text))
}

func ValidMeetingName(name string) bool {
	n := utf8.RuneCountInString(name)
	return n > 0 && n <= meetingNameMaxRunes && plainMeetingName(name) == name
}

func plainMeetingStyle(text string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune("\"'“”‘’", r) {
			return -1
		}
		return r
	}, text))
}

func ValidMeetingStyle(style string) bool {
	return utf8.RuneCountInString(style) <= meetingStyleMaxRunes && plainMeetingStyle(style) == style
}
