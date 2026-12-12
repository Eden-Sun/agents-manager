package policy

import "github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"

var BuildInputs = []string{
	"daemon",
	"crates",
	"web",
	"Cargo.toml",
	"Cargo.lock",
	"docs/goals/agm-supervisor-persona.md",
	"docs/goals/agm-responder-persona.md",
	"scripts/agm.py",
	"godaemon/internal/eventbus/testdata/ws_frames.json",
	":(exclude)crates/am-base/src/go_fixtures.rs",
}

func BuildInputsJSON() map[string]any {
	return map[string]any{
		"paths": BuildInputs,
		"embedded": []map[string]string{
			{"path": "docs/goals/agm-supervisor-persona.md", "symbol": "supervisor::setup::PERSONA_DOC"},
			{"path": "docs/goals/agm-responder-persona.md", "symbol": "supervisor::responder::PERSONA_DOC"},
			{"path": "scripts/agm.py", "symbol": "supervisor::setup::AGM_CLI"},
		},
		"note": "changes here mean the release binary is behind; when to rebuild or restart is AGM's call",
	}
}

func UpgradeAvailable(storedHash string, seedHash *string, embeddedHash string) bool {
	return seedHash != nil && *seedHash != embeddedHash && storedHash != embeddedHash
}

type Loaded int

const (
	LoadedNotRunning Loaded = iota
	LoadedStale
	LoadedStartedWithCurrent
)

func (l Loaded) AsStr() string {
	switch l {
	case LoadedStale:
		return "stale"
	case LoadedStartedWithCurrent:
		return "unverified"
	case LoadedNotRunning:
		return "unknown"
	}
	return "unknown"
}

func (l Loaded) NeedsRestart() bool {
	return l == LoadedStale
}

func LoadedState(runStartedAt, personaUpdatedAt *string) Loaded {
	if runStartedAt == nil {
		return LoadedNotRunning
	}
	if personaUpdatedAt == nil {
		return LoadedStartedWithCurrent
	}
	started, okStarted := rstime.ParseRFC3339(*runStartedAt)
	updated, okUpdated := rstime.ParseRFC3339(*personaUpdatedAt)
	if !okStarted || !okUpdated {
		return LoadedNotRunning
	}
	if started.Compare(updated) < 0 {
		return LoadedStale
	}
	return LoadedStartedWithCurrent
}
