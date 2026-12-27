package joiner

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAToneTravelsInEachDirectionAndOnlyThroughAnOpenGate(t *testing.T) {
	r := newRoom(t)
	s := joined(t, r, newJoiner(t))
	v := talk(t, s)
	v.freq.Store(660)
	r.say(440)
	if st := s.State(); uncounted(st) != (State{Participants: 2}) {
		t.Fatalf("on entry: %+v", st)
	}
	time.Sleep(time.Second)
	if f := v.frames(); len(f) < 40 || len(f) > 60 || !silent(f) {
		t.Fatalf("%d frames in 1 s through the closed listen gate, silent: %v", len(f), silent(f))
	}
	if l := r.heardByOther(660, 500); l > 0.001 {
		t.Fatalf("the participant heard %f through the closed speak gate", l)
	}

	gates(t, s, true, false)
	v.forget()
	time.Sleep(1200 * time.Millisecond)
	f := v.frames()
	if n := len(f); n < 50 || n > 65 {
		t.Fatalf("%d frames in 1.2 s, want about 60", n)
	}
	if l := level(f[len(f)-25:], 440); l < 0.2 {
		t.Fatalf("440 Hz at the daemon: %f", l)
	}
	if l := r.heardByOther(660, 500); l > 0.001 {
		t.Fatalf("listen alone let speech out: %f", l)
	}

	gates(t, s, false, true)
	time.Sleep(1200 * time.Millisecond)
	v.forget()
	if l := r.heardByOther(660, 500); l < 0.2 {
		t.Fatalf("660 Hz at the participant: %f", l)
	}
	time.Sleep(300 * time.Millisecond)
	if !silent(v.frames()) {
		t.Fatal("speak alone let sound in")
	}

	s.Leave()
	ended(t, s, time.Second, CodeLeft)
	if r.leftAt().IsZero() {
		t.Error("the leave button was not pressed")
	}
	if in := r.entered[0]; in["name"] != testName+mark || in["password"] != testPassword || in["consent"] != true {
		t.Errorf("form: %v", in)
	}
}

func TestMutedAudioIsNeverPlayedLater(t *testing.T) {
	r := newRoom(t)
	s := joined(t, r, newJoiner(t))
	v := talk(t, s)
	r.say(440)
	v.freq.Store(660)
	gates(t, s, true, true)
	time.Sleep(time.Second)
	gates(t, s, false, false)
	time.Sleep(time.Second)
	if l := r.heardByOther(660, 300); l > 0.001 {
		t.Fatalf("still heard after closing: %f", l)
	}
	r.say(1000)
	v.freq.Store(1500)
	time.Sleep(500 * time.Millisecond)
	gates(t, s, true, true)
	v.forget()
	time.Sleep(time.Second)
	f := v.frames()
	if len(f) < 40 {
		t.Fatalf("%d frames after reopening", len(f))
	}
	if old, now := level(f[:10], 440), level(f[:10], 1000); old > 0.02 || now < 0.1 {
		t.Fatalf("first 200 ms after reopening: old tone %f, new tone %f", old, now)
	}
	if old, now := r.heardByOther(660, 1500), r.heardByOther(1500, 300); old > 0.02 || now < 0.2 {
		t.Fatalf("at the participant: old tone %f, new tone %f", old, now)
	}
}

func TestAWrongNumberOfParticipantsClosesTheGatesAndLeaves(t *testing.T) {
	for _, c := range []struct {
		name, reason string
		message      map[string]any
		shut         time.Duration
	}{
		{"third participant", CodeOthers, map[string]any{"people": 3}, time.Second},
		{"nobody counted", CodeAlone, map[string]any{"people": 0}, time.Second},
		{"count gone", CodeCountUnread, map[string]any{"people": -1}, time.Second},
		{"page hangs", CodeCountUnread, map[string]any{"hang": 20000}, 2500 * time.Millisecond},
	} {
		t.Run(c.name, func(t *testing.T) {
			bothStarts(t, func(t *testing.T, j *Joiner) {
				r := newRoom(t)
				s := joined(t, r, j)
				gates(t, s, true, true)
				r.send("meet", c.message)
				t.Log("gates closed after", shutWithin(t, s, c.shut))
				if err := s.SetGates(context.Background(), true, false, s.State().Closings); !errors.Is(err, ErrNotReady) && !errors.Is(err, ErrEnded) {
					t.Errorf("a gate opened again: %v", err)
				}
				ended(t, s, 15*time.Second, c.reason)
				if c.name != "page hangs" && r.leftAt().IsZero() {
					t.Error("the leave button was not pressed")
				}
			})
		})
	}
}

