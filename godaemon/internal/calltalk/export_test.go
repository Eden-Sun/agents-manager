package calltalk

func (r *Recorder) Held() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls) + len(r.over)
}
