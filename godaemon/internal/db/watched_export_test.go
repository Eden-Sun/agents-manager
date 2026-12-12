package db

import "time"

func (w *Watched) SetReopenEvery(d time.Duration) {
	w.mu.Lock()
	w.reopenEvery = d
	w.mu.Unlock()
}
