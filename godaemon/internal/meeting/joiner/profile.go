package joiner

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"time"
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
	Share           string `json:"share"`
	Controls        string `json:"controls"`
	Recording       string `json:"recording"`
	Language        string `json:"language"`
	SpeakerTile     string `json:"speakerTile"`
	SpeakerActive   string `json:"speakerActive"`
	SpeakerName     string `json:"speakerName"`
	SpeakerSelf     string `json:"speakerSelf"`
	SpeakerDebounce int64  `json:"speakerDebounce"`
	SpeakerGrace    int64  `json:"speakerGrace"`
	Slides          bool   `json:"slides"`
	SlidesToken     string `json:"slidesToken,omitempty"`
	Silence         int64  `json:"silence"`
	Alone           int64  `json:"alone"`
	InitialWait     int64  `json:"initialWait"`
	StartAt         int64  `json:"startAt,omitempty"`
}

func loadProfile(raw []byte) (pageProfile, error) {
	var p pageProfile
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, fmt.Errorf("meeting page profile: %w", err)
	}
	for _, s := range []string{p.Name, p.Password, p.Consent, p.Join, p.Leave, p.Count, p.Recording, p.Language, p.Share, p.Controls} {
		if s == "" {
			return p, fmt.Errorf("meeting page profile: a text is missing")
		}
	}
	recording, err := regexp.Compile("(?i)" + p.Recording)
	if err != nil {
		return p, fmt.Errorf("meeting page profile: %w", err)
	}
	if recording.MatchString(p.Join) || recording.MatchString(p.Leave) || recording.MatchString(p.Share) {
		return p, fmt.Errorf("meeting page profile: a button to click is a recording control")
	}
	return p, nil
}

func (p pageProfile) script(t timing, startAt time.Time) string {
	if !startAt.IsZero() {
		p.StartAt = startAt.UnixMilli()
	}
	p.Silence, p.Alone, p.InitialWait = t.silence.Milliseconds(), t.alone.Milliseconds(), t.initialWait.Milliseconds()
	p.SpeakerDebounce, p.SpeakerGrace = t.speakerDebounce.Milliseconds(), t.speakerGrace.Milliseconds()
	raw, _ := json.Marshal(p)
	return pageJS + "(" + string(raw) + ")"
}
