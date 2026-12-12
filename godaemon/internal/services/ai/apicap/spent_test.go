package apicap

import (
	"database/sql"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const spentSeed = `INSERT INTO api_bot_attempts (id, generation, ordinal, request_hash, requested_speed, state, reserved_microusd, estimated_microusd, pricing_version, created_at, provider) VALUES
	('a', 1, 0, 'h', 'standard', 'recorded', 100, 7, 'p', '2026-02-01T00:00:00Z', 'anthropic'),
	('b', 1, 0, 'h', 'standard', 'reserved', 30, NULL, 'p', '2026-02-01T00:00:00Z', 'anthropic'),
	('c', 1, 0, 'h', 'standard', 'unknown', 50, NULL, 'p', '2026-02-01T00:00:00Z', 'anthropic'),
	('d', 1, 0, 'h', 'standard', 'failed', 900, 900, 'p', '2026-02-01T00:00:00Z', 'anthropic'),
	('e', 1, 0, 'h', 'standard', 'recorded', 900, 900, 'p', '2025-12-31T23:59:59Z', 'anthropic'),
	('f', 1, 0, 'h', 'standard', 'recorded', 100, 2000, 'p', '2026-01-01T00:00:00Z', 'openai'),
	('g', 1, 0, 'h', 'standard', 'unknown', 400, 300, 'p', '2026-02-01T00:00:00Z', 'openai');`

func TestTheSettingsPageAddsUpOneProviderOnly(t *testing.T) {
	_, conn := testdb.Fresh(t, spentSeed)
	for provider, want := range map[string]int64{"anthropic": 7 + 30 + 50, "openai": 2000 + 300, "someone-else": 0} {
		got, err := SpentSince(t.Context(), conn, provider, "2026-01-01T00:00:00Z")
		if err != nil || got != want {
			t.Errorf("%s: got %d (%v), want %d", provider, got, err, want)
		}
	}
}

func TestTheSettingsPageReportsALedgerItCannotRead(t *testing.T) {
	_, conn := testdb.Fresh(t, "")
	empty, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer empty.Close()
	if got, err := SpentSince(t.Context(), empty, "anthropic", "2026-01-01T00:00:00Z"); err == nil {
		t.Errorf("an unreadable ledger was shown as %d spent", got)
	}
	if got, err := SpentSince(t.Context(), conn, "anthropic", "2026-01-01T00:00:00Z"); err != nil || got != 0 {
		t.Errorf("an empty ledger: got %d (%v)", got, err)
	}
}
