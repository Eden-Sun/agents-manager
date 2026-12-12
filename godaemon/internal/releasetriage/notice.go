package releasetriage

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

const (
	recentIssues     = 30
	noticeUpgradeMax = 5
	noticeEntryChars = 110
)

func proposalOf(proposals []triageledger.StoredProposal, r triageledger.IssueRef) *triageledger.StoredProposal {
	i := slices.IndexFunc(proposals, func(p triageledger.StoredProposal) bool { return slices.Equal(p.EntryIDs, r.EntryIDs) })
	if i < 0 {
		i = slices.IndexFunc(proposals, func(p triageledger.StoredProposal) bool { return already(p, []triageledger.IssueRef{r}) })
	}
	if i < 0 {
		return nil
	}
	return &proposals[i]
}

func (s *Service) recentIssueLines(ctx context.Context) []string {
	rows, err := triageledger.Rows(ctx, s.Store, nil, nil)
	if err != nil {
		return nil
	}
	type line struct{ at, text string }
	var all []line
	for _, row := range rows {
		proposals := triageledger.ProposalsOf(row)
		for _, r := range row.Issues {
			if r.Comment || r.Number <= 0 {
				continue
			}
			title := fmt.Sprintf("%s %s（標題不明）", row.Kind, row.Version)
			if p := proposalOf(proposals, r); p != nil {
				title = triageledger.Title(row.Kind, row.Version, *p)
			}
			all = append(all, line{at: r.Created, text: fmt.Sprintf("#%d %s", r.Number, strings.ReplaceAll(title, "\n", " "))})
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].at > all[j].at })
	var out []string
	for _, l := range all[:min(len(all), recentIssues)] {
		out = append(out, l.text)
	}
	return out
}

func clip(s string, limit int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit]) + "…"
}

type JudgedVersion struct {
	Version      string
	Status       string
	Issues       []string
	UpgradeArgs  []string
	GuardAdopt   int
	PublishError *string
}

func (j JudgedVersion) payload() map[string]any {
	return map[string]any{
		"version": j.Version, "status": j.Status, "issues": j.Issues, "upgrade_args": j.UpgradeArgs,
		"guard_adopt": j.GuardAdopt, "publish_error": j.PublishError,
	}
}

func judgedOf(row triageledger.Row) JudgedVersion {
	proposals := triageledger.ProposalsOf(row)
	out := JudgedVersion{Version: row.Version, Status: row.Status, Issues: []string{}, UpgradeArgs: []string{}, PublishError: row.PublishError}
	for _, v := range triageledger.VerdictsOf(row) {
		switch v.Verdict {
		case triageledger.VerdictGuard, triageledger.VerdictAdopt:
			out.GuardAdopt++
		case triageledger.VerdictUpgradeArg:
			text := ""
			if i := slices.IndexFunc(row.Entries, func(e triageledger.Entry) bool { return e.ID == v.EntryID }); i >= 0 {
				text = row.Entries[i].Text
			}
			out.UpgradeArgs = append(out.UpgradeArgs, clip(text, noticeEntryChars)+"（"+clip(v.Reason, noticeEntryChars)+"）")
		case triageledger.VerdictNone:
		}
	}
	for _, r := range row.Issues {
		if r.Number <= 0 {
			continue
		}
		line := fmt.Sprintf("#%d", r.Number)
		if r.Comment {
			line += "（留言）"
		}
		if p := proposalOf(proposals, r); p != nil {
			if title := clip(p.Title, 80); title != "" {
				line += " " + title
			}
		}
		out.Issues = append(out.Issues, line)
	}
	if len(out.Issues) == 0 {
		for _, p := range proposals {
			out.Issues = append(out.Issues, clip(p.Title, 80)+"（尚未開）")
		}
	}
	return out
}

func NoticeText(kind, model string, judged []JudgedVersion, binaryNotes string) string {
	var versions, opened, upgrade, pending []string
	total := 0
	for _, j := range judged {
		versions = append(versions, j.Version)
		opened = append(opened, j.Issues...)
		upgrade = append(upgrade, j.UpgradeArgs...)
		total += j.GuardAdopt
		if j.PublishError != nil {
			pending = append(pending, j.Version+"："+clip(*j.PublishError, 120))
		}
	}
	lines := []string{fmt.Sprintf("上游 %s %s 已分診（daemon 用 Claude API，模型 %s；只讀 changelog 文字，未實測、未查程式碼）。", kind, strings.Join(versions, "、"), model)}
	switch {
	case len(opened) > 0:
		lines = append(lines, "issue："+strings.Join(opened, "；")+"。")
	case total == 0:
		lines = append(lines, "guard／adopt：本次無。")
	default:
		lines = append(lines, fmt.Sprintf("guard／adopt %d 條，issue 提案已記帳本（publish 關閉或待開）。", total))
	}
	if len(upgrade) == 0 {
		lines = append(lines, "upgrade-arg：本次無。")
	} else {
		shown := min(len(upgrade), noticeUpgradeMax)
		more := ""
		if rest := len(upgrade) - shown; rest > 0 {
			more = fmt.Sprintf("（另有 %d 條）", rest)
		}
		lines = append(lines, "upgrade-arg："+strings.Join(upgrade[:shown], "；")+more+"。")
	}
	if len(pending) > 0 {
		lines = append(lines, "開 issue 沒完成，已留在帳本等重試："+strings.Join(pending, "；")+"。")
	}
	if strings.TrimSpace(binaryNotes) != "" {
		lines = append(lines, "binary diff："+clip(binaryNotes, 300))
	}
	return strings.Join(lines, "\n")
}

func (s *Service) pushNotice(ctx context.Context, kind, to, text, model string, judged []JudgedVersion) any {
	key := fmt.Sprintf("agm-release-triage-%s-%s-notice", kind, to)
	versions := make([]any, 0, len(judged))
	for _, j := range judged {
		versions = append(versions, j.payload())
	}
	_, inserted, err := supervisorinbox.PushInbox(ctx, s.Store, key, "release_triage_notice", nil, nil, nil, map[string]any{
		"kind": kind, "to": to, "source": "claude_api", "text": text,
		"action":   "把 text 的結論原樣轉述給使用者（這是 daemon 用 Claude API 做的分診，未實測），轉述完 ack",
		"versions": versions, "model": model,
	})
	if err != nil {
		slog.Warn("could not queue the release-triage notice", "error", err, "kind", kind, "to", to)
		return nil
	}
	if inserted {
		s.Emit("supervisor_changed", map[string]any{"release_triage_notice": key})
	}
	return key
}
