package codexhook

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/killguard"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	GuardMatcher       = "Bash"
	GuardNotEffective  = "codex kill 守門未生效"
	guardEvent         = "PreToolUse"
	guardEventKey      = "pre_tool_use"
	killGuardMsg       = killguard.UnavailableMsg
	RemoteKillGuardSH  = killguard.RemoteSH
	guardTimeoutNumber = "5"
)

type FailurePolicy int

const (
	PolicyNone FailurePolicy = iota
	PolicyLegacy
	PolicyBlock
)

func failClosed(inner string) string {
	return "[ -z \"${AM_BOT_ID:-}\" ] || " + inner + " || { echo " + hosts.SHQuote(killGuardMsg) + " >&2; exit 2; }"
}

func GuardLocalCommand(dataDir string) string {
	return failClosed("\"$AM_DAEMON_EXE\" hook codex --bot \"$AM_BOT_ID\" --data-dir " + hosts.SHQuote(dataDir))
}

func GuardRemoteCommand(killGuardSH string) string {
	return failClosed(hosts.SHQuote(killGuardSH) + " codex")
}

func (p FailurePolicy) handler(command string) map[string]any {
	h := map[string]any{"type": "command", "command": command, "timeout": json.Number(guardTimeoutNumber)}
	if p == PolicyBlock {
		h["onFailure"] = "block"
	}
	return h
}

func (p FailurePolicy) group(command string) map[string]any {
	return map[string]any{"matcher": GuardMatcher, "hooks": []any{p.handler(command)}}
}

