package triageledger

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

type Verdict string

const (
	VerdictGuard      Verdict = "guard"
	VerdictAdopt      Verdict = "adopt"
	VerdictUpgradeArg Verdict = "upgrade-arg"
	VerdictNone       Verdict = "none"
)

func (v *Verdict) UnmarshalJSON(raw []byte) error {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return err
	}
	switch Verdict(s) {
	case VerdictGuard, VerdictAdopt, VerdictUpgradeArg, VerdictNone:
		*v = Verdict(s)
		return nil
	}
	return fmt.Errorf("unknown variant `%s`, expected one of `guard`, `adopt`, `upgrade-arg`, `none`", s)
}

type EntryVerdict struct {
	EntryID string  `json:"entry_id"`
	Verdict Verdict `json:"verdict"`
	Reason  string  `json:"reason" serde:"default"`
	Module  string  `json:"module" serde:"default"`
}

type Proposal struct {
	EntryIDs    []string `json:"entry_ids"`
	Verdict     *Verdict `json:"verdict"`
	Title       string   `json:"title"`
	Goal        string   `json:"goal"`
	Suggestion  string   `json:"suggestion"`
	Acceptance  string   `json:"acceptance"`
	DuplicateOf *int64   `json:"duplicate_of"`
}

type Submission struct {
	Kind        string         `json:"kind"`
	Version     string         `json:"version"`
	Verdicts    []EntryVerdict `json:"verdicts"`
	Issues      []Proposal     `json:"issues" serde:"default"`
	DispatchGen *int64         `json:"dispatch_gen"`
}

const (
	maxTitle = 160
	maxText  = 4000
)

func checkText(field, s string, limit int, singleLine bool, errs *[]string) {
	t := strings.TrimSpace(s)
	if t == "" {
		*errs = append(*errs, fmt.Sprintf("issue 提案的 %s 不能是空的", field))
	} else if utf8.RuneCountInString(t) > limit {
		*errs = append(*errs, fmt.Sprintf("issue 提案的 %s 超過 %d 字", field, limit))
	}
	if singleLine && strings.Contains(t, "\n") {
		*errs = append(*errs, fmt.Sprintf("issue 提案的 %s 只能一行", field))
	}
	if strings.Contains(t, "<!--") || strings.Contains(t, markerPrefix) {
		*errs = append(*errs, fmt.Sprintf("issue 提案的 %s 不能含 `<!--` 或 `%s`（去重標記由 daemon 產生）", field, markerPrefix))
	}
}

func Validate(sub Submission, entries []Entry) ([]EntryVerdict, []StoredProposal, []string) {
	var errs []string
	judged := map[string]bool{}
	for _, e := range entries {
		if e.Bucket != BucketDropped {
			judged[e.ID] = true
		}
	}
	byID := map[string]EntryVerdict{}
	for _, v := range sub.Verdicts {
		if !judged[v.EntryID] {
			errs = append(errs, fmt.Sprintf("verdict 的 entry_id `%s` 不是這一版的 kept／unmatched entry", v.EntryID))
			continue
		}
		if _, dup := byID[v.EntryID]; dup {
			errs = append(errs, fmt.Sprintf("entry `%s` 有多個 verdict", v.EntryID))
		}
		byID[v.EntryID] = v
	}
	var missing []string
	for id := range judged {
		if _, ok := byID[id]; !ok {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		errs = append(errs, "這些 kept／unmatched entry 沒有 verdict："+strings.Join(missing, "、"))
	}

	used := map[string]bool{}
	proposals := []StoredProposal{}
	for i, p := range sub.Issues {
		n := i + 1
		if len(p.EntryIDs) == 0 {
			errs = append(errs, fmt.Sprintf("issue 提案 %d 沒有 entry_ids", n))
			continue
		}
		anyGuard, ok := false, true
		for _, id := range p.EntryIDs {
			v, known := byID[id]
			switch {
			case known && (v.Verdict == VerdictGuard || v.Verdict == VerdictAdopt):
				anyGuard = anyGuard || v.Verdict == VerdictGuard
			case known:
				errs = append(errs, fmt.Sprintf("issue 提案 %d 引用的 entry `%s` verdict 不是 guard／adopt（只有這兩種會變成 issue）", n, id))
				ok = false
			default:
				errs = append(errs, fmt.Sprintf("issue 提案 %d 引用了不存在的 entry `%s`", n, id))
				ok = false
			}
			if used[id] {
				errs = append(errs, fmt.Sprintf("entry `%s` 出現在多個 issue 提案（同一原因請合併成一張）", id))
				ok = false
			}
			used[id] = true
		}
		triage := VerdictAdopt
		if anyGuard {
			triage = VerdictGuard
		}
		if p.Verdict != nil && *p.Verdict != triage {
			errs = append(errs, fmt.Sprintf("issue 提案 %d 的 verdict 與 entry verdict 不一致（應為 %s）", n, triage))
			ok = false
		}
		if p.DuplicateOf != nil && *p.DuplicateOf <= 0 {
			errs = append(errs, fmt.Sprintf("issue 提案 %d 的 duplicate_of 必須是正整數", n))
			ok = false
		}
		checkText("title", p.Title, maxTitle, true, &errs)
		checkText("goal", p.Goal, maxText, false, &errs)
		checkText("suggestion", p.Suggestion, maxText, false, &errs)
		checkText("acceptance", p.Acceptance, maxText, false, &errs)
		if ok {
			proposals = append(proposals, StoredProposal{
				EntryIDs:    append([]string{}, p.EntryIDs...),
				Triage:      string(triage),
				Title:       strings.TrimSpace(p.Title),
				Goal:        strings.TrimSpace(p.Goal),
				Suggestion:  strings.TrimSpace(p.Suggestion),
				Acceptance:  strings.TrimSpace(p.Acceptance),
				DuplicateOf: p.DuplicateOf,
			})
		}
	}
	if len(errs) > 0 {
		return nil, nil, errs
	}
	ordered := []EntryVerdict{}
	for _, e := range entries {
		if v, ok := byID[e.ID]; ok {
			ordered = append(ordered, v)
		}
	}
	return ordered, proposals, nil
}

func VerdictsOf(row Row) []EntryVerdict {
	var doc struct {
		Verdicts json.RawMessage `json:"verdicts"`
	}
	var out []EntryVerdict
	if len(row.Verdicts) == 0 || json.Unmarshal(row.Verdicts, &doc) != nil || serdejson.Unmarshal(doc.Verdicts, &out) != nil {
		return nil
	}
	return out
}
