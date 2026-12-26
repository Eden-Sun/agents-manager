package main

import (
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

func TestTheVoiceLoginIsProvenNotAssumed(t *testing.T) {
	voice := tools.ClaudeLogin{LoggedIn: true, Method: "claude.ai", Expires: 100}
	for _, c := range []struct {
		name       string
		voice, bot tools.ClaudeLogin
		ok         bool
	}{
		{"same login", voice, voice, true},
		{"the bot's own login", voice, tools.ClaudeLogin{LoggedIn: true, Method: "claude.ai", Expires: 200}, false},
		{"an API key", voice, tools.ClaudeLogin{LoggedIn: true, Method: "api_key", Expires: 100}, false},
		{"signed out", tools.ClaudeLogin{}, tools.ClaudeLogin{}, false},
		{"no expiry to compare", tools.ClaudeLogin{LoggedIn: true, Method: "claude.ai"}, tools.ClaudeLogin{LoggedIn: true, Method: "claude.ai"}, false},
	} {
		if why := sameVoiceLogin(c.voice, c.bot); (why == "") != c.ok {
			t.Errorf("%s: %q", c.name, why)
		}
	}
	want := map[string]string{"A": "1", "B": "2"}
	if !processHas("X=0\x00A=1\x00B=2\x00", want) || processHas("A=1\x00B=3\x00", want) || processHas("A=1\x00", want) {
		t.Error("the process environment was misread")
	}
}

func TestPhoneRefusalsNameTheExactReason(t *testing.T) {
	late := ports.NewLcConflict("not_idle", map[string]any{"busy": "background_jobs", "background_jobs": uint32(4)})
	if no := phoneRefusal(late); no.Reason != voicecall.RefuseBackgroundJobs || no.Detail != "4" {
		t.Errorf("found just before the stop: %+v", no)
	}
	for busy, want := range map[string][3]string{
		"working":                    {voicecall.RefuseWorking, "", voicecall.WaitWork},
		"turn_in_flight":             {voicecall.RefuseWorking, "", voicecall.WaitWork},
		"background_jobs:3":          {voicecall.RefuseBackgroundJobs, "3", voicecall.WaitWork},
		"blocked":                    {voicecall.RefuseDialog, "", voicecall.WaitPermission},
		"composer_dialog":            {voicecall.RefuseDialog, "", voicecall.WaitPermission},
		"composer_draft":             {voicecall.RefuseDraft, "", voicecall.WaitDraft},
		"not_running":                {voicecall.RefuseNotRunning, "", voicecall.WaitWork},
		"background_jobs_unreadable": {voicecall.RefuseJobsUnreadable, "", voicecall.WaitWork},
		"composer_unreadable":        {voicecall.EndRefused, "the bot's state could not be confirmed: composer_unreadable", voicecall.WaitWork},
	} {
		err := ports.NewLcConflict("not_idle", map[string]any{"busy": busy})
		if no := phoneRefusal(err); no.Reason != want[0] || no.Detail != want[1] || phoneWaiting(err) != want[2] {
			t.Errorf("%s: %+v %s", busy, no, phoneWaiting(err))
		}
	}
	if no := phoneRefusal(errors.New("herdr is gone")); no.Reason != voicecall.EndRefused || no.Detail != "herdr is gone" || phoneWaiting(errors.New("x")) != "" || phoneWaiting(nil) != "" {
		t.Errorf("%+v", no)
	}
	if no := phoneRefusal(ports.NewLcConflict("cannot_resume", nil)); no.Reason != voicecall.RefuseNoConversation {
		t.Errorf("%+v", no)
	}
}
