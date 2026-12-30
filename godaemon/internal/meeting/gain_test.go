package meeting

import (
	"bytes"
	"log/slog"
	"math"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func speechLike(peak float64, samples int) []int16 {
	out := make([]int16, samples)
	for n := 0; n < samples; n++ {
		t := float64(n) / 24000
		env := 0.55 + 0.45*math.Sin(2*math.Pi*3.7*t)
		if (n/4800)%2 == 1 {
			env *= 0.15
		}
		v := 0.0
		for k := 1; k <= 8; k++ {
			v += math.Sin(2*math.Pi*120*float64(k)*t) / float64(k)
		}
		out[n] = int16(math.Round(peak * env * v / 2.2))
	}
	return out
}

func gainRun(db int, in []int16) ([]int16, int) {
	g := newGainStage(db)
	out := make([]int16, len(in))
	limited := 0
	for off := 0; off < len(in); off += 480 {
		frame := make([]byte, 960)
		for i := 0; i < 480 && off+i < len(in); i++ {
			u := uint16(in[off+i])
			frame[2*i], frame[2*i+1] = byte(u), byte(u>>8)
		}
		before := append([]byte(nil), frame...)
		g.process(frame)
		for i := 0; i < 480 && off+i < len(in); i++ {
			u := uint16(frame[2*i]) | uint16(frame[2*i+1])<<8
			out[off+i] = int16(u)
			s := int16(uint16(before[2*i]) | uint16(before[2*i+1])<<8)
			if math.Abs(float64(s)*gainLinear(db)) > gainCeiling {
				limited++
			}
		}
	}
	return out, limited
}

func levelDBFS(samples []int16) (rmsDB, peakDB float64) {
	var sum float64
	peak := 0.0
	for _, s := range samples {
		v := float64(s) / 32768
		sum += v * v
		peak = max(peak, math.Abs(v))
	}
	if len(samples) == 0 {
		return 0, 0
	}
	rms := math.Sqrt(sum / float64(len(samples)))
	return 20 * math.Log10(rms), 20 * math.Log10(peak)
}

func TestGainStage(t *testing.T) {
	for _, peak := range []float64{8000, 30000} {
		in := speechLike(peak, 24000*2)
		base, _ := gainRun(0, in)
		for i := range in {
			if base[i] != in[i] {
				t.Fatalf("peak %v: 0 dB changed sample %d", peak, i)
			}
		}
		baseRMS, basePeak := levelDBFS(base[len(base)/2:])
		for _, db := range []int{3, 6} {
			out, limited := gainRun(db, in)
			for i := range in {
				if in[i] > 0 && out[i] < 0 || in[i] < 0 && out[i] > 0 {
					t.Fatalf("peak %v +%d dB: sample %d wrapped sign", peak, db, i)
				}
			}
			rms, pk := levelDBFS(out[len(out)/2:])
			t.Logf("peak %.0f +%d dB: in RMS %.2f dBFS peak %.2f dBFS, out RMS %.2f dBFS peak %.2f dBFS, limited %d", peak, db, baseRMS, basePeak, rms, pk, limited)
			if pk > -0.9 {
				t.Fatalf("peak %v +%d dB: output peak %.2f dBFS over the -1 dBFS ceiling", peak, db, pk)
			}
			if limited == 0 {
				if got := rms - baseRMS; math.Abs(got-float64(db)) > 0.25 {
					t.Fatalf("peak %v +%d dB: RMS rose %.2f dB", peak, db, got)
				}
			}
		}
	}
	g := newGainStage(6)
	prev := g.cur
	for i := 0; i < 960; i++ {
		frame := []byte{0xe8, 0x03}
		g.process(frame)
		if g.cur < prev || g.cur-prev > g.up+1e-12 {
			t.Fatalf("gain jumped at sample %d: %v -> %v", i, prev, g.cur)
		}
		prev = g.cur
	}
	if g.cur >= g.target {
		t.Fatalf("gain reached target too fast: %v of %v", g.cur, g.target)
	}
	silent := newGainStage(6)
	frame := make([]byte, 960)
	silent.process(frame)
	for _, b := range frame {
		if b != 0 {
			t.Fatal("silence came out non-silent")
		}
	}
}

func TestGainLookaheadKeepsLoudToneShape(t *testing.T) {
	in := make([]int16, 480*10)
	for n := range in {
		in[n] = int16(30000 * math.Sin(2*math.Pi*200*float64(n)/24000))
	}
	out, _ := gainRun(6, in)
	seg := out[960:]
	dft := func(freq float64) float64 {
		var re, im float64
		for n, s := range seg {
			a := 2 * math.Pi * freq * float64(n) / 24000
			re += float64(s) * math.Cos(a)
			im -= float64(s) * math.Sin(a)
		}
		return math.Hypot(re, im)
	}
	ratio := 20 * math.Log10(dft(600)/dft(200))
	t.Logf("third harmonic %.1f dB below the fundamental", ratio)
	if ratio > -30 {
		t.Fatalf("loud tone flattened: third harmonic only %.1f dB down", ratio)
	}
}

func TestSpeakGateDecisionsAndAnswerLogDoNotChangeWithGain(t *testing.T) {
	run := func(db int) (answers []string, passed, peak int, err error) {
		synctest.Test(t, func(t *testing.T) {
			var out bytes.Buffer
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
			defer slog.SetDefault(old)
			s, f := setup(t)
			s.cfg.GainDB = func() int { return db }
			start(t, s)
			if _, err = s.press(true, SpeakCalled); err != nil {
				t.Fatal(err)
			}
			loud := Frame{}
			for i := 0; i < len(loud); i += 2 {
				u := uint16(20000)
				loud[i], loud[i+1] = byte(u), byte(u>>8)
			}
			say := func(src Frame, n int) {
				for range n {
					time.Sleep(20 * time.Millisecond)
					f.call.in <- src
					o := <-f.out
					if o[1] != 0 {
						passed++
					}
					for i := 0; i < len(o); i += 2 {
						v := int(int16(uint16(o[i]) | uint16(o[i+1])<<8))
						if v < 0 {
							v = -v
						}
						peak = max(peak, v)
					}
				}
			}
			f.captions <- Caption{Who: "user", Text: "先看這裡"}
			say(loud, 50)
			say(Frame{}, 50)
			f.captions <- Caption{Who: "user", Text: "弱雞你說"}
			say(Frame{}, 10)
			say(loud, 50)
			say(Frame{}, 60)
			for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
				if _, rest, ok := strings.Cut(l, `msg="meeting: answer" `); ok {
					answers = append(answers, rest)
				}
			}
			s.Leave()
			synctest.Wait()
		})
		return answers, passed, peak, err
	}
	a0, p0, pk0, err := run(0)
	if err != nil {
		t.Fatal(err)
	}
	a6, p6, pk6, err := run(6)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"played=false reason=not_called duration_ms=1000 in_frames=50 out_frames=0 held_ms=1500 disposition=dropped",
		"played=true reason=called duration_ms=1000 in_frames=50 out_frames=50 held_ms=0 disposition=played",
	}
	if strings.Join(a0, "\n") != strings.Join(want, "\n") || strings.Join(a6, "\n") != strings.Join(want, "\n") {
		t.Fatalf("answers differ by gain: 0=%q +6=%q", a0, a6)
	}
	if p0 != p6 || p0 != 50 {
		t.Fatalf("gate passed %d frames at 0, %d at +6, want 50", p0, p6)
	}
	if pk0 != 20000 || pk6 != 29204 {
		t.Fatalf("peaks %d at 0, %d at +6, want 20000 and the 29204 ceiling", pk0, pk6)
	}
}
