package releasetriage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

const repoUnset = "[release_triage] repo 沒設定（owner/name）"

type Outcome struct {
	Kind      string
	Created   int
	Commented int
	Existing  int
	Error     string
}

const (
	OutcomeDisabled  = "disabled"
	OutcomePublished = "published"
	OutcomeFailed    = "failed"
)

func (o Outcome) JSON() map[string]any {
	switch o.Kind {
	case OutcomePublished:
		return map[string]any{"outcome": o.Kind, "created": o.Created, "commented": o.Commented, "existing": o.Existing, "skipped": []string{}}
	case OutcomeFailed:
		return map[string]any{"outcome": o.Kind, "error": o.Error}
	}
	return map[string]any{"outcome": o.Kind}
}

func RequiredLabels() []string {
	out := []string{"release-triage"}
	for _, k := range triageledger.Kinds {
		out = append(out, "upstream:"+k)
	}
	return append(out, "triage:guard", "triage:adopt")
}

func field(v any, key string) any {
	m, _ := v.(map[string]any)
	return m[key]
}

func str(v any, key string) string {
	s, _ := field(v, key).(string)
	return s
}

func i64(v any, key string) (int64, bool) {
	n, ok := field(v, key).(json.Number)
	if !ok {
		return 0, false
	}
	x, err := strconv.ParseInt(n.String(), 10, 64)
	return x, err == nil
}

func parseJSON(out, what string, v any) error {
	if err := serdejson.Unmarshal([]byte(strings.TrimSpace(out)), v); err != nil {
		return fmt.Errorf("gh %s 回的不是 JSON：%s", what, strings.TrimPrefix(err.Error(), "serdejson: "))
	}
	return nil
}

func readonlyChecks(ctx context.Context, g gh) (map[string]any, error) {
	_, authErr := g.do(ctx, "auth", "status")
	if authErr != nil && fatal(ctx, g, authErr) {
		return nil, authErr
	}
	out := map[string]any{
		"repo": g.repo, "gh_auth_ok": authErr == nil, "gh_auth_error": nil,
		"repo_ok": false, "repo_error": nil, "viewer_permission": nil,
		"can_write": false, "issues_enabled": nil, "labels_missing": nil,
	}
	if authErr != nil {
		out["gh_auth_error"] = authErr.Error()
		return out, nil
	}
	if strings.TrimSpace(g.repo) == "" {
		out["repo_error"] = repoUnset
		return out, nil
	}
	raw, err := g.do(ctx, "repo", "view", g.repo, "--json", "nameWithOwner,viewerPermission,hasIssuesEnabled")
	var view any
	if err == nil {
		err = parseJSON(raw, "repo view", &view)
	}
	if err != nil {
		if fatal(ctx, g, err) {
			return nil, err
		}
		out["repo_error"] = err.Error()
		return out, nil
	}
	perm := str(view, "viewerPermission")
	out["repo_ok"] = true
	out["can_write"] = slices.Contains([]string{"ADMIN", "MAINTAIN", "WRITE", "TRIAGE"}, perm)
	out["viewer_permission"] = perm
	out["issues_enabled"] = field(view, "hasIssuesEnabled")

	raw, err = g.do(ctx, "label", "list", "--repo", g.repo, "--json", "name", "-L", "200")
	var list []any
	if err == nil {
		err = parseJSON(raw, "label list", &list)
	}
	if err != nil {
		if fatal(ctx, g, err) {
			return nil, err
		}
		out["repo_error"] = err.Error()
		return out, nil
	}
	have := map[string]bool{}
	for _, l := range list {
		if name, ok := field(l, "name").(string); ok {
			have[name] = true
		}
	}
	missing := []string{}
	for _, l := range RequiredLabels() {
		if !have[l] {
			missing = append(missing, l)
		}
	}
	out["labels_missing"] = missing
	return out, nil
}

func (s *Service) HealthProbe(ctx context.Context) (json.RawMessage, bool, error) {
	cfg, err := s.Config()
	if err != nil {
		return nil, false, err
	}
	if !cfg.ReleaseTriage.Publish {
		return nil, false, nil
	}
	checks, err := readonlyChecks(ctx, s.ghFor(cfg.ReleaseTriage))
	if err != nil {
		return nil, false, err
	}
	raw, err := serdejson.MarshalSorted(checks)
	if err != nil {
		return nil, false, err
	}
	return raw, true, nil
}