func GuardTrustHash(command string, p FailurePolicy) string {
	h := p.handler(command)
	h["async"] = false
	raw, _ := serdejson.MarshalSorted(map[string]any{"event_name": guardEventKey, "matcher": GuardMatcher, "hooks": []any{h}})
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func GuardStateKey(hooksPath string, index int) string {
	return fmt.Sprintf("%s:%s:%d:0", hooksPath, guardEventKey, index)
}

type guardSlot struct {
	index  int
	policy FailurePolicy
}

func sameJSON(a, b any) bool {
	x, err1 := serdejson.MarshalSortedString(a)
	y, err2 := serdejson.MarshalSortedString(b)
	return err1 == nil && err2 == nil && x == y
}

func findGuard(groups []any, command string) (*guardSlot, error) {
	var matched *guardSlot
	for i, g := range groups {
		if !groupHasCommand(g, command) {
			continue
		}
		var policy FailurePolicy
		for _, p := range []FailurePolicy{PolicyLegacy, PolicyBlock} {
			if sameJSON(g, p.group(command)) {
				policy = p
				break
			}
		}
		if policy == PolicyNone || matched != nil {
			return nil, fmt.Errorf("ambiguous or modified %s kill-guard handler", guardEvent)
		}
		matched = &guardSlot{index: i, policy: policy}
	}
	return matched, nil
}

func guardPrevious(existing, command string) (*guardSlot, error) {
	if strings.TrimSpace(existing) == "" {
		return nil, nil
	}
	parsed, err := parseDoc(existing)
	if err != nil {
		return nil, errors.New("invalid JSON in hooks.json")
	}
	root, ok := parsed.(map[string]any)
	if !ok {
		return nil, errors.New("hooks.json root must be an object")
	}
	hv, present := root["hooks"]
	if !present {
		return nil, nil
	}
	hooks, ok := hv.(map[string]any)
	if !ok {
		return nil, errors.New("hooks must be an object")
	}
	gv, present := hooks[guardEvent]
	if !present {
		return nil, nil
	}
	groups, ok := gv.([]any)
	if !ok {
		return nil, fmt.Errorf("hooks.%s must be an array", guardEvent)
	}
	return findGuard(groups, command)
}

type GuardStatus struct {
	Trust                 StopHookStatus
	PolicyChangeAvailable bool
}

func GuardStatusIn(hooksText, configText, hooksPath, command string, desired FailurePolicy) (GuardStatus, error) {
	slot, err := guardPrevious(hooksText, command)
	if err != nil {
		return GuardStatus{}, err
	}
	if slot == nil {
		return GuardStatus{Trust: StopNotInstalled}, nil
	}
	effective := slot.policy
	if desired == PolicyLegacy {
		effective = PolicyLegacy
	}
	trust := StopHashMismatch
	switch h, ok := RecordedTrustedHash(configText, GuardStateKey(hooksPath, slot.index)); {
	case !ok:
		trust = StopUntrusted
	case h == GuardTrustHash(command, effective):
		trust = StopTrusted
	}
	return GuardStatus{Trust: trust, PolicyChangeAvailable: desired != PolicyNone && desired != slot.policy}, nil
}

func StatusLabel(s StopHookStatus) string {
	return string(s)
}

type GuardPlan struct {
	previous *guardSlot
	target   guardSlot
}

func (p GuardPlan) equal(o GuardPlan) bool {
	if (p.previous == nil) != (o.previous == nil) || p.target != o.target {
		return false
	}
	return p.previous == nil || *p.previous == *o.previous
}

func GuardPlanInstall(existing, command string, desired FailurePolicy) (GuardPlan, *string, error) {
	var doc map[string]any
	if strings.TrimSpace(existing) == "" {
		doc = map[string]any{}
	} else {
		parsed, err := parseDoc(existing)
		if err != nil {
			return GuardPlan{}, nil, errors.New("invalid JSON in hooks.json")
		}
		var ok bool
		if doc, ok = parsed.(map[string]any); !ok {
			return GuardPlan{}, nil, errors.New("hooks.json root must be an object")
		}
	}
	hv, present := doc["hooks"]
	if !present {
		hv = map[string]any{}
		doc["hooks"] = hv
	}
	hooks, ok := hv.(map[string]any)
	if !ok {
		return GuardPlan{}, nil, errors.New("hooks must be an object")
	}
	gv, present := hooks[guardEvent]
	if !present {
		gv = []any{}
	}
	groups, ok := gv.([]any)
	if !ok {
		return GuardPlan{}, nil, fmt.Errorf("hooks.%s must be an array", guardEvent)
	}
	previous, err := findGuard(groups, command)
	if err != nil {
		return GuardPlan{}, nil, err
	}
	policy := desired
	if policy == PolicyNone && previous != nil {
		policy = previous.policy
	}
	if policy == PolicyNone {
		policy = PolicyLegacy
	}
	if previous != nil && previous.policy == policy {
		return GuardPlan{previous: previous, target: *previous}, nil, nil
	}
	target := guardSlot{index: len(groups), policy: policy}
	if previous != nil {
		groups[previous.index] = map[string]any{"hooks": []any{}}
	}
	hooks[guardEvent] = append(groups, policy.group(command))
	out, err := encodeJSON(doc, true)
	if err != nil {
		return GuardPlan{}, nil, err
	}
	return GuardPlan{previous: previous, target: target}, &out, nil
}

func (p GuardPlan) TrustConfig(config, hooksPath, command string) (string, bool, error) {
	return TrustEdit(config, GuardStateKey(hooksPath, p.target.index), GuardTrustHash(command, p.target.policy))
}

func (p GuardPlan) CommitHooks(hooks, command string) (string, bool, error) {
	current, merged, err := GuardPlanInstall(hooks, command, p.target.policy)
	if err != nil {
		return "", false, err
	}
	if !current.equal(p) {
		return "", false, errors.New("hook positions changed during install")
	}
	if merged == nil {
		return "", false, nil
	}
	return *merged, true, nil
}

func VerifyGuardInstall(s GuardStatus) error {
	if s.Trust != StopTrusted || s.PolicyChangeAvailable {
		return errors.New("codex kill guard is not trusted after the write (check config.toml for a conflicting entry)")
	}
	return nil
}

func FailurePolicyFromVersion(version string) FailurePolicy {
	parts, ok := rstime.ParseVersion(version)
	if !ok || len(parts) < 3 {
		return PolicyNone
	}
	if parts[0] > 0 || parts[1] >= 173 {
		return PolicyBlock
	}
	return PolicyLegacy
}
