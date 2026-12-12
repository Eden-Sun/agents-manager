package core

import "testing"

func TestIntentRequesterDropsTheAPIPrefixLikeRust(t *testing.T) {
	const in = "DELETE /api/bots/b1 peer=127.0.0.1:43210 ua=- origin=- referer=- bot=- service=- caller_self_reported=-"
	const want = "DELETE /bots/b1 peer=127.0.0.1:43210 ua=- origin=- referer=- bot=- service=- caller_self_reported=-"
	if got := intentRequester(in); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	if got := intentRequester("-"); got != "-" {
		t.Fatalf("outside a request: %q", got)
	}
}