func numberFromURL(url string) (int64, bool) {
	last := strings.TrimSpace(lastLine(url))
	n, err := strconv.ParseInt(last[strings.LastIndex(last, "/")+1:], 10, 64)
	return n, err == nil
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	return strings.TrimSuffix(s[strings.LastIndex(s, "\n")+1:], "\r")
}

func already(p triageledger.StoredProposal, issues []triageledger.IssueRef) bool {
	for _, i := range issues {
		for _, id := range i.EntryIDs {
			if slices.Contains(p.EntryIDs, id) {
				return true
			}
		}
	}
	return false
}

func guardFirst(row triageledger.Row) []triageledger.StoredProposal {
	out := slices.Clone(triageledger.ProposalsOf(row))
	sort.SliceStable(out, func(i, j int) bool { return out[i].Triage == "guard" && out[j].Triage != "guard" })
	return out
}

type planAction string

const (
	planCreate        planAction = "create"
	planComment       planAction = "comment"
	planExisting      planAction = "existing"
	planAlreadyLogged planAction = "already_logged"
	planRemoteUnknown planAction = "remote_unknown"
)

func (a planAction) writes() bool { return a == planCreate || a == planComment }

func decide(p triageledger.StoredProposal, found *remoteHit, dupKnown bool) planAction {
	switch {
	case found != nil:
		return planExisting
	case p.DuplicateOf != nil && dupKnown:
		return planComment
	}
	return planCreate
}

type remoteHit struct {
	number int64
	url    string
}

func pick(v any) *remoteHit {
	n, ok := i64(v, "number")
	url, isStr := field(v, "url").(string)
	if !ok || !isStr {
		return nil
	}
	return &remoteHit{number: n, url: url}
}

type remote struct{ listed []any }

func loadRemote(ctx context.Context, g gh) (remote, error) {
	raw, err := g.do(ctx, "issue", "list", "--repo", g.repo, "--state", "all", "--label", "release-triage", "--json", "number,url,title,body", "-L", "200")
	if err != nil {
		return remote{}, err
	}
	var listed []any
	if err := parseJSON(raw, "issue list", &listed); err != nil {
		return remote{}, err
	}
	return remote{listed: listed}, nil
}

func (r remote) hasNumber(n int64) bool {
	for _, v := range r.listed {
		if got, ok := i64(v, "number"); ok && got == n {
			return true
		}
	}
	return false
}

func markerNeedle(mk string) string { return "release-triage: " + mk + " -->" }

func (r remote) find(mk, title string) *remoteHit {
	for _, v := range r.listed {
		if strings.Contains(str(v, "body"), markerNeedle(mk)) {
			return pick(v)
		}
	}
	return findByTitle(r.listed, title)
}

func findByTitle(listed []any, title string) *remoteHit {
	for _, v := range listed {
		if got, ok := field(v, "title").(string); ok && got == title && !triageledger.HasMarkerPrefix(str(v, "body")) {
			return pick(v)
		}
	}
	return nil
}

func findExisting(ctx context.Context, g gh, r remote, mk, title string) (*remoteHit, error) {
	if hit := r.find(mk, title); hit != nil {
		return hit, nil
	}
	raw, err := g.do(ctx, "issue", "list", "--repo", g.repo, "--state", "all", "--search", "release-triage: "+mk+" in:body", "--json", "number,url,body", "-L", "20")
	if err != nil {
		return nil, err
	}
	var listed []any
	if err := parseJSON(raw, "issue list", &listed); err != nil {
		return nil, err
	}
	for _, v := range listed {
		if strings.Contains(str(v, "body"), markerNeedle(mk)) {
			return pick(v), nil
		}
	}
	return nil, nil
}

func findUnloggedCreateByTitle(ctx context.Context, g gh, expected string) (*remoteHit, error) {
	prefix := expected
	if head, _, ok := strings.Cut(expected, ":"); ok {
		prefix = strings.TrimSpace(head)
	}
	raw, err := g.do(ctx, "issue", "list", "--repo", g.repo, "--state", "all", "--search", `in:title "`+prefix+`"`, "--json", "number,url,title,body", "-L", "20")
	if err != nil {
		return nil, err
	}
	var listed []any
	if err := parseJSON(raw, "issue list", &listed); err != nil {
		return nil, err
	}
	return findByTitle(listed, expected), nil
}

