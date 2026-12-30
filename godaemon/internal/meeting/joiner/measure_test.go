//go:build linux

package joiner

import (
	"bufio"
	"bytes"
	"context"
	"flag"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/meeting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

func usage(profile string) (pssKB, ticks int) {
	for _, f := range processesWith(profile) {
		dir := filepath.Dir(f)
		raw, _ := os.ReadFile(dir + "/smaps_rollup")
		for sc := bufio.NewScanner(bytes.NewReader(raw)); sc.Scan(); {
			if v, ok := strings.CutPrefix(sc.Text(), "Pss:"); ok {
				n, _ := strconv.Atoi(strings.Fields(v)[0])
				pssKB += n
			}
		}
		stat, _ := os.ReadFile(dir + "/stat")
		if i := bytes.LastIndexByte(stat, ')'); i > 0 {
			f := strings.Fields(string(stat[i+1:]))
			u, _ := strconv.Atoi(f[11])
			k, _ := strconv.Atoi(f[12])
			ticks += u + k
		}
	}
	return pssKB, ticks
}

func TestMeasureTheBrowserInALoopback(t *testing.T) {
	length, err := time.ParseDuration(os.Getenv("AGM_MEETING_MEASURE"))
	if err != nil {
		t.Skip("set AGM_MEETING_MEASURE=3m to measure memory and CPU")
	}
	r := newRoom(t)
	s := joined(t, r, newJoiner(t))
	v := talk(t, s)
	v.freq.Store(660)
	r.say(440)
	gates(t, s, true, true)
	profile, _ := profiles.Load(s)
	_, before := usage(profile.(string))
	start, peak := time.Now(), 0
	v.forget()
	for i := 1; time.Since(start) < length; i++ {
		time.Sleep(10 * time.Second)
		kb, now := usage(profile.(string))
		peak = max(peak, kb)
		if i%6 == 0 {
			t.Logf("after %v: %d MB, %.1f%% of one core so far", time.Since(start).Round(time.Second), kb/1024, float64(now-before)/time.Since(start).Seconds())
		}
	}
	took := time.Since(start)
	n := len(v.frames())
	t.Logf("peak %d MB, %d processes, %d frames heard in %v (%.2f per second)", peak/1024, len(processesWith(profile.(string))), n, took.Round(time.Second), float64(n)/took.Seconds())
	if want := int(took / (20 * time.Millisecond)); n < want*98/100 || n > want*102/100 {
		t.Errorf("%d frames, want about %d", n, want)
	}
	if l := r.heardByOther(660, 300); l < 0.2 {
		t.Errorf("speech at the end: %f", l)
	}
}

var prepared = flag.Bool("prepared", false, "prepare the browser before joining")

func TestMeasureEmptyJoin(t *testing.T) {
	r := newRoom(t)
	r.solo, r.people = true, 1
	j := newJoiner(t)
	ctx := context.Background()
	if *prepared {
		if err := j.Prepare(ctx); err != nil {
			t.Fatal(err)
		}
		defer j.Discard()
	}
	if err := j.Join(ctx, "test", r.link(""), testPassword); err != nil {
		t.Fatal(err)
	}
	defer j.Leave(ctx, "test")
	m := j.Timing()
	if m.FirstCount <= 0 || m.AloneGrace < defaultTiming.grace || j.State().Participants != 1 {
		t.Fatal(m)
	}
	t.Logf("ms %.2f %.2f %.2f %.2f %.2f %.2f %.2f %.2f %.2f", m.Browser.Seconds()*1000, m.Tab.Seconds()*1000, m.Load.Seconds()*1000, m.Form.Seconds()*1000, m.Consent.Seconds()*1000, m.Join.Seconds()*1000, m.FirstCount.Seconds()*1000, m.AloneGrace.Seconds()*1000, m.Total.Seconds()*1000)
}

func TestMeasureMeetingGain(t *testing.T) {
	if os.Getenv("AGM_MEETING_GAIN_MEASURE") == "" {
		t.Skip("set AGM_MEETING_GAIN_MEASURE=1 to measure the output gain in the room")
	}
	for _, amp := range []int32{8000, 30000} {
		for _, db := range []int{0, 3, 6} {
			r := newRoom(t)
			r.join2(t)
			j := newJoiner(t)
			g := &phone{done: make(chan error), caps: make(chan meeting.Caption)}
			g.amp.Store(amp)
			s, err := meeting.New(context.Background(), meeting.Config{Phone: g, Joiner: j, Calls: &voicecall.Service{}, Dir: filepath.Dir(j.cfg.Dir),
				GainDB:   func() int { return db },
				Entry:    func(context.Context, string) bool { return true },
				Eligible: func(context.Context, string) bool { return true },
				Emit:     func(context.Context, string, any) error { return nil }})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Start(context.Background(), "bot", r.link(""), testPassword); err != nil {
				t.Fatal(err)
			}
			waitFor(t, 15*time.Second, "in the meeting", func() bool { return s.Current().State == meeting.InMeeting })
			r.say(440)
			time.Sleep(700 * time.Millisecond)
			g.take()
			time.Sleep(time.Second)
			if _, err := openAll(s); err != nil {
				t.Fatal(err)
			}
			g.caps <- meeting.Caption{Who: "user", Text: "hello"}
			time.Sleep(1500 * time.Millisecond)
			lvl := r.heardByOther(660, 400)
			t.Logf("amp %d gain +%d dB: other hears %.3f (%.1f dBFS)", amp, db, lvl, 20*math.Log10(lvl))
			s.Leave()
			waitFor(t, 15*time.Second, "end", func() bool { return over(s) })
		}
	}
}
