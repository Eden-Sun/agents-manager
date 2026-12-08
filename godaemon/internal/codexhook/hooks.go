package codexhook

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"

	"github.com/BurntSushi/toml"
)

const (
	stopTrustEvent  = "stop"
	hookTimeoutSecs = "5"
)

type observeEvent struct {
	name string
	key  string
}

var observeEvents = [...]observeEvent{
	{name: "SessionStart", key: "session_start"},
	{name: "UserPromptSubmit", key: "user_prompt_submit"},
}

type HooksMergeOutcome struct {
	MergedJSON *string
	GroupIndex int
}

type StopHookStatus string

const (
	StopNotInstalled StopHookStatus = "not_installed"
	StopUntrusted    StopHookStatus = "untrusted"
	StopHashMismatch StopHookStatus = "hash_mismatch"
	StopTrusted      StopHookStatus = "trusted"
)

type ObservedSlot struct {
	Event string
	Index int
}

func canonicalGroup(command string) map[string]any {
	return map[string]any{
		"hooks": []any{
			map[string]any{
				"type":    "command",
				"command": command,
				"timeout": json.Number(hookTimeoutSecs),
			},
		},
	}
}

func parseDoc(text string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("trailing data after JSON value")
	}
	return v, nil
}

func encodeJSON(v any, indent bool) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if indent {
		enc.SetIndent("", "  ")
	}
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

func groupHasCommand(group any, command string) bool {
	g, ok := group.(map[string]any)
	if !ok {
		return false
	}
	hs, ok := g["hooks"].([]any)
	if !ok {
		return false
	}
	for _, h := range hs {
		hm, ok := h.(map[string]any)
		if !ok {
			continue
		}
		if c, ok := hm["command"].(string); ok && c == command {
			return true
		}
	}
	return false
}

func MergeHooksJSON(existing, command string) (HooksMergeOutcome, error) {
	expected := canonicalGroup(command)
	if strings.TrimSpace(existing) == "" {
		return written(map[string]any{"hooks": map[string]any{"Stop": []any{expected}}}, 0)
	}
	parsed, err := parseDoc(existing)
	if err != nil {
		return HooksMergeOutcome{}, errors.New("invalid JSON in hooks.json")
	}
	root, ok := parsed.(map[string]any)
	if !ok {
		return HooksMergeOutcome{}, errors.New("hooks.json root must be a JSON object")
	}
	hooksVal, present := root["hooks"]
	if !present {
		root["hooks"] = map[string]any{"Stop": []any{expected}}
		return written(root, 0)
	}
	hooks, ok := hooksVal.(map[string]any)
	if !ok {
		return HooksMergeOutcome{}, errors.New("hooks.json 'hooks' property must be an object")
	}
	stopVal, present := hooks["Stop"]
	if !present {
		hooks["Stop"] = []any{expected}
		return written(root, 0)
	}
	stop, ok := stopVal.([]any)
	if !ok {
		return HooksMergeOutcome{}, errors.New("hooks.json hooks.Stop must be an array")
	}
	matched := -1
	for idx, group := range stop {
		if !groupHasCommand(group, command) {
			continue
		}
		if matched >= 0 {
			return HooksMergeOutcome{}, fmt.Errorf("ambiguous match: multiple Stop groups with command %q", command)
		}
		if !reflect.DeepEqual(group, expected) {
			return HooksMergeOutcome{}, fmt.Errorf("existing Stop group with command %q has non-canonical shape or extra fields", command)
		}
		matched = idx
	}
	if matched >= 0 {
		return HooksMergeOutcome{GroupIndex: matched}, nil
	}
	hooks["Stop"] = append(stop, expected)
	return written(root, len(stop))
}

func written(doc any, index int) (HooksMergeOutcome, error) {
	out, err := encodeJSON(doc, true)
	if err != nil {
		return HooksMergeOutcome{}, err
	}
	return HooksMergeOutcome{MergedJSON: &out, GroupIndex: index}, nil
}

