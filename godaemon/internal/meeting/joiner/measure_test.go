//go:build linux

package joiner

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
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
