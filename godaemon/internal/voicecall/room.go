package voicecall

import "slices"

const (
	roomSpan    = 200
	roomLeast   = 50
	roomRecent  = 100
	quietWindow = 15
	quietShare  = 0.35
	quietRise   = 2.0
	quietFloor  = 80
	roomSpread  = 2.5
	roomSlack   = 40
)

type roomLevel struct {
	peaks []int
	limit int
	clear bool
}

func (r *roomLevel) add(peak int) {
	r.peaks = append(r.peaks, peak)
	keep := roomSpan
	if r.limit > 0 {
		keep = quietWindow
	}
	if extra := len(r.peaks) - keep; extra > 0 {
		r.peaks = slices.Delete(r.peaks, 0, extra)
	}
}

func quantile(values []int, share float64) int {
	sorted := slices.Sorted(slices.Values(values))
	return sorted[int(share*float64(len(sorted)-1))]
}

func (r *roomLevel) learn() (spoke bool) {
	if len(r.peaks) < roomLeast {
		return false
	}
	levels := make([]int, 0, len(r.peaks))
	for end := quietWindow; end <= len(r.peaks); end++ {
		levels = append(levels, quantile(r.peaks[end-quietWindow:end], quietShare))
	}
	room := quantile(levels, 0.4)
	r.limit = max(int(quietRise*float64(room)), room+quietFloor)
	r.clear = float64(quantile(r.peaks, 0.5)) <= roomSpread*float64(quantile(r.peaks, 0.1))+roomSlack
	return slices.Max(levels[max(0, len(levels)-roomRecent):]) > r.limit
}

func (r *roomLevel) raised() bool {
	n := len(r.peaks)
	return r.limit > 0 && n >= quietWindow && quantile(r.peaks[n-quietWindow:], quietShare) > r.limit
}
