package releasetriage

import (
	"context"
	"slices"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

func (s *Service) Preflight(ctx context.Context, cfg config.ReleaseTriageCfg, kind, version *string) (map[string]any, error) {
	g := s.ghFor(cfg)
	checks, err := readonlyChecks(ctx, g)
	if err != nil {
		return nil, err
	}
	canAsk := checks["gh_auth_ok"] == true && strings.TrimSpace(g.repo) != ""
	known, err := triageledger.IssueNumbers(ctx, s.Store)
	if err != nil {
		return nil, err
	}
	rows, err := triageledger.Rows(ctx, s.Store, kind, version)
	if err != nil {
		return nil, err
	}
	var listed *remote
	var listErr error
	counts := map[planAction]int{}
	versions := []any{}
	for _, row := range rows {
		if row.Status != triageledger.StatusJudged {
			continue
		}
		issues := slices.Clone(row.Issues)
		plans := []any{}
		for _, p := range guardFirst(row) {
			mk := triageledger.Marker(row.Kind, row.Version, p.EntryIDs)
			title := triageledger.Title(row.Kind, row.Version, p)
			plan := map[string]any{
				"marker": mk, "triage": p.Triage, "entry_ids": p.EntryIDs, "title": title,
				"body":   triageledger.RenderBody(row.Kind, row.Version, row.Entries, p),
				"labels": labelsFor(row.Kind, p),
			}
			logged := already(p, issues)
			if canAsk && listed == nil && listErr == nil && !logged {
				r, err := loadRemote(ctx, g)
				switch {
				case err == nil:
					listed = &r
				case fatal(ctx, g, err):
					return nil, err
				default:
					listErr = err
				}
			}
			action := planRemoteUnknown
			var number int64
			switch {
			case logged:
				action = planAlreadyLogged
			case !canAsk:
			case listErr != nil:
				plan["error"] = listErr.Error()
			default:
				found, err := findExisting(ctx, g, *listed, mk, title)
				if err != nil {
					if fatal(ctx, g, err) {
						return nil, err
					}
					plan["error"] = err.Error()
					break
				}
				dupKnown := p.DuplicateOf != nil && (listed.hasNumber(*p.DuplicateOf) || known[*p.DuplicateOf])
				action = decide(p, found, dupKnown)
				switch action {
				case planExisting:
					number = found.number
					plan["number"], plan["url"] = found.number, found.url
				case planComment:
					number = *p.DuplicateOf
					plan["number"] = number
				case planCreate, planAlreadyLogged, planRemoteUnknown:
				}
			}
			if action == planExisting || action.writes() {
				issues = append(issues, triageledger.IssueRef{Marker: mk, EntryIDs: p.EntryIDs, Number: number, Created: triageledger.NowTS(), Comment: action != planCreate})
			}
			counts[action]++
			plan["action"] = string(action)
			plan["writes"] = action.writes()
			if action == planComment {
				plan["body"] = triageledger.RenderComment(row.Kind, row.Version, row.Entries, p)
				delete(plan, "title")
				delete(plan, "labels")
			}
			plans = append(plans, plan)
		}
		versions = append(versions, map[string]any{"kind": row.Kind, "version": row.Version, "proposals": plans})
	}
	if listErr != nil {
		checks["remote_list_error"] = listErr.Error()
	}
	return map[string]any{
		"dry_run": true, "publish_enabled": cfg.Publish, "checks": checks,
		"would_create": counts[planCreate], "would_comment": counts[planComment], "existing": counts[planExisting],
		"blocked_by_caps": 0, "versions": versions,
	}, nil
}