func TestAShortWrongCountKeepsTheMeetingWithClosedGates(t *testing.T) {
	r := newRoom(t)
	s := joined(t, r, newJoiner(t))
	gates(t, s, true, true)
	r.send("meet", map[string]any{"people": 3})
	shutWithin(t, s, time.Second)
	r.send("meet", map[string]any{"people": 2})
	time.Sleep(3 * time.Second)
	if st := s.State(); uncounted(st) != (State{Participants: 2}) || s.Reason() != "" {
		t.Fatalf("%+v %q", st, s.Reason())
	}
	gates(t, s, true, false)
}

func TestAReloadEndsTheSession(t *testing.T) {
	r := newRoom(t)
	s := joined(t, r, newJoiner(t))
	gates(t, s, true, true)
	r.send("meet", map[string]any{"reload": true})
	shutWithin(t, s, 2*time.Second)
	ended(t, s, 10*time.Second, CodeReloaded)
}

func TestALostParticipantClosesTheGatesEvenWhileTheCountStaysTwo(t *testing.T) {
	bothStarts(t, checkLostConnection)
}

func checkLostConnection(t *testing.T, j *Joiner) {
	r := newRoom(t)
	j.timing.relink = 3 * time.Second
	s := joined(t, r, j)
	gates(t, s, true, true)
	r.other.close()
	t.Log("gates closed after", shutWithin(t, s, 15*time.Second))
	ended(t, s, 10*time.Second, CodeConnectionLost)
}

func TestAKilledBrowserEndsTheSession(t *testing.T) {
	r := newRoom(t)
	s := joined(t, r, newJoiner(t))
	gates(t, s, true, true)
	_, pid := record(t, s.j.cfg.Dir)
	p, _ := os.FindProcess(pid)
	if err := p.Kill(); err != nil {
		t.Fatal(err)
	}
	shutWithin(t, s, time.Second)
	ended(t, s, 5*time.Second, CodeBrowserGone)
}

func record(t *testing.T, dir string) (profile string, pid int) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, recordName))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(testToken)) || bytes.Contains(raw, []byte(testPassword)) {
		t.Errorf("the record holds the link or password: %s", raw)
	}
	var r browserRecord
	if err := jsonInto(raw, &r); err != nil {
		t.Fatal(err)
	}
	return r.Profile, r.PID
}

func TestTheDaemonDyingMutesAndLeavesAndTheNextOneCleansUp(t *testing.T) {
	daemonGone(t, (*os.Process).Kill)
}

func TestTheDaemonDyingWhileAloneLeavesLikeAnyOtherTime(t *testing.T) {
	daemonGone(t, func(p *os.Process) error {
		time.Sleep(time.Second)
		return p.Kill()
	}, map[string]any{"people": 1})
}

func daemonGone(t *testing.T, stop func(*os.Process) error, before ...map[string]any) {
	r := newRoom(t)
	j := newJoiner(t)
	r.join2(t)
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "JOINER_HELPER_LINK="+r.link(""), "JOINER_HELPER_DIR="+j.cfg.Dir, "JOINER_HELPER_CHROME="+j.cfg.Chrome)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	line := make([]byte, 200)
	n, _ := out.Read(line)
	if got := strings.TrimSpace(string(line[:n])); got != "open" {
		t.Fatalf("helper: %q", got)
	}
	waitFor(t, 5*time.Second, "speech at the participant", func() bool { return r.heardByOther(660, 300) > 0.2 })
	profile, pid := record(t, j.cfg.Dir)
	for _, m := range before {
		r.send("meet", m)
	}
	if err := stop(cmd.Process); err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	waitFor(t, 8*time.Second, "the page leaving by itself", func() bool { return !r.leftAt().IsZero() })
	if d := r.leftAt().Sub(at); d < 4*time.Second || d > 6500*time.Millisecond {
		t.Errorf("left after %v", d)
	} else {
		t.Log("left after", d)
	}
	time.Sleep(700 * time.Millisecond)
	if l := r.heardByOther(660, 300); l > 0.001 {
		t.Errorf("still heard: %f", l)
	}
	if err := j.cleanup(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(profile); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("profile: %v", err)
	}
	if start, command, err := processOf(pid); err != nil || strings.Contains(command, profile) {
		t.Errorf("browser still there: %q %q %v", start, command, err)
	}
	t.Log("last browser process gone after", waitFor(t, 5*time.Second, "no process left", func() bool { return len(processesWith(profile)) == 0 }))
}

