package meeting

import (
	"testing"
	"time"
)

func TestFollowUpsOfACalledAnswer(t *testing.T) {
	const ms = time.Millisecond
	called := func(s *scene) {
		s.user("弱雞")
		s.sound(1, second)
	}
	for name, play := range map[string]func(*scene){
		"let me check, still checking, answer": func(s *scene) {
			called(s)
			s.quiet(6 * second)
			s.sound(2, second)
			s.quiet(8 * second)
			s.sound(3, second)
			s.heard(lengths{1: second, 2: second, 3: second})
		},
		"two long pauses": func(s *scene) {
			called(s)
			s.quiet(1500 * ms)
			s.sound(2, second)
			s.quiet(1500 * ms)
			s.sound(3, second)
			s.heard(lengths{1: second, 2: second, 3: second})
		},
		"a late answer with one long pause": func(s *scene) {
			called(s)
			s.quiet(10 * second)
			s.sound(2, second)
			s.quiet(1500 * ms)
			s.sound(3, second)
			s.heard(lengths{1: second, 2: second, 3: second})
		},
		"a very late answer with short pauses": func(s *scene) {
			called(s)
			s.quiet(20 * second)
			s.sound(2, second)
			s.quiet(900 * ms)
			s.sound(3, second)
			s.heard(lengths{1: second, 2: second, 3: second})
		},
		"free, then called": func(s *scene) {
			s.v.set(SpeakFree, s.now)
			s.sound(1, second)
			s.v.set(SpeakCalled, s.now)
			s.quiet(700 * ms)
			s.sound(2, second)
			s.heard(lengths{1: second, 2: second})
		},
		"a second question without the name": func(s *scene) {
			called(s)
			s.quiet(2 * second)
			s.user("那下一個呢")
			s.quiet(900 * ms)
			s.sound(2, second)
			s.heard(lengths{1: second, 2: second})
		},
	} {
		t.Run(name, func(t *testing.T) { play(newScene(t, SpeakCalled)) })
	}
}
