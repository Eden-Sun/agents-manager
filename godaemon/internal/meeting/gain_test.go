package meeting

import (
	"math"
	"testing"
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
			if math.Abs(float64(s)*gainLinear(db)) > 32767 {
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
			if pk > 0 {
				t.Fatalf("peak %v +%d dB: output peak %.2f dBFS clips", peak, db, pk)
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
