package screen

import "testing"

const osc = "\x1b]7501;"

func TestLatestOSC7501States(t *testing.T) {
	cases := []struct {
		name  string
		text  string
		state string
		ok    bool
	}{
		{"working bel", osc + "state=working:app=claude-code\a", "working", true},
		{"idle st", osc + "state=idle:app=claude-code\x1b\\", "idle", true},
		{"done", osc + "state=done:app=claude-code\a", "done", true},
		{"blocked", osc + "state=blocked:app=claude-code:kind=permission\a", "blocked", true},
		{"clear no app", osc + "state=clear\a", "clear", true},
		{"probe only", osc + "?\a", "", false},
		{"unknown state", osc + "state=paused:app=claude-code\a", "", false},
		{"other app", osc + "state=working:app=other\a", "", false},
		{"no terminator", osc + "state=working:app=claude-code", "", false},
		{"plain text", "hello › prompt", "", false},
		{"other osc", "\x1b]0;title\a text", "", false},
	}
	for _, c := range cases {
		st, ok := LatestOSC7501(c.text)
		if ok != c.ok || (ok && st.State != c.state) {
			t.Errorf("%s: got (%q,%v), want (%q,%v)", c.name, st.State, ok, c.state, c.ok)
		}
	}
}

func TestLatestOSC7501LastWinsAndUnknownIgnored(t *testing.T) {
	text := osc + "state=working:app=claude-code\a" +
		osc + "state=done:app=claude-code\a" +
		osc + "state=paused:app=claude-code\a"
	st, ok := LatestOSC7501(text)
	if !ok || st.State != "done" {
		t.Fatalf("got (%q,%v), want (done,true)", st.State, ok)
	}
}

func TestOSC7501Fields(t *testing.T) {
	text := osc + "state=blocked:app=claude-code:id=s1:kind=permission:progress=42:title=Trust:msg=dHJ1c3QgdGhpcyBmb2xkZXI=\a"
	st, ok := LatestOSC7501(text)
	if !ok {
		t.Fatal("not found")
	}
	if st.Kind != "permission" || st.ID != "s1" || st.Title != "Trust" {
		t.Fatalf("fields: %+v", st)
	}
	if !st.HasProgress || st.Progress != 42 {
		t.Fatalf("progress: %+v", st)
	}
	if st.Msg != "trust this folder" {
		t.Fatalf("msg decoded: %q", st.Msg)
	}
}

func TestOSC7501BusyAndAwaits(t *testing.T) {
	busy := map[string]bool{"working": true, "blocked": true, "idle": false, "done": false, "clear": false}
	for state, want := range busy {
		text := osc + "state=" + state + ":app=claude-code\a"
		if got, present := OSC7501Busy(text); !present || got != want {
			t.Errorf("busy %s: got (%v,%v), want (%v,true)", state, got, present, want)
		}
	}
	awaits := map[string]bool{"idle": true, "done": true, "working": false, "blocked": false, "clear": false}
	for state, want := range awaits {
		text := osc + "state=" + state + ":app=claude-code\a"
		if got, present := OSC7501AwaitsInput(text); !present || got != want {
			t.Errorf("awaits %s: got (%v,%v), want (%v,true)", state, got, present, want)
		}
	}
	if _, present := OSC7501Busy("no sequences"); present {
		t.Error("absent text must report not present")
	}
}

func TestOSC7501MsgBadBase64KeptRaw(t *testing.T) {
	st, ok := LatestOSC7501(osc + "state=working:app=claude-code:msg=not!base64\a")
	if !ok || st.Msg != "not!base64" {
		t.Fatalf("got %+v ok=%v", st, ok)
	}
}