func TestJoiningFailsWithAClearReason(t *testing.T) {
	for _, c := range []struct {
		name, mode, password, code, part string
		people                           int
	}{
		{"wrong password", "", "000000", CodeRefused, "password", 2},
		{"missing button", "nojoin", testPassword, CodeFormChanged, "join button", 2},
		{"three already", "", testPassword, CodeOthers, "", 3},
		{"nobody counted", "", testPassword, CodeAlone, "", 0},
		{"no count", "", testPassword, CodeCountUnread, "", -1},
		{"no media", "", testPassword, CodeNoAudio, "", 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRoom(t)
			r.solo, r.people = true, c.people
			j := newJoiner(t)
			j.timing.joined = 5 * time.Second
			_, err := j.open(context.Background(), r.link(c.mode), c.password)
			var e *Error
			if !errors.As(err, &e) || e.Code != c.code || !strings.Contains(e.Message, c.part) {
				t.Fatalf("got %v, want %s with %q", err, c.code, c.part)
			}
			if strings.Contains(err.Error(), c.password) || strings.Contains(err.Error(), testToken) {
				t.Errorf("the error shows the link or password: %v", err)
			}
			if left, _ := os.ReadDir(j.cfg.Dir); len(left) != 0 {
				t.Errorf("left behind: %v", left)
			}
		})
	}
	t.Run("page unreachable", func(t *testing.T) {
		r := newRoom(t)
		link := r.link("")
		r.srv.Close()
		_, err := newJoiner(t).open(context.Background(), link, testPassword)
		var e *Error
		if !errors.As(err, &e) || e.Code != CodePageFailed || strings.Contains(e.Message, testToken) {
			t.Fatal(err)
		}
	})
	for _, after := range []time.Duration{200 * time.Millisecond, 700 * time.Millisecond, 1500 * time.Millisecond} {
		t.Run("cancelled after "+after.String(), func(t *testing.T) {
			r := newRoom(t)
			r.solo = true
			j := newJoiner(t)
			ctx, cancel := context.WithTimeout(context.Background(), after)
			defer cancel()
			_, err := j.open(ctx, r.link(""), testPassword)
			var e *Error
			if !errors.As(err, &e) || e.Code != CodeCancelled {
				t.Fatal(err)
			}
			if left, _ := os.ReadDir(j.cfg.Dir); len(left) != 0 {
				t.Errorf("left behind: %v", left)
			}
		})
	}
}

func TestThePageGetsNothingButTheSyntheticMicrophone(t *testing.T) {
	bothStarts(t, checkBrowserPrivacy)
}

