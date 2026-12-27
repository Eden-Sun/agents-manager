//go:build linux

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/meetingapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/meeting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/meeting/joiner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/meetingguest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

func leave(t *testing.T, path string, v any) string {
	t.Helper()
	raw, ok := v.(string)
	if !ok {
		out, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		raw = string(out)
	}
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(raw), 0o600)); err != nil {
		t.Fatal(err)
	}
	return path
}

func gone(path string) bool {
	_, err := os.Lstat(path)
	return errors.Is(err, os.ErrNotExist)
}

func TestADaemonThatDiedInAMeetingCleansUpAndOffersMeetingsAgain(t *testing.T) {
	l := newCallLab(t)
	t.Cleanup(func() { meetingapi.Configure(nil) })
	host, dir := l.lab.HostCfg().Name, l.c.meetings.dir
	id := meetingguest.IDPrefix + "GONE"
	guestDir, callDir := l.file(".config/agents-manager/meeting-guest/g.AAAAAAAA"), l.file(".config/agents-manager/voice-call/call.AAAAAAAA")
	leave(t, filepath.Join(guestDir, "mcp.json"), "{}")
	leave(t, filepath.Join(callDir, "x"), "")
	l.put("helper", "#!/bin/sh\necho \"$1\" >> '"+l.file("restored")+"'\n")
	leave(t, filepath.Join(dir, meetingHostFile), host)
	left := []string{
		leave(t, filepath.Join(dir, "meeting.active"), db.NewULID()+"\n"+host),
		leave(t, filepath.Join(l.mac.Dir, "meeting-guest.json"), map[string]any{"host": host, "dir": guestDir}),
		leave(t, filepath.Join(l.mac.Dir, "mac-call.json"), map[string]any{
			"owner": voicecall.Owner{BotID: id, RunID: "r"}, "host": host, "helper": l.file("helper"), "dir": callDir,
		}),
		guestDir, callDir,
	}
	began := time.Now()
	l.begin()
	waitCond(t, 40*time.Second, "everything of the meeting is gone", func() bool {
		for _, path := range left {
			if !gone(path) {
				return false
			}
		}
		return true
	})
	t.Logf("clean after %v", time.Since(began))
	if raw, err := os.ReadFile(l.file("restored")); err != nil || string(raw) != "restore\n" {
		t.Errorf("input restored: %q %v", raw, err)
	}
	waitCond(t, 10*time.Second, "a meeting is possible", func() bool {
		slot, ok := l.c.calls.ReserveMeeting()
		if ok {
			slot.Release()
		}
		return ok
	})
	if w := doOutboxReq(l.http, http.MethodGet, "/api/meeting", callLabToken); w.Code != http.StatusOK {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
}

func TestMeetingsAppearWithTheFirstMacAndKnowTheirBot(t *testing.T) {
	l := newCallLab(t)
	t.Cleanup(func() { meetingapi.Configure(nil) })
	l.begin()
	waitCond(t, 30*time.Second, "the meeting service", func() bool { return l.c.meetings.current() != nil })
	ctx := context.Background()
	l3Exec(t, l.c, "UPDATE runs SET native_session_id='native-1', runtime_model='m-1' WHERE bot_id='"+l.bot+"'")
	from, err := l.c.meetings.source(ctx, l.bot)
	if err != nil || from != (meetingguest.Source{Host: l.lab.HostCfg().Name, Folder: l.file("work"), Session: "native-1", Model: "m-1"}) {
		t.Errorf("%+v %v", from, err)
	}
	if _, err := l.c.meetings.source(ctx, "nobody"); err == nil {
		t.Error("an unknown bot has a source")
	}
	if name, _ := l.c.meetings.name(); name != "弱雞" {
		t.Error(name)
	}
	if _, busy := l.c.activeTalk(); busy {
		t.Error("busy without a meeting")
	}
	choose := func(project string) {
		t.Helper()
		if err := l.c.hosts.cfg.Update(ctx, func(cfg *config.Config) error { cfg.Meeting.Project = project; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	l3Exec(t, l.c, "UPDATE bots SET is_primary=1 WHERE id='"+l.bot+"'")
	brief := "/api/bots/" + l.bot + "/meeting/briefing"
	for _, project := range []string{"", "gone"} {
		choose(project)
		if w := doOutboxReq(l.http, http.MethodPost, brief, callLabToken); w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "meeting_other_bot") {
			t.Errorf("project %q: %d %s", project, w.Code, w.Body.String())
		}
	}
	choose("p-call")
	if !l.c.meetings.entry(ctx, l.bot) || l.c.meetings.entry(ctx, "nobody") {
		t.Error("the chosen project does not take effect at once")
	}
}

type endedPage struct {
	meeting.Joiner
	over chan error
}

func (e endedPage) Done() <-chan error { return e.over }

func TestTheReasonOfThePageReachesTheService(t *testing.T) {
	over := make(chan error, 1)
	over <- &joiner.Error{Code: joiner.CodeOthers, Message: "x"}
	var coded interface{ Problem() (string, string) }
	if err := <-(loggedJoiner{endedPage{over: over}}).Done(); !errors.As(err, &coded) {
		t.Fatal(err)
	} else if code, _ := coded.Problem(); code != joiner.CodeOthers {
		t.Error(code)
	}
}
