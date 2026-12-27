package agyscreen

import (
	"strings"
	"testing"
)

func TestResumeOverApproval(t *testing.T) {
	const approval = "Run this command?\n> 1. Yes, run command"
	for _, search := range []string{"│ Type to search conversations... │", "abc  (type title:<query> to filter by title)", "No conversations matched."} {
		panel := approval + "\n" + search + strings.Repeat("\nEarlier session", 30)
		if d, ok := BlockingDialog(panel); !ok || d != Resume || d.Reason() != "dialog_open" {
			t.Fatal(d, ok)
		}
		if _, ok := BlockingDialog(panel + "\n> "); ok {
			t.Fatal("stale resume")
		}
	}
	if d, ok := BlockingDialog(approval); !ok || d != Permission {
		t.Fatal(d, ok)
	}
}
