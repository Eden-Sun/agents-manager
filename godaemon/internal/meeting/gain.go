package meeting

import "math"

const gainRampSamples = 4800

type gainStage struct {
	target float64
	cur    float64
	up     float64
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
	return &gainStage{target: target, cur: 1, up: (target - 1) / gainRampSamples}
}

func (g *gainStage) reset() {
	g.cur = 1
}

func (g *gainStage) process(frame []byte) {
	if g.target == 1 {
		return
	}
	for i := 0; i+1 < len(frame); i += 2 {
		s := int16(uint16(frame[i]) | uint16(frame[i+1])<<8)
		if g.cur < g.target {
			g.cur = min(g.target, g.cur+g.up)
		}
		if s != 0 {
			if lim := 32767.0 / math.Abs(float64(s)); g.cur > lim {
				g.cur = lim
			}
		}
		y := int(math.Round(float64(s) * g.cur))
		y = max(-32768, min(32767, y))
		u := uint16(int16(y))
		frame[i], frame[i+1] = byte(u), byte(u>>8)
	}
}
