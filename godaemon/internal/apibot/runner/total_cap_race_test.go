package runner

import (
	"context"
	"sync"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"
)

type hookedEnvelope struct {
	core.QuotedRequest
	beforeWrite func()
}

func (e hookedEnvelope) Hash() string {
	e.beforeWrite()
	return e.QuotedRequest.Hash()
}

type hookedProvider struct {
	*fakeProvider
	beforeWrite func()
}

func (p hookedProvider) Encode(effort string, system any, transcript []core.Message, previous *core.Response) (core.QuotedRequest, error) {
	env, err := p.fakeProvider.Encode(effort, system, transcript, previous)
	if err != nil {
		return nil, err
	}
	return hookedEnvelope{QuotedRequest: env, beforeWrite: p.beforeWrite}, nil
}

func TestAClaudeReservationIsRefusedWhenAnotherBotFillsTheCapBeforeItsWrite(t *testing.T) {
	t.Parallel()
	f := newAdapterFixture(t)
	f.exec("DELETE FROM api_bot_sessions")
	f.prov.quote.reserve = func(core.QuotedRequest) (core.ReservationQuote, error) {
		return core.ReservationQuote{ReservedMicrousd: 600_000, PricingVersion: "v1"}, nil
	}
	var once sync.Once
	prov := hookedProvider{fakeProvider: f.prov, beforeWrite: func() {
		once.Do(func() {
			f.exec(`INSERT INTO api_bot_attempts(id, bot_id, turn_id, generation, ordinal, request_hash, requested_speed, state, reserved_microusd, pricing_version, created_at, provider)
				VALUES('other-bot', 'b', 't2', 1, 0, 'h', 'standard', 'reserved', 600000, 'v1', '2026-01-01T00:00:00.000Z', 'anthropic')`)
		})
	}}
	a, err := New(context.Background(), f.store, newClock(), testIdentity(), prov, "sys", cappedLimits(1), testHTTP(), nil)
	if err != nil {
		t.Fatal(err)
	}
	s := userState("hello", true)
	if err := a.Save(context.Background(), &s); err != FailRefused {
		t.Fatalf("save = %v, want the reservation refused", err)
	}
	if reason, _ := a.TakeRefusal(); reason != "api_total_cap_reached:cap=1:spent=0.6" {
		t.Fatalf("refusal %q", reason)
	}
	if n := f.count("SELECT COUNT(*) FROM api_bot_attempts WHERE state='reserved'"); n != 1 {
		t.Fatalf("%d reserved attempts, want only the other bot's", n)
	}
}
