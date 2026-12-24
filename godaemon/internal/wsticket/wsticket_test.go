package wsticket

import (
	"errors"
	"testing"
	"time"
)

func TestMintAndRedeemRoundTrip(t *testing.T) {
	s := New()
	id, err := s.Mint(Binding{Purpose: PurposeShell, Host: "local", PaneID: "w1:p1"}, "user", "", "tok")
	if err != nil {
		t.Fatal(err)
	}
	tk, ok := s.Redeem(id, Binding{Purpose: PurposeShell, Host: "local", PaneID: "w1:p1"})
	if !ok {
		t.Fatal("redeem failed")
	}
	if tk.Token != "tok" || tk.PrincipalKind != "user" || tk.Host != "local" || tk.PaneID != "w1:p1" {
		t.Fatalf("ticket = %+v", tk)
	}
	if _, ok := s.Redeem(id, Binding{Purpose: PurposeShell, Host: "local", PaneID: "w1:p1"}); ok {
		t.Fatal("second redeem succeeded; tickets are single-use")
	}
}

func TestRedeemChecksPurposeAndTargetAndBurnsTheTicket(t *testing.T) {
	s := New()
	id, err := s.Mint(Binding{Purpose: PurposeVoice, BotID: "bot-1"}, "user", "", "tok")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Redeem(id, Binding{Purpose: PurposeVoice, BotID: "bot-2"}); ok {
		t.Fatal("voice ticket redeemed for another bot")
	}
	if _, ok := s.Redeem(id, Binding{Purpose: PurposeVoice, BotID: "bot-1"}); ok {
		t.Fatal("ticket survived a mismatched redemption attempt")
	}

	id, err = s.Mint(Binding{Purpose: PurposeWS}, "user", "", "tok")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Redeem(id, Binding{Purpose: PurposeShell, Host: "local", PaneID: "p"}); ok {
		t.Fatal("ws ticket redeemed as shell")
	}
}

func TestMintRejectsInvalidBindings(t *testing.T) {
	s := New()
	for _, b := range []Binding{
		{Purpose: "bogus"},
		{Purpose: PurposeShell, Host: "local"},
		{Purpose: PurposeShell, PaneID: "p"},
		{Purpose: PurposeVoice},
	} {
		if _, err := s.Mint(b, "user", "", "tok"); !errors.Is(err, ErrInvalidBinding) {
			t.Fatalf("mint %+v: err = %v, want ErrInvalidBinding", b, err)
		}
	}
}

func TestExpiredTicketsDoNotRedeem(t *testing.T) {
	s := New()
	now := time.Now()
	s.now = func() time.Time { return now }
	id, err := s.Mint(Binding{Purpose: PurposeWS}, "user", "", "tok")
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(31 * time.Second)
	if _, ok := s.Redeem(id, Binding{Purpose: PurposeWS}); ok {
		t.Fatal("expired ticket redeemed")
	}
}

func TestStoreIsBoundedAndPurgesExpired(t *testing.T) {
	s := New()
	now := time.Now()
	s.now = func() time.Time { return now }
	s.max = 2
	for range 2 {
		if _, err := s.Mint(Binding{Purpose: PurposeWS}, "user", "", "tok"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Mint(Binding{Purpose: PurposeWS}, "user", "", "tok"); !errors.Is(err, ErrFull) {
		t.Fatalf("third mint err = %v, want ErrFull", err)
	}
	now = now.Add(time.Minute)
	if _, err := s.Mint(Binding{Purpose: PurposeWS}, "user", "", "tok"); err != nil {
		t.Fatalf("mint after expiry should purge first: %v", err)
	}
}
