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
	Name       string   `toml:"name"`
	NameSounds []string `toml:"name_sounds,omitempty"`
}

func DefaultMeetingCfg() MeetingCfg { return MeetingCfg{Name: MeetingNameDefault} }

func (m *MeetingCfg) clamp() {
	name := strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune("@\"“”", r) {
			return -1
		}
		return r
	}, m.Name))
	if name == "" {
		name = MeetingNameDefault
	}
	if r := []rune(name); len(r) > meetingNameMaxRunes {
		name = strings.TrimSpace(string(r[:meetingNameMaxRunes]))
	}
	m.Name = name
}
