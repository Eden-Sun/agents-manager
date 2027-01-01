//go:build linux

package main

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall/introline"
)

func TestTheLanguageRuleFollowsItsSwitchAtEveryCall(t *testing.T) {
	l := newCallLab(t)
	m := l.c.meetings
	m.rule.Say = func(context.Context, string, []byte) (string, error) { return "", context.Canceled }
	if m.language() != nil {
		t.Fatal("a sound that was never made")
	}
	sound := make([]byte, 2*voicecall.SampleRate)
	leave(t, m.rule.File(introline.Language), string(sound))
	if n := len(m.language()); n != len(sound)/voicecall.FrameBytes {
		t.Fatal(n)
	}
	for _, on := range []bool{false, true} {
		if err := l.c.hosts.cfg.Update(context.Background(), func(cfg *config.Config) error { cfg.VoiceCall.LanguageRule = on; return nil }); err != nil {
			t.Fatal(err)
		}
		if (l.c.calls.Language() != nil) != on || (m.greeting() != nil) {
			t.Error(on)
		}
	}
}
