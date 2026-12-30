package joiner

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
)

//go:embed profile.json
var profileJSON []byte

//go:embed page.js
var pageJS string

type pageProfile struct {
	Name            string `json:"name"`
	Password        string `json:"password"`
	Consent         string `json:"consent"`
	Join            string `json:"join"`
	Leave           string `json:"leave"`
	Count           string `json:"count"`
	Recording       string `json:"recording"`
	Language        string `json:"language"`
	SpeakerTile     string `json:"speakerTile"`
	SpeakerActive   string `json:"speakerActive"`
	SpeakerName     string `json:"speakerName"`
	SpeakerSelf     string `json:"speakerSelf"`
	SpeakerDebounce int64  `json:"speakerDebounce"`
	SpeakerGrace    int64  `json:"speakerGrace"`
	Share           string `json:"share"`
	SlideTrial      bool   `json:"slideTrial"`
	SlideToken      string `json:"slideToken,omitempty"`
	Silence         int64  `json:"silence"`
	Alone           int64  `json:"alone"`
	InitialWait     int64  `json:"initialWait"`
}

func loadProfile(raw []byte) (pageProfile, error) {
	var p pageProfile
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, fmt.Errorf("meeting page profile: %w", err)
	}
	for _, s := range []string{p.Name, p.Password, p.Consent, p.Join, p.Leave, p.Count, p.Recording, p.Language} {
		if s == "" {
			return p, fmt.Errorf("meeting page profile: a text is missing")
		}
	}
	recording, err := regexp.Compile("(?i)" + p.Recording)
	if err != nil {
		return p, fmt.Errorf("meeting page profile: %w", err)
	}
	if p.Share != "" && recording.MatchString(p.Share) {
		return p, fmt.Errorf("meeting page profile: the share button text is a recording control")
	}
	if recording.MatchString(p.Join) || recording.MatchString(p.Leave) {
		return p, fmt.Errorf("meeting page profile: a button to click is a recording control")
	}
	return p, nil
}

func (p pageProfile) script(t timing) string {
	p.Silence, p.Alone, p.InitialWait = t.silence.Milliseconds(), t.alone.Milliseconds(), t.initialWait.Milliseconds()
	p.SpeakerDebounce, p.SpeakerGrace = t.speakerDebounce.Milliseconds(), t.speakerGrace.Milliseconds()
	raw, _ := json.Marshal(p)
	return pageJS + "(" + string(raw) + ")"
}