func commentMarkerExists(ctx context.Context, g gh, number int64, mk string) (bool, error) {
	raw, err := g.do(ctx, "api", "--paginate", fmt.Sprintf("repos/%s/issues/%d/comments", g.repo, number))
	if err != nil {
		return false, err
	}
	return strings.Contains(raw, markerNeedle(mk)), nil
}

type confirmedCreate struct {
	kind, version string
	issue         triageledger.IssueRef
}

func (s *Service) confirmedUnloggedCreates(ctx context.Context, g gh, r remote) ([]confirmedCreate, error) {
	rows, err := triageledger.Rows(ctx, s.Store, nil, nil)
	if err != nil {
		return nil, err
	}
	logged := map[string]bool{}
	for _, row := range rows {
		for _, i := range row.Issues {
			logged[i.Marker] = true
		}
	}
	intents, err := triageledger.RecentCreateIntents(ctx, s.Store)
	if err != nil {
		return nil, err
	}
	var out []confirmedCreate
	for _, in := range intents {
		at, ok := triageledger.ParseTime(in.CreatedAt)
		if logged[in.Marker] || !ok || at.Before(time.Now().Add(-24*time.Hour)) {
			continue
		}
		ri := slices.IndexFunc(rows, func(r triageledger.Row) bool { return r.Kind == in.Kind && r.Version == in.Version })
		if ri < 0 {
			continue
		}
		proposals := triageledger.ProposalsOf(rows[ri])
		pi := slices.IndexFunc(proposals, func(p triageledger.StoredProposal) bool {
			return triageledger.Marker(in.Kind, in.Version, p.EntryIDs) == in.Marker
		})
		if pi < 0 {
			continue
		}
		expected := triageledger.Title(in.Kind, in.Version, proposals[pi])
		found, err := findExisting(ctx, g, r, in.Marker, expected)
		if err == nil && found == nil {
			found, err = findUnloggedCreateByTitle(ctx, g, expected)
		}
		if err != nil {
			return nil, err
		}
		if found == nil {
			continue
		}
		out = append(out, confirmedCreate{kind: in.Kind, version: in.Version, issue: triageledger.IssueRef{
			Marker: in.Marker, EntryIDs: proposals[pi].EntryIDs, Number: found.number, URL: found.url, Created: in.CreatedAt,
		}})
	}
	return out, nil
}

