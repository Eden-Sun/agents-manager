package meeting

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestJoinedAtIsSetOnceAndKept(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		f.wishes = []string{"a"}
		start(t, s)
		joining := 0
		for _, e := range f.events {
			if strings.Contains(e, `"state":"joining"`) {
				joining++
				if !strings.Contains(e, `"joined_at":null`) {
					t.Fatal(e)
				}
			}
		}
		at := s.Current().JoinedAt
		if joining == 0 || at == nil || !at.Equal(time.Now()) {
			t.Fatal(joining, at)
		}
		advance(time.Minute)
		leftAlone(t, s, f)
		f.alone = time.Time{}
		f.update(2)
		if v := s.Current(); !v.JoinedAt.Equal(*at) {
			t.Fatal("changed while in the meeting", v.JoinedAt)
		}
		if last := f.events[len(f.events)-1]; !strings.Contains(last, `"joined_at":"`+at.Format(time.RFC3339)) {
			t.Fatal(last)
		}
		s.Leave()
		synctest.Wait()
		s = restart(t, s, 0)
		if v := s.Current(); v == nil || v.JoinedAt == nil || !v.JoinedAt.Equal(*at) {
			t.Fatal("lost at the end or by a restart", v)
		}
	})
}

func TestAFailedJoinHasNoJoinedAt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, f := setup(t)
		f.joinErr = codedError{"refused"}
		if _, err := s.Start(t.Context(), "bot", testLink, marker, "terms"); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if v := s.Current(); v.State != Failed || v.JoinedAt != nil {
			t.Fatal(v)
		}
	})
}
