//go:build linux

package main

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/meetingguest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

func TestAMeetingGuestOnARealMac(t *testing.T) {
	target, parent := os.Getenv("AGM_CALL_MAC_SSH"), os.Getenv("AGM_GUEST_MAC_PARENT")
	if target == "" || parent == "" {
		t.Skip("set AGM_CALL_MAC_SSH and AGM_GUEST_MAC_PARENT to run against a real Mac")
	}
	l := newLiveMacCore(t, target, os.Getenv("AGM_CALL_MAC_SESSION"), os.Getenv("AGM_CALL_MAC_PATH"))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	before := l.state(ctx)
	l.say("before:\n%s", before)
	if !strings.Contains(before, "helpers: 0") || l.helpersOpen(ctx) != 0 {
		t.Fatal("a call is running on the Mac, or one was not cleaned up: nothing is touched")
	}
	l.macs.learn(ctx)
	guests := l.c.guests
	from := meetingguest.Source{Host: liveMacHost, Folder: os.Getenv("AGM_GUEST_MAC_FOLDER"), Session: parent, Model: meetingguest.DefaultModel}
	began := time.Now()
	notes, err := guests.Briefing(ctx, from)
	if err != nil {
		t.Fatal(err)
	}
	l.say("briefing after %d ms:\n%s", time.Since(began).Milliseconds(), notes)
	began = time.Now()
	g, err := guests.Start(ctx, meetingguest.Params{Host: liveMacHost, Briefing: notes})
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	l.say("guest ready after %d ms", time.Since(began).Milliseconds())
	pid, err := guests.Host.Claude(ctx, liveMacHost, g.Pane())
	if err != nil || pid == 0 {
		t.Fatal(pid, err)
	}
	if script := os.Getenv("AGM_GUEST_MAC_LOOK"); script != "" {
		_, out, err := l.macs.Exec(ctx, liveMacHost, script, nil)
		l.say("on the Mac (%v): %s", err, strings.TrimSpace(out))
	}
	var mu sync.Mutex
	var said []meetingguest.Caption
	reading, stopReading := context.WithCancel(ctx)
	read := make(chan struct{})
	go func() {
		defer close(read)
		g.Captions(reading, func(c meetingguest.Caption) {
			mu.Lock()
			said = append(said, c)
			mu.Unlock()
			l.say("caption %d %s: %s", c.Seq, c.Who, c.Text)
		})
	}()
	defer func() { stopReading(); <-read }()

	call, link, no := l.c.calls.Start(ctx, g.ID())
	if no != nil {
		t.Fatal(no.Reason)
	}
	speech := liveSpeech(t)
	up, stop := make(chan struct{}), make(chan struct{})
	defer close(stop)
	go func() {
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		silence, next := make([]byte, voicecall.FrameBytes), 0
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
			}
			frame := silence
			select {
			case <-up:
				if next < len(speech) {
					frame = speech[next]
					next++
				}
			default:
			}
			call.Mic(link, frame, time.Now())
		}
	}()
	hangup := time.After(100 * time.Second)
	for open := true; open; {
		select {
		case e := <-link.Events:
			l.say("%+v", e)
			if v, ok := e.(voicecall.View); ok && v.State == voicecall.StateListening {
				select {
				case <-up:
				default:
					close(up)
					hangup = time.After(time.Duration(len(speech))*20*time.Millisecond + 6*time.Second)
				}
			}
		case <-hangup:
			l.c.calls.HangUp(g.ID())
		case <-link.Closed:
			open = false
		}
	}
	l.say("ended: %+v", link.Final())
	if link.Final().Reason != voicecall.EndHangup {
		t.Error("the call did not run until the hang-up")
	}
	began = time.Now()
	wishes, err := g.Wishes(ctx)
	l.say("wishes after %d ms: %q %v", time.Since(began).Milliseconds(), wishes, err)
	if err != nil {
		t.Error(err)
	}
	if script := os.Getenv("AGM_GUEST_MAC_LOOK"); script != "" {
		_, out, err := l.macs.Exec(ctx, liveMacHost, strings.ReplaceAll(script, "@SESSION@", g.RunID()), nil)
		l.say("on the Mac (%v): %s", err, strings.TrimSpace(out))
	}
	l.say("closed clean: %v", g.Close())
	mu.Lock()
	defer mu.Unlock()
	if len(speech) > 0 && len(said) < 2 {
		t.Errorf("captions: %+v", said)
	}
	waitCond(t, 30*time.Second, "the Mac's helper is settled", func() bool { l.mac.Recover(ctx); return l.state(ctx) == before })
	for _, w := range l.workspaces(ctx) {
		if w.Label == meetingguest.Label || w.Label == callMacLabel {
			t.Errorf("workspace %s is still open", w.Label)
		}
	}
	l.say("the Mac is as before")
}
