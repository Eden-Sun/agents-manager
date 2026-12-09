package judge

import (
	"context"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

func hasNewIssue(before []triageledger.IssueRef, after triageledger.Row) bool {
	prev := make(map[int64]bool, len(before))
	for _, i := range before {
		prev[i.Number] = true
	}
	for _, i := range after.Issues {
		if !i.Comment && !prev[i.Number] {
			return true
		}
	}
	return false
}

func (c *CollisionSpawner) ScheduleOpened(ctx context.Context, deps CollisionDeps, projectIDs []string, before []triageledger.IssueRef, after triageledger.Row) {
	if !c.cfg(ctx).Enabled || !hasNewIssue(before, after) {
		return
	}
	c.spawn.Go(context.WithoutCancel(ctx), "judge same_work issue", func(bg context.Context) {
		_ = c.svc.CheckOpened(bg, c.cfg(bg), deps, projectIDs, before, after)
	})
}

func (s *Service) CheckOpened(ctx context.Context, cfg Config, deps CollisionDeps, projectIDs []string, before []triageledger.IssueRef, after triageledger.Row) error {
	if !cfg.Enabled {
		return nil
	}
	projects, err := RepoProjects(ctx, s.store, projectIDs)
	if err != nil {
		return err
	}
	for _, cand := range openedCandidates(before, after) {
		for _, pid := range projects {
			c := cand
			c.ProjectID = pid
			if err := s.checkCandidate(ctx, cfg, deps, &c); err != nil {
				return err
			}
		}
	}
	return nil
}

func RepoProjects(ctx context.Context, store *db.CoreStore, wanted []string) ([]string, error) {
	var live []string
	err := store.Read(func(q db.CoreConn) error {
		for _, id := range wanted {
			if containsString(live, id) {
				continue
			}
			p, err := db.ProjectByID(ctx, q, id)
			if err != nil {
				return err
			}
			if p != nil && p.DeletedAt == nil {
				live = append(live, id)
			}
		}
		return nil
	})
	return live, err
}

func openedCandidates(before []triageledger.IssueRef, after triageledger.Row) []Candidate {
	prev := make(map[int64]bool, len(before))
	for _, i := range before {
		prev[i.Number] = true
	}
	proposals := triageledger.ProposalsOf(after)
	var out []Candidate
	for _, iss := range after.Issues {
		if iss.Comment || prev[iss.Number] {
			continue
		}
		var p *triageledger.StoredProposal
		for i := range proposals {
			if triageledger.Marker(after.Kind, after.Version, proposals[i].EntryIDs) == iss.Marker {
				p = &proposals[i]
				break
			}
		}
		if p == nil {
			continue
		}
		title := triageledger.Title(after.Kind, after.Version, *p)
		body := triageledger.RenderBody(after.Kind, after.Version, after.Entries, *p)
		ref := fmt.Sprintf("#%d", iss.Number)
		if numbers := issueNumbers(title + "\n" + body); len(numbers) > 0 {
			ref = "#" + numbers[0]
		}
		key := fmt.Sprintf("issue:%d", iss.Number)
		out = append(out, Candidate{
			Key:       key,
			Title:     titleOf(title),
			Summary:   summarize(body),
			Touches:   pathsOf(body),
			IssueRef:  ref,
			BotID:     key,
			AgentKind: "issue",
		})
	}
	return out
}
