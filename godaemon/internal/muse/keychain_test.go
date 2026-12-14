package muse

import "testing"

func TestLockedKeychainIsNotLoggedOut(t *testing.T) {
	locked := "muse usage: not logged in: run `muse login` first\nMuse Code couldn't access your Meta credentials because macOS Keychain is locked or requires approval. Run `security unlock-keychain`, then retry the command. To sign in again instead, run `muse login`.\n"
	if NotLoggedIn(locked) {
		t.Fatal("locked macOS Keychain output must not classify as NotLoggedIn")
	}
	if !NotLoggedIn("muse usage: not logged in: run `muse login` first\n") {
		t.Fatal("plain not logged in output must still classify as NotLoggedIn")
	}
}
