package agentrelay

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

const h = "local"

func fresh() (*Store, *portstest.FakeClock) {
	clock := portstest.NewFakeClock(0)
	return New(clock), clock
}

func claims(t *testing.T, s *Store, run, echo, from string) {
	t.Helper()
	got, ok := s.Claim(h, run, echo)
	if got != from || ok != (from != "") {
		t.Fatalf("claim(%s) = %q %v, want %q", run, got, ok, from)
	}
}

func TestAConsumedDeliveryCannotBeReplayedToAnotherEcho(t *testing.T) {
	s, _ := fresh()
	text := "同一 delivery 的延遲報備不能標到第二句回音"
	if !s.AnnounceDelivery(h, "from", "run", "d", text, nil) {
		t.Fatal("announce")
	}
	claims(t, s, "other-run", text, "")
	claims(t, s, "run", text, "from")
	if s.AnnounceDelivery(h, "from", "run", "d", text, nil) {
		t.Fatal("replay")
	}
	claims(t, s, "run", text, "")
}

func TestAnEchoIsAttributedToTheAgentThatTypedIt(t *testing.T) {
	s, _ := fresh()
	s.Announce(h, "agm", "r", "AGM 裁示：重建這個 daemon，條件如下……", nil)
	claims(t, s, "r", "AGM 裁示：重建這個 daemon，\n  條件如下……", "agm")
	claims(t, s, "r", "AGM 裁示：重建這個 daemon，條件如下……", "")
}

func TestATruncatedEchoStillMatchesButADifferentPromptDoesNot(t *testing.T) {
	s, _ := fresh()
	text := "AGM 定期交辦：正式 daemon 落後 origin/main，請重建"
	s.Announce(h, "agm", "r", text, nil)
	claims(t, s, "r", "AGM 定期交辦：正式 daemon 落", "agm")
	s.Announce(h, "agm", "r", text, nil)
	claims(t, s, "r", "使用者自己打的另一句話，完全不一樣", "")
}

func TestAShortPromptMustMatchExactly(t *testing.T) {
	s, _ := fresh()
	s.Announce(h, "agm", "r", "繼續", nil)
	claims(t, s, "r", "繼續做別的事", "")
	claims(t, s, "r", "繼續", "agm")
}

func TestAClaimCarriesTheSenderTurnItWasSentIn(t *testing.T) {
	s, _ := fresh()
	turn := "turn-42"
	s.Announce(h, "child", "r", "請核准這一則", &turn)
	got, ok := s.ClaimRelayed(h, "r", "請核准這一則")
	if !ok || got.FromBot != "child" || got.FromTurn == nil || *got.FromTurn != turn {
		t.Fatal(got, ok)
	}
}

func TestAnotherRunsOrHostsEchoIsLeftAlone(t *testing.T) {
	s, _ := fresh()
	text := "AGM 裁示：這一句是給 abc 的，不是給 xyz 的"
	s.Announce(h, "agm", "r", text, nil)
	claims(t, s, "other", text, "")
	if _, ok := s.Claim("m4p", "r", text); ok {
		t.Fatal("other host")
	}
}

func TestASenderKeepsOnlyItsNewestPendingAnnounces(t *testing.T) {
	s, _ := fresh()
	s.Announce(h, "other", "r-other", "別的寄件者的報備，不該被擠掉", nil)
	text := func(n int) string { return fmt.Sprintf("這是第 %d 則而且夠長的報備內容", n) }
	for n := range 65 {
		s.Announce(h, "sender", fmt.Sprintf("r-%d", n), text(n), nil)
	}
	claims(t, s, "r-0", text(0), "")
	claims(t, s, "r-64", text(64), "sender")
	claims(t, s, "r-other", "別的寄件者的報備，不該被擠掉", "other")
}

func TestAVeryLongAnnounceIsStoredTruncatedButStillClaimed(t *testing.T) {
	s, _ := fresh()
	long := strings.Repeat("長", maxTextChars+500)
	s.Announce(h, "long", "r", long, nil)
	if n := len([]rune(s.list[0].text)); n != maxTextChars {
		t.Fatal(n)
	}
	claims(t, s, "r", long, "long")
	s.Announce(h, "long", "r2", long, nil)
	claims(t, s, "r2", string([]rune(long)[:100]), "long")
}

func TestAnAnnounceExpiresAfterTheTTLAndTheTableIsBounded(t *testing.T) {
	s, clock := fresh()
	s.Announce(h, "agm", "r", "五分鐘之後就不再認這一句了喔", nil)
	clock.Advance(ttl)
	claims(t, s, "r", "五分鐘之後就不再認這一句了喔", "")
	for n := range maxPending + 1 {
		s.Announce(h, fmt.Sprintf("b%d", n), "r", "整張表有上限的報備內容", nil)
	}
	if len(s.list) != maxPending || s.list[0].fromBot != "b1" {
		t.Fatal(len(s.list), s.list[0].fromBot)
	}
}

func TestCtEq(t *testing.T) {
	if !CtEq("abc", "abc") || CtEq("abc", "abd") || CtEq("abc", "ab") {
		t.Fatal("CtEq")
	}
}