func TrustHash(eventName, command string) string {
	identity := map[string]any{
		"event_name": eventName,
		"hooks": []any{
			map[string]any{
				"async":   false,
				"command": command,
				"timeout": 5,
				"type":    "command",
			},
		},
	}
	text, err := encodeJSON(identity, false)
	if err != nil {
		text = ""
	}
	sum := sha256.Sum256([]byte(text))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func StateKey(hooksPath, event string, index int) string {
	return fmt.Sprintf("%s:%s:%d:0", hooksPath, event, index)
}

func RecordedTrustedHash(configText, key string) (string, bool) {
	var doc map[string]any
	if _, err := toml.Decode(configText, &doc); err != nil {
		return "", false
	}
	hooks, ok := doc["hooks"].(map[string]any)
	if !ok {
		return "", false
	}
	state, ok := hooks["state"].(map[string]any)
	if !ok {
		return "", false
	}
	entry, ok := state[key].(map[string]any)
	if !ok {
		return "", false
	}
	h, ok := entry["trusted_hash"].(string)
	return h, ok
}

func StopHookStatusIn(hooksText, configText, hooksPath, command string) (StopHookStatus, int, error) {
	merged, err := MergeHooksJSON(hooksText, command)
	if err != nil {
		return "", -1, err
	}
	if merged.MergedJSON != nil {
		return StopNotInstalled, -1, nil
	}
	recorded, ok := RecordedTrustedHash(configText, StateKey(hooksPath, stopTrustEvent, merged.GroupIndex))
	switch {
	case !ok:
		return StopUntrusted, merged.GroupIndex, nil
	case recorded == TrustHash(stopTrustEvent, command):
		return StopTrusted, merged.GroupIndex, nil
	default:
		return StopHashMismatch, merged.GroupIndex, nil
	}
}

func ObservationMerge(existing, command string) (string, []int, error) {
	var doc map[string]any
	if strings.TrimSpace(existing) == "" {
		doc = map[string]any{}
	} else {
		parsed, err := parseDoc(existing)
		if err != nil {
			return "", nil, err
		}
		m, ok := parsed.(map[string]any)
		if !ok {
			return "", nil, errors.New("hooks.json root must be an object")
		}
		doc = m
	}
	hooks, ok := doc["hooks"].(map[string]any)
	if !ok {
		if _, present := doc["hooks"]; present {
			return "", nil, errors.New("hooks must be an object")
		}
		hooks = map[string]any{}
		doc["hooks"] = hooks
	}
	expected := canonicalGroup(command)
	positions := make([]int, 0, len(observeEvents))
	for _, ev := range observeEvents {
		groups, present := hooks[ev.name]
		if !present {
			groups = []any{}
		}
		arr, ok := groups.([]any)
		if !ok {
			return "", nil, fmt.Errorf("hooks.%s must be an array", ev.name)
		}
		var matches []int
		for i, group := range arr {
			if groupHasCommand(group, command) {
				matches = append(matches, i)
			}
		}
		index := 0
		switch {
		case len(matches) == 0:
			arr = append(arr, expected)
			index = len(arr) - 1
		case len(matches) == 1 && reflect.DeepEqual(arr[matches[0]], expected):
			index = matches[0]
		default:
			return "", nil, fmt.Errorf("ambiguous or modified %s handler", ev.name)
		}
		hooks[ev.name] = arr
		positions = append(positions, index)
	}
	out, err := encodeJSON(doc, true)
	if err != nil {
		return "", nil, err
	}
	return out, positions, nil
}

func ObservationRemove(existing, command string) (string, []ObservedSlot, error) {
	if strings.TrimSpace(existing) == "" {
		return "", nil, nil
	}
	parsed, err := parseDoc(existing)
	if err != nil {
		return "", nil, err
	}
	doc, ok := parsed.(map[string]any)
	if !ok {
		return "", nil, nil
	}
	hooks, ok := doc["hooks"].(map[string]any)
	if !ok {
		return "", nil, nil
	}
	expected := canonicalGroup(command)
	var found []ObservedSlot
	for _, ev := range observeEvents {
		value, present := hooks[ev.name]
		if !present {
			continue
		}
		arr, ok := value.([]any)
		if !ok {
			return "", nil, fmt.Errorf("hooks.%s must be an array", ev.name)
		}
		var matches []int
		for i, group := range arr {
			if groupHasCommand(group, command) {
				matches = append(matches, i)
			}
		}
		switch {
		case len(matches) == 0:
		case len(matches) == 1 && reflect.DeepEqual(arr[matches[0]], expected):
			i := matches[0]
			found = append(found, ObservedSlot{Event: ev.key, Index: i})
			if i+1 == len(arr) {
				arr = arr[:i]
			} else {
				arr[i].(map[string]any)["hooks"] = []any{}
			}
			hooks[ev.name] = arr
		default:
			return "", nil, fmt.Errorf("ambiguous or modified %s handler", ev.name)
		}
	}
	if len(found) == 0 {
		return "", nil, nil
	}
	out, err := encodeJSON(doc, true)
	if err != nil {
		return "", nil, err
	}
	return out, found, nil
}

func ObservationExistingTrust(hooksText, configText, hooksPath, command string, positions []int) error {
	parsed, err := parseDoc(hooksText)
	if err != nil {
		return err
	}
	root, _ := parsed.(map[string]any)
	hooks, _ := root["hooks"].(map[string]any)
	expected := canonicalGroup(command)
	for i, ev := range observeEvents {
		if i >= len(positions) {
			break
		}
		arr, _ := hooks[ev.name].([]any)
		index := positions[i]
		if index >= len(arr) || !reflect.DeepEqual(arr[index], expected) {
			continue
		}
		recorded, ok := RecordedTrustedHash(configText, StateKey(hooksPath, ev.key, index))
		if !ok || recorded != TrustHash(ev.key, command) {
			return fmt.Errorf("existing %s hook is not trusted", ev.key)
		}
	}
	return nil
}
