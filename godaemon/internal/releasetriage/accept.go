package releasetriage

import (
	"context"
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

func invalidVerdicts(problems []string) error {
	return &ports.LcError{Kind: ports.LcBadValue, Body: map[string]any{"error": "invalid_verdicts", "problems": problems}}
}

func (s *Service) AcceptSubmission(ctx context.Context, sub triageledger.Submission, version string, row triageledger.Row, cas *triageledger.Binding) (map[string]any, error) {
	verdicts, proposals, problems := triageledger.Validate(sub, row.Entries)
	if len(problems) > 0 {
		return nil, invalidVerdicts(problems)
	}
	var dups []int64
	for _, p := range proposals {
		if p.DuplicateOf != nil {
			dups = append(dups, *p.DuplicateOf)
		}
	}
	if len(dups) > 0 {
		known, err := triageledger.IssueNumbers(ctx, s.Store)
		if err != nil {
			return nil, upstream(err)
		}
		for _, d := range dups {
			if !known[d] {
				problems = append(problems, fmt.Sprintf("duplicate_of #%d 不是帳本裡任何一張 release-triage issue（只能指向 `agm release-triage show` 看得到的 issue）", d))
			}
		}
		if len(problems) > 0 {
			return nil, invalidVerdicts(problems)
		}
	}
	next := triageledger.StatusJudged
	if len(proposals) == 0 {
		next = triageledger.StatusEmpty
	}
	stored := map[string]any{"submitted_at": triageledger.NowTS(), "verdicts": verdicts, "issues": proposals}
	saved, err := triageledger.SaveVerdicts(ctx, s.Store, sub.Kind, version, stored, next, cas)
	if err != nil {
		return nil, upstream(err)
	}
	if !saved {
		return nil, ports.NewLcConflict("not_awaiting_verdict", map[string]any{"message": "狀態在驗證期間變了"})
	}
	cfg, err := s.Cfg()
	if err != nil {
		return nil, err
	}
	var publish any
	if next == triageledger.StatusJudged && cfg.ReleaseTriage.Publish {
		outcome, err := s.PublishVersion(ctx, cfg.ReleaseTriage, sub.Kind, version)
		if err != nil {
			return nil, upstream(err)
		}
		s.hintAfterPublish(ctx, row.Issues, sub.Kind, version)
		publish = outcome.JSON()
	}
	after, err := triageledger.Get(ctx, s.Store, sub.Kind, version)
	if err != nil {
		return nil, upstream(err)
	}
	var status any
	if after != nil {
		status = after.Status
	}
	return map[string]any{
		"kind": sub.Kind, "version": version, "status": status,
		"verdicts": len(verdicts), "issues_proposed": len(proposals),
		"publish_enabled": cfg.ReleaseTriage.Publish, "publish": publish,
	}, nil
}

func (s *Service) PublishJudged(ctx context.Context, kind, version *string) (map[string]any, error) {
	cfg, err := s.Cfg()
	if err != nil {
		return nil, err
	}
	rows, err := triageledger.Rows(ctx, s.Store, kind, version)
	if err != nil {
		return nil, upstream(err)
	}
	results := []any{}
	for _, r := range rows {
		if r.Status != triageledger.StatusJudged {
			continue
		}
		outcome, err := s.PublishVersion(ctx, cfg.ReleaseTriage, r.Kind, r.Version)
		if err != nil {
			return nil, upstream(err)
		}
		s.hintAfterPublish(ctx, r.Issues, r.Kind, r.Version)
		results = append(results, map[string]any{"kind": r.Kind, "version": r.Version, "result": outcome.JSON()})
	}
	return map[string]any{"publish_enabled": cfg.ReleaseTriage.Publish, "results": results}, nil
}

func (s *Service) DryRun(ctx context.Context, kind, version *string) (map[string]any, error) {
	cfg, err := s.Cfg()
	if err != nil {
		return nil, err
	}
	out, err := s.Preflight(ctx, cfg.ReleaseTriage, kind, version)
	if err != nil {
		return nil, upstream(err)
	}
	return out, nil
}
