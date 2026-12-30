package meeting

import (
	"context"
	"slices"
)

type marked struct {
	seq    uint64
	answer *answer
}

func (s *Service) tellMarks(r *session) {
	if !r.voice.filled {
		return
	}
	r.voice.filled = false
	for _, m := range r.marks {
		i, found := slices.BinarySearchFunc(r.captions, m.seq, func(c Caption, seq uint64) int { return int(c.Seq) - int(seq) })
		if found && r.captions[i].mark(m.answer) {
			_ = s.cfg.Emit(context.Background(), "meeting_caption", r.captions[i])
			s.deliver(r, r.captions[i])
		}
	}
}

func (s *Service) deliver(r *session, c Caption) {
	if sink, ok := r.call.(deliverySink); ok && c.Delivery != "" {
		sink.Delivered(c.Seq, c.Text, c.At, c.Delivery, c.DeliveryReason)
	}
}
