//go:build linux

package main

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/meetingapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/meeting"
)

func TestAMeetingNoticeIsFollowedThroughTheRealQueue(t *testing.T) {
	l := newCallLab(t)
	t.Cleanup(func() { meetingapi.Configure(nil) })
	l.begin()
	n, ctx := meetingNotices{l.c.meetings}, context.Background()
	state := func(crid string) meeting.NoticeState {
		t.Helper()
		st, err := n.State(ctx, l.bot, crid)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	if n.Answering(ctx, l.bot, "x") || !n.Running(ctx, l.bot) || n.Running(ctx, "nobody") {
		t.Fatal("a running bot without a notice turn")
	}
	if state("meeting-rules-start:x") != meeting.NoticeAbsent || n.Gone(ctx, l.bot) || !n.Gone(ctx, "nobody") {
		t.Fatal("before anything is sent")
	}
	if err := n.Send(ctx, l.bot, "[Meeting notice] x", "meeting-rules-start:x"); err != nil {
		t.Fatal(err)
	}
	got := state("meeting-rules-start:x")
	t.Log("after sending:", got)
	if n.Answering(ctx, l.bot, "x") {
		t.Log("the notice turn is in flight")
	}
	switch got {
	case meeting.NoticeWaiting:
		if err := n.Withdraw(ctx, l.bot, "meeting-rules-start:x"); err != nil {
			t.Fatal(err)
		}
		if st := state("meeting-rules-start:x"); st != meeting.NoticeLost {
			t.Fatal("a withdrawn notice is", st)
		}
	case meeting.NoticeArrived:
		if err := n.Withdraw(ctx, l.bot, "meeting-rules-start:x"); err == nil {
			t.Fatal("withdrew a delivered notice")
		}
	case meeting.NoticeAbsent, meeting.NoticeLost:
		t.Fatal(got)
	}
	if err := n.Send(ctx, l.bot, "[Meeting notice] y", "meeting-rules-end:x"); err != nil {
		t.Log("second send:", err)
		return
	}
	if st := state("meeting-rules-end:x"); st == meeting.NoticeWaiting {
		if err := n.Withdraw(ctx, l.bot, "meeting-rules-end:x"); err != nil {
			t.Fatal(err)
		}
		if st := state("meeting-rules-end:x"); st != meeting.NoticeLost {
			t.Fatal("a withdrawn notice is", st)
		}
	}
}
