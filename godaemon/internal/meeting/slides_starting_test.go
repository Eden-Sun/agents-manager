package meeting

import (
	"slices"
	"testing"
)

func TestSlidesNewDeckReachesAShareThatIsStillStarting(t *testing.T) {
	for _, phase := range []string{"starting", "sharing", "unknown"} {
		t.Run(phase, func(t *testing.T) {
			s, f, _ := sharedDeck(t)
			f.slideSharing, f.slidePhase = phase != "starting", phase
			deck, err := s.BeginSlidesPages("")
			if err != nil {
				t.Fatal(err)
			}
			if err := s.PutSlidesPage(1, slideJPEGBytes(t, 32, 18), "", deck); err != nil {
				t.Fatal(err)
			}
			f.slideCmds = nil
			if _, err := s.FinishSlidesPages(t.Context(), "", deck); err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(f.slideCmds, "page:1") {
				t.Fatalf("the new page was not pushed: %v", f.slideCmds)
			}
		})
	}
}
