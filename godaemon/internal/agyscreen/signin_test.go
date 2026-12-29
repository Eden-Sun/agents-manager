package agyscreen

import "testing"

const agyRule = "────────────────────────────────────────"

const agyLoginSelect = "\n Welcome to the Antigravity CLI. You are currently not signed in.\n\n Select login method:\n > 1. Continue with Google\n2. Use enterprise SSO\n\n↑/↓ navigate · enter Select\n"

func TestSigningInIsTheStartScreenNotALoginOrAComposer(t *testing.T) {
	for _, screen := range []string{
		"Antigravity CLI\n⠋ Signing in...\n",
		"Antigravity CLI\n  Signing in...\n",
		"Antigravity CLI\n\n⠙ Signing in...\n\n" + agyRule + "\n" + agyRule + "\n",
	} {
		if !IsSigningIn(screen) {
			t.Fatalf("expected signing in:\n%s", screen)
		}
		if _, ok := BlockingDialog(screen); ok {
			t.Fatalf("signing in must not read as a blocking dialog:\n%s", screen)
		}
	}
}

func TestSigningInNeedsNoComposerRowAndNoLoginPrompt(t *testing.T) {
	for _, screen := range []string{
		"Antigravity CLI\n⠋ Signing in...\n" + agyRule + "\n>\n" + agyRule + "\n",
		"Antigravity CLI\nhello\n",
		agyLoginSelect,
		agyLoginSelect + "Signing in...\n",
	} {
		if IsSigningIn(screen) {
			t.Fatalf("not signing in:\n%s", screen)
		}
	}
}
