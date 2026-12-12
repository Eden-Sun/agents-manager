package runner

import (
	"testing"
)

func TestALedgerThatCannotBeAddedUpRefusesTheReservationBeforeAnythingIsSent(t *testing.T) {
	for name, row := range map[string]struct {
		prov    *fakeProvider
		refusal string
		reserve bool
	}{
		"claude":             {newFakeProvider(), "api_total_cap_reached:cap=1000:spent=9223372036854.7754", false},
		"openai":             {openaiProvider(), "", false},
		"claude without cap": {newFakeProvider(), "", true},
		"openai without cap": {openaiProvider(), "", true},
	} {
		t.Run(name, func(t *testing.T) {
			limits := cappedLimits(1000)
			if row.reserve {
				limits.TotalCapUSD = nil
			}
			f := newAdapterFixtureWith(t, row.prov, limits)
			f.exec(`INSERT INTO api_bot_attempts(id, bot_id, turn_id, generation, ordinal, request_hash, requested_speed, state, estimated_microusd, reserved_microusd, pricing_version, created_at, provider)
				SELECT 'huge-' || n, 'b', 't2', 1, 0, 'h', 'standard', 'recorded', 9223372036854775807, 1, 'v1', '2026-01-01T00:00:00.000Z', '` + row.prov.id + `' FROM (SELECT 1 AS n UNION SELECT 2)`)
			revision, _, before := f.storedCheckpoint()
			s := userState("hello", true)
			err := f.adapter.Save(t.Context(), &s)
			if row.reserve {
				if err != nil || len(f.attempts()) != 3 {
					t.Fatalf("without a cap the ledger is not needed: %v, %d attempts", err, len(f.attempts()))
				}
				return
			}
			if err == nil {
				t.Fatal("the reservation went through on an unknown balance")
			}
			if reason, _ := f.adapter.TakeRefusal(); reason != row.refusal || row.refusal != "" && err != FailRefused {
				t.Errorf("got %v with refusal %q, want %q", err, reason, row.refusal)
			}
			if _, err := f.adapter.Complete(t.Context(), s.Messages); err == nil || f.prov.sends.Load() != 0 {
				t.Errorf("sent %d requests (%v), want none", f.prov.sends.Load(), err)
			}
			if after, _, cp := f.storedCheckpoint(); after != revision || !sameJSON(before, cp) || len(f.attempts()) != 2 {
				t.Error("the refused reservation left something behind")
			}
		})
	}
}
