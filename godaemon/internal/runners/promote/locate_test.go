package promote

import "testing"

func TestCwdKeyReplacesEveryNonAlnum(t *testing.T) {
	if got := CwdKey("/home/u/a_b.c-d/中"); got != "-home-u-a-b-c-d--" {
		t.Fatalf("got %q", got)
	}
}

func TestParseSessionFileRequiresMatchingPidAndIDs(t *testing.T) {
	if _, _, ok := ParseSessionFile([]byte(`{"pid":1,"sessionId":"a-b","cwd":"/x"}`), 2); ok {
		t.Fatal("pid mismatch accepted")
	}
	if _, _, ok := ParseSessionFile([]byte(`{"pid":2,"sessionId":"a/b","cwd":"/x"}`), 2); ok {
		t.Fatal("bad sid accepted")
	}
	if s, c, ok := ParseSessionFile([]byte(`{"pid":2,"sessionId":" ab ","cwd":"/x"}`), 2); !ok || s != "ab" || c != "/x" {
		t.Fatal("valid rejected")
	}
}

func TestPickLiveFailsClosed(t *testing.T) {
	if _, err := PickLive(nil); err == nil {
		t.Fatal("empty accepted")
	}
	if _, err := PickLive([]Located{{SessionID: "a"}, {SessionID: "b"}}); err == nil {
		t.Fatal("ambiguous accepted")
	}
}
