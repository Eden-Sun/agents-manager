package config

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MeetingRoleA         = "a"
	MeetingRoleB         = "b"
	MeetingNameDefault   = "弱雞"
	MeetingNameBDefault  = "若姬"
	meetingNameMaxRunes  = 20
	MeetingStyleDefault  = "請用台灣的說法"
	MeetingStyleBDefault = "請用柔和的女聲，用台灣的說法"
	meetingStyleMaxRunes = 60

	MeetingLeadMinutesDefault = 5
	MeetingLeadMinutesMin     = 1
	MeetingLeadMinutesMax     = 15
)

type MeetingRoleCfg struct {
	ID    string `toml:"id" json:"id"`
	Name  string `toml:"name" json:"name"`
	Style string `toml:"style" json:"style"`
}

type MeetingCfg struct {
	Name         string           `toml:"name,omitempty"`
	NameSounds   []string         `toml:"name_sounds,omitempty"`
	Project      string           `toml:"project,omitempty"`
	Slides       *bool            `toml:"slides,omitempty"`
	LeadMinutes  int              `toml:"lead_minutes,omitempty"`
	AutoJoinNew  bool             `toml:"auto_join_new,omitempty"`
	OutputGainDB int              `toml:"output_gain_db,omitempty"`
	Roles        []MeetingRoleCfg `toml:"roles,omitempty"`
}

func ValidMeetingGainDB(db int) bool {
	return db == 0 || db == 3 || db == 6
}

func DefaultMeetingRoles() []MeetingRoleCfg {
	return []MeetingRoleCfg{
		{ID: MeetingRoleA, Name: MeetingNameDefault, Style: MeetingStyleDefault},
		{ID: MeetingRoleB, Name: MeetingNameBDefault, Style: MeetingStyleBDefault},
	}
}

func DefaultMeetingCfg() MeetingCfg {
	return MeetingCfg{Name: MeetingNameDefault, Roles: DefaultMeetingRoles(), LeadMinutes: MeetingLeadMinutesDefault}
}

func ValidMeetingLeadMinutes(n int) bool {
	return n >= MeetingLeadMinutesMin && n <= MeetingLeadMinutesMax
}

func ValidMeetingRoleID(id string) bool {
	return id == MeetingRoleA || id == MeetingRoleB
}

func (m MeetingCfg) Role(id string) (MeetingRoleCfg, bool) {
	for _, r := range m.Roles {
		if r.ID == id {
			return r, true
		}
	}
	return MeetingRoleCfg{}, false
}

func (m *MeetingCfg) clamp() {
	m.Project = strings.TrimSpace(m.Project)
	if !ValidMeetingGainDB(m.OutputGainDB) {
		m.OutputGainDB = 0
	}
	if m.LeadMinutes == 0 {
		m.LeadMinutes = MeetingLeadMinutesDefault
	}
	m.LeadMinutes = min(max(m.LeadMinutes, MeetingLeadMinutesMin), MeetingLeadMinutesMax)
	a := MeetingRoleCfg{ID: MeetingRoleA, Name: MeetingNameDefault, Style: MeetingStyleDefault}
	b := MeetingRoleCfg{ID: MeetingRoleB, Name: MeetingNameBDefault, Style: MeetingStyleBDefault}
	if len(m.Roles) == 0 {
		if n := clampMeetingName(m.Name); n != "" {
			a.Name = n
		}
	} else {
		for _, r := range m.Roles {
			switch r.ID {
			case MeetingRoleA:
				if n := clampMeetingName(r.Name); n != "" {
					a.Name = n
				}
				a.Style = clampMeetingStyle(r.Style)
			case MeetingRoleB:
				if n := clampMeetingName(r.Name); n != "" {
					b.Name = n
				}
				b.Style = clampMeetingStyle(r.Style)
			}
		}
	}
	if a.Name == b.Name {
		if a.Name == MeetingNameBDefault {
			b.Name = MeetingNameDefault
		} else {
			b.Name = MeetingNameBDefault
		}
	}
	m.Roles = []MeetingRoleCfg{a, b}
	m.Name = a.Name
}

func clampMeetingName(text string) string {
	s := plainMeetingName(text)
	if r := []rune(s); len(r) > meetingNameMaxRunes {
		s = strings.TrimSpace(string(r[:meetingNameMaxRunes]))
	}
	return s
}

func clampMeetingStyle(text string) string {
	s := plainMeetingStyle(text)
	if r := []rune(s); len(r) > meetingStyleMaxRunes {
		s = strings.TrimSpace(string(r[:meetingStyleMaxRunes]))
	}
	return s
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
