package config

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	RuleUseFirst   = "first"
	RuleUseNormal  = "normal"
	RuleUseSparing = "sparing"
	RuleUseNever   = "never"

	PoolMain      = "main"
	PoolClaudeGPT = "claude_gpt"
	PoolColdPre   = "cold:"

	MaxExecutorRules      = 200
	maxRuleText           = 2000
	maxRuleModels         = 16
	maxRuleNotUnderstood  = 32
	maxRuleNotUnderstoodR = 200
	maxRuleNearResetHours = 168
)

type ExecutorRuleCfg struct {
	Key      string             `toml:"key" json:"key"`
	Pool     string             `toml:"pool" json:"pool"`
	Model    string             `toml:"model,omitempty" json:"model,omitempty"`
	Text     string             `toml:"text,omitempty" json:"text"`
	Fields   ExecutorRuleFields `toml:"fields" json:"fields"`
	TextHash string             `toml:"text_hash,omitempty" json:"text_hash,omitempty"`
	Edited   []string           `toml:"edited,omitempty" json:"edited"`
}

type ExecutorRuleFields struct {
	Use            string             `toml:"use,omitempty" json:"use,omitempty" serde:"default"`
	ReservePct     uint32             `toml:"reserve_pct,omitempty" json:"reserve_pct,omitempty" serde:"default"`
	NearReset      *ExecutorNearReset `toml:"near_reset,omitempty" json:"near_reset,omitempty" serde:"default"`
	DenyModels     []string           `toml:"deny_models,omitempty" json:"deny_models,omitempty" serde:"default"`
	PreferModel    string             `toml:"prefer_model,omitempty" json:"prefer_model,omitempty" serde:"default"`
	SmallTasksOnly bool               `toml:"small_tasks_only,omitempty" json:"small_tasks_only,omitempty" serde:"default"`
	NotUnderstood  []string           `toml:"not_understood,omitempty" json:"not_understood,omitempty" serde:"default"`
}

type ExecutorNearReset struct {
	Hours      uint32 `toml:"hours" json:"hours" serde:"default"`
	MinLeftPct uint32 `toml:"min_left_pct,omitempty" json:"min_left_pct,omitempty" serde:"default"`
	Model      string `toml:"model,omitempty" json:"model,omitempty" serde:"default"`
}

var RuleFieldNames = []string{"use", "reserve_pct", "near_reset", "deny_models", "prefer_model", "small_tasks_only"}

var ruleModelRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:\[\]-]{0,79}$`)

func validRulePool(p string) bool {
	if p == PoolMain || p == PoolClaudeGPT {
		return true
	}
	m, ok := strings.CutPrefix(p, PoolColdPre)
	return ok && ruleModelRe.MatchString(m)
}

func optionalRuleModel(m string) bool { return m == "" || ruleModelRe.MatchString(m) }

func (r ExecutorRuleCfg) Validate() error {
	if strings.TrimSpace(r.Key) == "" {
		return errors.New("executor rule: key is empty")
	}
	if !validRulePool(r.Pool) {
		return fmt.Errorf("executor rule %s: unknown pool %q", r.Key, r.Pool)
	}
	if !optionalRuleModel(r.Model) {
		return fmt.Errorf("executor rule %s: bad model %q", r.Key, r.Model)
	}
	if utf8.RuneCountInString(r.Text) > maxRuleText {
		return fmt.Errorf("executor rule %s: text is over %d characters", r.Key, maxRuleText)
	}
	for _, name := range r.Edited {
		if !slices.Contains(RuleFieldNames, name) {
			return fmt.Errorf("executor rule %s: unknown edited field %q", r.Key, name)
		}
	}
	if err := r.Fields.Validate(); err != nil {
		return fmt.Errorf("executor rule %s: %w", r.Key, err)
	}
	return nil
}

func (f ExecutorRuleFields) Validate() error {
	switch f.Use {
	case "", RuleUseFirst, RuleUseNormal, RuleUseSparing, RuleUseNever:
	default:
		return fmt.Errorf("unknown use %q", f.Use)
	}
	if f.ReservePct > 100 {
		return errors.New("reserve_pct is over 100")
	}
	if n := f.NearReset; n != nil {
		if n.Hours < 1 || n.Hours > maxRuleNearResetHours {
			return fmt.Errorf("near_reset.hours must be 1 to %d", maxRuleNearResetHours)
		}
		if n.MinLeftPct > 100 {
			return errors.New("near_reset.min_left_pct is over 100")
		}
		if !optionalRuleModel(n.Model) {
			return fmt.Errorf("bad near_reset.model %q", n.Model)
		}
	}
	if len(f.DenyModels) > maxRuleModels {
		return errors.New("too many deny_models")
	}
	for _, m := range f.DenyModels {
		if !ruleModelRe.MatchString(m) {
			return fmt.Errorf("bad deny_models entry %q", m)
		}
	}
	if !optionalRuleModel(f.PreferModel) {
		return fmt.Errorf("bad prefer_model %q", f.PreferModel)
	}
	if len(f.NotUnderstood) > maxRuleNotUnderstood {
		return errors.New("too many not_understood entries")
	}
	for _, s := range f.NotUnderstood {
		if utf8.RuneCountInString(s) > maxRuleNotUnderstoodR {
			return errors.New("not_understood entry is too long")
		}
	}
	return nil
}

const (
	PickRuleUse         = "use"
	PickRuleState       = "state"
	PickRuleQuotaPace   = "quota_pace"
	PickRulePreferModel = "prefer_model"
	PickRuleNearReset   = "near_reset"
	PickRuleQueue       = "queue"
)

var PickRuleNames = []string{PickRuleUse, PickRuleState, PickRuleQuotaPace, PickRulePreferModel, PickRuleNearReset, PickRuleQueue}

var PickRuleMeanings = map[string]string{
	PickRuleUse:         "accounts marked first, then normal, then sparing (sparing last)",
	PickRuleState:       "idle bots first, then stopped, then busy",
	PickRuleQuotaPace:   "most quota left per hour until reset first",
	PickRulePreferModel: "the account's preferred model first",
	PickRuleNearReset:   "accounts about to reset that still have quota first; when this name is not listed, such accounts are lifted to first as before, and when it is listed they count only at their own place",
	PickRuleQueue:       "shorter queue first; compared only when listed",
}

func ValidatePickRuleOrder(order []string) error {
	seen := map[string]bool{}
	for _, name := range order {
		if !slices.Contains(PickRuleNames, name) {
			return fmt.Errorf("unknown pick rule %q; allowed: %s", name, strings.Join(PickRuleNames, ", "))
		}
		if seen[name] {
			return fmt.Errorf("pick rule %q is listed twice", name)
		}
		seen[name] = true
	}
	return nil
}

func ValidateExecutorRules(rules []ExecutorRuleCfg) error {
	if len(rules) > MaxExecutorRules {
		return fmt.Errorf("over %d executor rules", MaxExecutorRules)
	}
	seen := map[[3]string]bool{}
	for _, r := range rules {
		if err := r.Validate(); err != nil {
			return err
		}
		k := [3]string{r.Key, r.Pool, r.Model}
		if seen[k] {
			return fmt.Errorf("duplicate executor rule for %s %s %s", r.Key, r.Pool, r.Model)
		}
		seen[k] = true
	}
	return nil
}