func checkBrowserPrivacy(t *testing.T, j *Joiner) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)
	r := newRoom(t)
	s := joined(t, r, j)
	for _, c := range [][2]string{
		{`navigator.mediaDevices.getUserMedia({video:true}).then(()=>'open',e=>e.name)`, "NotAllowedError"},
		{`navigator.mediaDevices.getUserMedia({audio:true,video:true}).then(()=>'open',e=>e.name)`, "NotAllowedError"},
		{`navigator.mediaDevices.getDisplayMedia({video:true}).then(()=>'open',e=>e.name)`, "NotAllowedError"},
		{`navigator.mediaDevices.enumerateDevices().then(l=>l.filter(d=>d.kind!=='audiooutput').map(d=>d.label).join())`, "Microphone"},
		{`Notification.requestPermission()`, "denied"},
		{`String(window.open('/x'))`, "null"},
		{`navigator.language`, "zh-TW"},
		{`typeof amSend`, "undefined"},
		{`(()=>{const f=document.createElement('iframe');document.body.append(f);window.f=f.contentWindow;return 'made'})()`, "made"},
		{`Promise.all(['camera','microphone'].map(name=>f.navigator.permissions.query({name}).then(p=>p.state))).then(l=>l.join())`, "denied,denied"},
		{`f.navigator.mediaDevices.getUserMedia({audio:true}).then(()=>'open',e=>e.name)`, "NotAllowedError"},
		{`['record','rec1','name','password'].map(w=>__am.press(w)).join()`, "false,false,false,false"},
		{`(()=>{const a=document.createElement('a');a.href='file';a.download='x.bin';document.body.append(a);a.click();return 'asked'})()`, "asked"},
		{`(()=>{const a=document.createElement('a');a.href='other';a.target='_blank';document.body.append(a);a.click();return 'asked'})()`, "asked"},
	} {
		var got string
		if err := s.eval(c[0], &got); err != nil || got != c[1] {
			t.Errorf("%s = %q %v, want %q", c[0], got, err, c[1])
		}
	}
	time.Sleep(time.Second)
	var all struct{ TargetInfos []struct{ Type string } }
	if err := s.page.call(context.Background(), "", "Target.getTargets", nil, &all); err != nil {
		t.Fatal(err)
	}
	pages := 0
	for _, i := range all.TargetInfos {
		if i.Type == "page" {
			pages++
		}
	}
	if pages != 1 {
		t.Errorf("%d pages are open", pages)
	}

	profile, _ := record(t, s.j.cfg.Dir)
	files := 0
	_ = filepath.WalkDir(profile, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		raw, _ := os.ReadFile(p)
		files++
		for _, secret := range []string{testToken, testPassword, "DOWNLOAD-BODY"} {
			if bytes.Contains(raw, []byte(secret)) {
				t.Errorf("%s holds %s", p, secret)
			}
		}
		return nil
	})
	if files < 5 {
		t.Errorf("only %d profile files were searched", files)
	}
	for _, secret := range []string{testToken, testPassword} {
		if p := processesWith(secret); len(p) != 0 {
			t.Errorf("in the arguments of %v", p)
		}
	}
	s.Leave()
	slog.Info("meeting: joined", j.Steps()...)
	if out := logs.String(); !strings.Contains(out, "meeting: joined") || strings.Contains(out, testToken) || strings.Contains(out, testPassword) {
		t.Errorf("log: %s", out)
	}
}

func TestOneMeetingAtATime(t *testing.T) {
	r := newRoom(t)
	j := newJoiner(t)
	s := joined(t, r, j)
	_, err := j.open(context.Background(), r.link(""), testPassword)
	var e *Error
	if !errors.As(err, &e) || e.Code != CodeBusy {
		t.Fatal(err)
	}
	if err := j.cleanup(); err == nil {
		t.Fatal("cleanup during a meeting")
	}
	s.Leave()
	if err := j.cleanup(); err != nil {
		t.Fatal(err)
	}
}

func silent(frames [][]byte) bool {
	for _, f := range frames {
		for _, b := range f {
			if b != 0 {
				return false
			}
		}
	}
	return true
}

func TestThePortReportsEveryChangeAndLeavesByID(t *testing.T) {
	r := newRoom(t)
	j := newJoiner(t)
	ctx := context.Background()
	if err := j.Leave(ctx, "m1"); err != nil {
		t.Fatalf("leave after a restart without a leftover: %v", err)
	}
	r.join2(t)
	if err := j.Join(ctx, "m1", r.link(""), testPassword); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = j.Leave(ctx, "m1") })
	next := func(want State) {
		t.Helper()
		for limit := time.After(2 * time.Second); ; {
			select {
			case got := <-j.Participants():
				if uncounted(got) == want && uncounted(j.State()) == want {
					return
				}
				if want.Participants != 3 || uncounted(got) != (State{Participants: 2}) {
					t.Fatalf("%+v and %+v, want %+v", got, j.State(), want)
				}
			case <-limit:
				t.Fatalf("no change to %+v", want)
			}
		}
	}
	next(State{Participants: 2})
	if err := j.SetGates(ctx, true, true, j.State().Closings); err != nil {
		t.Fatal(err)
	}
	next(State{Participants: 2, Listen: true, Speak: true})
	r.send("meet", map[string]any{"people": 3})
	next(State{Participants: 3})
	r.send("meet", map[string]any{"people": 2})
	next(State{Participants: 2})
	time.Sleep(2500 * time.Millisecond)
	if s := j.State(); uncounted(s) != (State{Participants: 2}) {
		t.Fatalf("after a short miscount: %+v", s)
	}
	if j.Leave(ctx, "m2") == nil {
		t.Fatal("another meeting's id was accepted")
	}
	var e *Error
	over := j.Done()
	if err := j.Leave(ctx, "m1"); err != nil {
		t.Fatal(err)
	}
	if err := <-over; !errors.As(err, &e) || e.Code != CodeLeft {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(j.cfg.Dir); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	if err := j.Leave(ctx, "m1"); err != nil {
		t.Fatalf("second leave: %v", err)
	}
}
