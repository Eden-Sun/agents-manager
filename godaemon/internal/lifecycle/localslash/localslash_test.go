package localslash

import (
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
)

func TestClaudeRecognisesOnlyLocalCommandsThatNeverReply(t *testing.T) {
	for _, tc := range []struct {
		kind, text, want string
	}{
		{"claude", "/remote-control", "/remote-control"},
		{"claude", "  /remote-control my-phone ", "/remote-control"},
		{"claude", "/usage", "/usage"},
		{"muse-claude", "/remote-control", "/remote-control"},
		{"muse-claude", "/usage", "/usage"},
		{"muse-claude", "  /remote-control my-phone ", "/remote-control"},
		{"muse", "/usage", ""},
		{"codex", "/remote-control", ""},
		{"claude", "/compact", ""},
		{"claude", "/clear", ""},
		{"claude", "/model opus", ""},
		{"claude", "/review", ""},
		{"claude", "/init", ""},
		{"claude", "/remote-control\nthen reply", ""},
		{"claude", "please /usage", ""},
		{"claude", "/", ""},
		{"claude", "/REMOTE-CONTROL", ""},
	} {
		got, ok := Claude(tc.kind, tc.text)
		if got != tc.want || ok != (tc.want != "") {
			t.Fatalf("Claude(%q, %q) = %q,%v want %q", tc.kind, tc.text, got, ok, tc.want)
		}
	}
}

func TestRanNeedsAnEmptiedComposer(t *testing.T) {
	for _, tc := range []struct {
		d    delivery.Delivered
		err  error
		want bool
	}{
		{delivery.Delivered{Kind: delivery.Submitted}, nil, true},
		{delivery.Delivered{Kind: delivery.Unverified}, nil, true},
		{delivery.Delivered{Kind: delivery.Handed}, nil, true},
		{delivery.Delivered{Kind: delivery.Unproven, Reason: "not_proven_submitted"}, nil, true},
		{delivery.Delivered{Kind: delivery.Unproven, Reason: "still_in_box"}, nil, false},
		{delivery.Delivered{Kind: delivery.Unproven, Reason: "composer_unreadable"}, nil, false},
		{delivery.Delivered{}, errors.New("herdr timeout"), false},
	} {
		if got := Ran(tc.d, tc.err); got != tc.want {
			t.Fatalf("Ran(%+v, %v) = %v want %v", tc.d, tc.err, got, tc.want)
		}
	}
}
