package config

import (
	"strings"
	"unicode"
)

const (
	MeetingNameDefault  = "弱雞"
	meetingNameMaxRunes = 20
)

type MeetingCfg struct {
	Name string `toml:"name"`
}

func DefaultMeetingCfg() MeetingCfg { return MeetingCfg{Name: MeetingNameDefault} }

func MeetingName(text string) string {
	name := strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune("@\"“”", r) {
			return -1
		}
		return r
	}, text))
	if name == "" {
		return MeetingNameDefault
	}
	if r := []rune(name); len(r) > meetingNameMaxRunes {
		return strings.TrimSpace(string(r[:meetingNameMaxRunes]))
	}
	return name
}

func (m *MeetingCfg) clamp() { m.Name = MeetingName(m.Name) }
