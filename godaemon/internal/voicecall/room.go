package voicecall

import (
	"slices"
	"time"
)

const (
	roomSpan    = int(4 * time.Second / frameTime)
	roomLeast   = int(time.Second / frameTime)
	roomRecent  = int(2 * time.Second / frameTime)
	quietWindow = 8
	quietLoud   = 6
	quietRise   = 1.4
	quietFloor  = 60
	clearLimit  = 200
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
	room := quantile(r.peaks, 0.5)
	r.limit = max(int(quietRise*float64(room)), room+quietFloor)
	even := float64(room) <= roomSpread*float64(quantile(r.peaks, 0.1))+roomSlack
	r.clear = even && r.limit <= clearLimit
	recent := r.peaks[max(0, len(r.peaks)-roomRecent):]
	for end := quietWindow; end <= len(recent); end++ {
		if r.over(recent[end-quietWindow : end]) {
			return true
		}
	}
	return false
}

func (r *roomLevel) over(peaks []int) bool {
	loud := 0
	for _, peak := range peaks {
		if peak > r.limit {
			loud++
		}
	}
	return loud >= quietLoud
}

func (r *roomLevel) raised() bool {
	return r.limit > 0 && r.over(r.peaks[max(0, len(r.peaks)-quietWindow):])
}
