package cclass

import "testing"

func TestParseU32RejectsDoubleSignAndAcceptsSinglePlus(t *testing.T) {
	for in, want := range map[string]bool{"5": true, "+5": true, "++5": false, "-5": false, "+-5": false, "": false, "+": false, "4294967296": false} {
		if _, ok := parseU32(in); ok != want {
			t.Errorf("parseU32(%q)=%v want %v", in, ok, want)
		}
	}
}

func TestShellIdentityHostSlugAndWhitelist(t *testing.T) {
	for in, want := range map[string]bool{"local": true, "m4p": true, "a-b_1": true, "": false, "1abc": false, "Local": false, "aB": false, "a.b": false, "abcdefghijklmnopqrstuvwxyzabcdef": true, "abcdefghijklmnopqrstuvwxyzabcdefg": false} {
		if got := validSlugName(in); got != want {
			t.Errorf("validSlugName(%q)=%v want %v", in, got, want)
		}
	}
	for _, id := range []string{"cc0", "cc6"} {
		if !shellIdentityNames[id] {
			t.Errorf("%s missing", id)
		}
	}
	for _, id := range []string{"cc7", "co0", "cc", ""} {
		if shellIdentityNames[id] {
			t.Errorf("%s accepted", id)
		}
	}
}
