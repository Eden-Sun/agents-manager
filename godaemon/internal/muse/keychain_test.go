package muse

import "testing"

func TestLockedKeychainIsNotLoggedOut(t *testing.T) {
	locked := "muse usage: not logged in: run `muse login` first\nMuse Code couldn't access your Meta credentials because macOS Keychain is locked or requires approval. Run `security unlock-keychain`, then retry the command. To sign in again instead, run `muse login`.\n"
	if !NotLoggedIn(locked) {
		t.Fatal("a definitive not-logged-in line must classify as NotLoggedIn even when the keychain is locked")
	}
	keychainOnly := "Muse Code couldn't access your Meta credentials because macOS Keychain is locked or requires approval. Run `security unlock-keychain`, then retry the command.\n"
	if NotLoggedIn(keychainOnly) {
		t.Fatal("keychain-locked output without a not-logged-in line must not classify as NotLoggedIn")
	}
	if !NotLoggedIn("muse usage: not logged in: run `muse login` first\n") {
		t.Fatal("plain not logged in output must still classify as NotLoggedIn")
	}
}
