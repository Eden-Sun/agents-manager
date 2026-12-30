package meeting

import "math"

const gainRampSamples = 4800

const gainCeiling = 29204.0

type gainStage struct {
	target float64
	cur    float64
	up     float64
	down   float64
	env    [FrameBytes / 2]float64
}

func gainLinear(db int) float64 {
	switch db {
	case 3:
		return math.Pow(10, 3.0/20)
	case 6:
		return math.Pow(10, 6.0/20)
	default:
		return 1
	}
}

func newGainStage(db int) *gainStage {
	target := gainLinear(db)
	return &gainStage{target: target, cur: 1, up: (target - 1) / gainRampSamples, down: target / 48}
}

func (g *gainStage) reset() {
	g.cur = 1
}

func (g *gainStage) process(frame []byte) {
	if g.target == 1 {
		return
	}
	n := min(len(frame)/2, len(g.env))
	for i := 0; i < n; i++ {
		s := int16(uint16(frame[2*i]) | uint16(frame[2*i+1])<<8)
		if s == 0 {
			g.env[i] = g.target
		} else {
			g.env[i] = gainCeiling / math.Abs(float64(s))
		}
	}
	for i := n - 2; i >= 0; i-- {
		if v := g.env[i+1] + g.down; v < g.env[i] {
			g.env[i] = v
		}
	}
	for i := 0; i < n; i++ {
		s := int16(uint16(frame[2*i]) | uint16(frame[2*i+1])<<8)
		desired := min(g.target, g.env[i])
		if g.cur < desired {
			g.cur = min(desired, g.cur+g.up)
		} else if g.cur > desired {
			g.cur = max(desired, g.cur-g.down)
		}
		if s != 0 {
			if lim := gainCeiling / math.Abs(float64(s)); g.cur > lim {
				g.cur = lim
			}
		}
		y := int(math.Round(float64(s) * g.cur))
		y = max(-32768, min(32767, y))
		u := uint16(int16(y))
		frame[2*i], frame[2*i+1] = byte(u), byte(u>>8)
	}
}