func (s *Service) reconcileConfirmedCreates(ctx context.Context, g gh, r remote) error {
	confirmed, err := s.confirmedUnloggedCreates(ctx, g, r)
	if err != nil {
		return err
	}
	for _, c := range confirmed {
		row, err := triageledger.Get(ctx, s.Store, c.kind, c.version)
		if err != nil {
			return err
		}
		if row == nil || row.Status != triageledger.StatusJudged ||
			slices.ContainsFunc(row.Issues, func(i triageledger.IssueRef) bool { return i.Marker == c.issue.Marker }) {
			continue
		}
		if _, err := triageledger.SavePublish(ctx, s.Store, row.Kind, row.Version, append(row.Issues, c.issue), triageledger.StatusJudged, row.PublishError); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) PublishVersion(ctx context.Context, cfg config.ReleaseTriageCfg, kind, version string) (Outcome, error) {
	if !cfg.Publish {
		return Outcome{Kind: OutcomeDisabled}, nil
	}
	unlock, err := lock(ctx, s.publishing)
	if err != nil {
		return Outcome{}, err
	}
	defer unlock()
	row, err := triageledger.Get(ctx, s.Store, kind, version)
	if err != nil {
		return Outcome{}, err
	}
	if row == nil {
		return Outcome{}, fmt.Errorf("帳本沒有 %s %s", kind, version)
	}
	if row.Status != triageledger.StatusJudged {
		return Outcome{}, fmt.Errorf("%s %s 的狀態是 %s，不是 judged", kind, version, row.Status)
	}
	issues := slices.Clone(row.Issues)
	save := func(status string, note *string) error {
		_, err := triageledger.SavePublish(ctx, s.Store, kind, version, issues, status, note)
		return err
	}
	g := s.ghFor(cfg)
	fail := func(cause error) (Outcome, error) {
		if fatal(ctx, g, cause) {
			return Outcome{}, cause
		}
		note := cause.Error()
		if err := save(triageledger.StatusJudged, &note); err != nil {
			return Outcome{}, err
		}
		return Outcome{Kind: OutcomeFailed, Error: note}, nil
	}
	if strings.TrimSpace(g.repo) == "" {
		return fail(errors.New(repoUnset))
	}

	proposals := guardFirst(*row)
	if !slices.ContainsFunc(proposals, func(p triageledger.StoredProposal) bool { return !already(p, issues) }) {
		if err := save(triageledger.StatusPublished, nil); err != nil {
			return Outcome{}, err
		}
		return Outcome{Kind: OutcomePublished}, nil
	}
	if _, err := g.do(ctx, "auth", "status"); err != nil {
		return fail(err)
	}
	listed, err := loadRemote(ctx, g)
	if err != nil {
		return fail(err)
	}
	if err := s.reconcileConfirmedCreates(ctx, g, listed); err != nil {
		return fail(fmt.Errorf("無法把遠端已建立的 issue 對回帳本：%w", err))
	}
	fresh, err := triageledger.Get(ctx, s.Store, kind, version)
	if err != nil {
		return Outcome{}, err
	}
	if fresh != nil {
		issues = slices.Clone(fresh.Issues)
	}
	known, err := triageledger.IssueNumbers(ctx, s.Store)
	if err != nil {
		return Outcome{}, err
	}

	done := Outcome{Kind: OutcomePublished}
	record := func(ref triageledger.IssueRef) error {
		issues = append(issues, ref)
		return save(triageledger.StatusJudged, nil)
	}
	for _, p := range proposals {
		if already(p, issues) {
			continue
		}
		mk := triageledger.Marker(kind, version, p.EntryIDs)
		title := triageledger.Title(kind, version, p)
		found, err := findExisting(ctx, g, listed, mk, title)
		if err != nil {
			return fail(err)
		}
		intent, err := triageledger.ReadPublishIntent(ctx, s.Store, kind, version, mk)
		if err != nil {
			return Outcome{}, err
		}
		dupKnown := p.DuplicateOf != nil && (listed.hasNumber(*p.DuplicateOf) || known[*p.DuplicateOf])
		ref := triageledger.IssueRef{Marker: mk, EntryIDs: p.EntryIDs}
		switch decide(p, found, dupKnown) {
		case planExisting:
			ref.Number, ref.URL, ref.Created, ref.Comment = found.number, found.url, triageledger.NowTS(), true
			if intent != nil && intent.Action == triageledger.ActionCreate {
				ref.Created, ref.Comment = intent.CreatedAt, false
			}
			if err := record(ref); err != nil {
				return Outcome{}, err
			}
			done.Existing++
		case planComment:
			dup := *p.DuplicateOf
			if _, err := triageledger.EnsurePublishIntent(ctx, s.Store, kind, version, mk, triageledger.ActionComment, &dup); err != nil {
				return Outcome{}, err
			}
			posted, err := commentMarkerExists(ctx, g, dup, mk)
			if err != nil {
				return fail(err)
			}
			if !posted {
				if _, err := g.do(ctx, "issue", "comment", strconv.FormatInt(dup, 10), "--repo", g.repo, "--body", triageledger.RenderComment(kind, version, row.Entries, p)); err != nil {
					return fail(err)
				}
			}
			ref.Number, ref.Created, ref.Comment = dup, triageledger.NowTS(), true
			if err := record(ref); err != nil {
				return Outcome{}, err
			}
			done.Commented++
		case planCreate:
			args := []string{"issue", "create", "--repo", g.repo, "--title", title, "--body", triageledger.RenderBody(kind, version, row.Entries, p)}
			for _, l := range labelsFor(kind, p) {
				args = append(args, "--label", l)
			}
			if _, err := triageledger.EnsurePublishIntent(ctx, s.Store, kind, version, mk, triageledger.ActionCreate, nil); err != nil {
				return Outcome{}, err
			}
			out, err := g.do(ctx, args...)
			if err != nil {
				return fail(err)
			}
			number, ok := numberFromURL(out)
			if !ok {
				return fail(fmt.Errorf("gh issue create 沒回可解析的網址：%s", strings.TrimSpace(out)))
			}
			ref.Number, ref.URL, ref.Created = number, lastLine(out), triageledger.NowTS()
			if err := record(ref); err != nil {
				return Outcome{}, err
			}
			done.Created++
		case planAlreadyLogged, planRemoteUnknown:
		}
	}
	if err := save(triageledger.StatusPublished, nil); err != nil {
		return Outcome{}, err
	}
	return done, nil
}

func labelsFor(kind string, p triageledger.StoredProposal) []string {
	return []string{"release-triage", "upstream:" + kind, "triage:" + p.Triage}
}
