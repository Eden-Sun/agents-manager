package config

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MeetingNameDefault  = "弱雞"
	meetingNameMaxRunes = 20
)

type MeetingCfg struct {
	Name       string   `toml:"name"`
	NameSounds []string `toml:"name_sounds,omitempty"`
	Project    string   `toml:"project,omitempty"`
}

func DefaultMeetingCfg() MeetingCfg { return MeetingCfg{Name: MeetingNameDefault} }

func (m *MeetingCfg) clamp() {
	m.Project = strings.TrimSpace(m.Project)
	if m.Name = plainMeetingName(m.Name); m.Name == "" {
		m.Name = MeetingNameDefault
	}
	if r := []rune(m.Name); len(r) > meetingNameMaxRunes {
		m.Name = strings.TrimSpace(string(r[:meetingNameMaxRunes]))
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
