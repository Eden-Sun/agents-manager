package judge

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisorinbox"
)

const (
	SameWorkThreshold = 0.5
	MaxPairs          = 15
	SummaryChars      = 450
	HintNoise         = "離線 precision 約 0.68，大約每三則有一則是雜訊"
	SameWorkQuestion  = "Before a second agent starts on `candidate`, should a maintainer link or merge it with `existing` rather than let the two run independently?"
	SameWorkFocus     = "Answer yes only when the two would fix the same underlying cause or would step on each other's change. Sharing a subsystem, a file or vocabulary is not enough."
	sameWorkQuestion  = "same_work"
	sameWorkKind      = "same_work"
)

var startable = []string{"queued", "delivered", "unknown", "quota_blocked"}

type HostFence interface {
	TargetEpoch() (int64, bool)
	IsCurrentNow() bool
	RunCurrent(ctx context.Context, fn func(context.Context) error) (bool, error)
}

type CollisionDeps interface {
	Deps
	KeyReady(ctx context.Context) bool
}

type card struct {
	key      string
	source   string
	jevKind  string
	title    string
	summary  string
	touches  []string
	issueRef string
	botID    string
}

type Candidate struct {
	Key          string
	ProjectID    string
	Title        string
	Summary      string
	Touches      []string
	IssueRef     string
	BotID        string
	AgentKind    string
	ParentBotID  string
	AssignmentID string
	LiveBots     []string
	Ownership    string
	Fence        HostFence
}

type ClaimAsk struct {
	ProjectID  string
	Caller     string
	Issue      *uint64
	Title      string
	Child      string
	ChildBotID string
	ClaimID    string
	Branch     string
	Fence      HostFence
}

func (c *Candidate) asCard() card {
	return card{key: c.Key, source: "candidate", jevKind: "work somebody is about to start", title: c.Title, summary: c.Summary, touches: c.Touches, issueRef: c.IssueRef, botID: c.BotID}
}

func (s *Service) CheckAssignment(ctx context.Context, cfg Config, deps CollisionDeps, assignmentID string) error {
	if !cfg.Enabled {
		return nil
	}
	var a *supervisorinbox.Assignment
	if err := s.store.Read(func(q db.CoreConn) error {
		var err error
		a, err = supervisorinbox.AssignmentByID(ctx, q, assignmentID)
		return err
	}); err != nil || a == nil {
		return err
	}
	if a.ExpectsReview == 0 || !containsString(startable, a.Status) {
		return nil
	}
	bot, err := botByID(ctx, s.store, a.TargetBotID)
	if err != nil || bot == nil || bot.DeletedAt != nil {
		return err
	}
	numbers := issueNumbers(a.Text)
	return s.checkCandidate(ctx, cfg, deps, &Candidate{
		Key:          "asg:" + a.ID,
		ProjectID:    bot.ProjectID,
		Title:        titleOf(a.Text),
		Summary:      summarize(a.Text),
		Touches:      pathsOf(a.Text),
		IssueRef:     firstIssueRef(numbers),
		BotID:        bot.ID,
		AgentKind:    bot.Kind,
		ParentBotID:  derefString(bot.ParentBotID),
		AssignmentID: a.ID,
	})
}

func (s *Service) CheckClaim(ctx context.Context, cfg Config, deps CollisionDeps, ask ClaimAsk) error {
	if !cfg.Enabled {
		return nil
	}
	botID, kind, parent, err := s.claimChild(ctx, ask)
	if err != nil {
		return err
	}
	summary := ask.Title
	if ask.Branch != "" {
		summary = summary + "\nbranch " + ask.Branch
	}
	live := []string{ask.Caller, botID}
	if parent != "" {
		live = append(live, parent)
	}
	var ownership string
	if err := s.store.Read(func(q db.CoreConn) error {
		var err error
		ownership, err = supervisorinbox.ClaimOwnership(ctx, q, live)
		return err
	}); err != nil {
		return err
	}
	if ask.Fence != nil {
		run, err := s.activeRun(ctx, ask.Caller)
		if err != nil {
			return err
		}
		if epoch, ok := ask.Fence.TargetEpoch(); ok && run != nil && run.HostGeneration != nil && epoch != *run.HostGeneration {
			return nil
		}
	}
	issueRef := ""
	if ask.Issue != nil {
		issueRef = fmt.Sprintf("#%d", *ask.Issue)
	}
	return s.checkCandidate(ctx, cfg, deps, &Candidate{
		Key:         claimKey(ask),
		ProjectID:   ask.ProjectID,
		Title:       ask.Title,
		Summary:     summarize(summary),
		Touches:     pathsOf(ask.Title),
		IssueRef:    issueRef,
		BotID:       botID,
		AgentKind:   kind,
		ParentBotID: parent,
		LiveBots:    live,
		Ownership:   ownership,
		Fence:       ask.Fence,
	})
}

func claimKey(ask ClaimAsk) string {
	if ask.ClaimID != "" {
		return "claim:" + ask.ClaimID
	}
	issue := "-"
	if ask.Issue != nil {
		issue = strconv.FormatUint(*ask.Issue, 10)
	}
	return "claim:" + ask.Caller + ":" + issue
}

func (s *Service) claimChild(ctx context.Context, ask ClaimAsk) (string, string, string, error) {
	if ask.ChildBotID == "" {
		return ask.Caller, "", "", nil
	}
	var id, kind string
	var parent sql.NullString
	found := false
	err := s.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT id, kind, parent_bot_id FROM bots WHERE project_id = ? AND id = ? AND deleted_at IS NULL", ask.ProjectID, ask.ChildBotID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			found = true
			if err := rows.Scan(db.StrictDests(&id, &kind, &parent)...); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	if err != nil {
		return "", "", "", err
	}
	if !found {
		return ask.Caller, "", "", nil
	}
	return id, kind, parent.String, nil
}

func (s *Service) activeRun(ctx context.Context, botID string) (*db.Run, error) {
	var run *db.Run
	err := s.store.Read(func(q db.CoreConn) error {
		var err error
		run, err = db.ActiveRun(ctx, q, botID)
		return err
	})
	return run, err
}

func botByID(ctx context.Context, store *db.CoreStore, id string) (*db.Bot, error) {
	var bot *db.Bot
	err := store.Read(func(q db.CoreConn) error {
		var err error
		bot, err = db.Fetch[db.Bot](ctx, q, id)
		return err
	})
	return bot, err
}

func (s *Service) handedOffAndLabel(ctx context.Context, projectID string) (bool, string, error) {
	handed := false
	label := ""
	err := s.store.Read(func(q db.CoreConn) error {
		p, err := db.ProjectByID(ctx, q, projectID)
		if err != nil || p == nil {
			return err
		}
		handed = p.HandedOffTo != nil
		label = p.Label
		return nil
	})
	return handed, label, err
}

func (s *Service) checkCandidate(ctx context.Context, cfg Config, deps CollisionDeps, cand *Candidate) error {
	if !cfg.Enabled || !deps.KeyReady(ctx) || cand.ProjectID == "" {
		return nil
	}
	pid := cand.ProjectID
	handed, label, err := s.handedOffAndLabel(ctx, pid)
	if err != nil || handed {
		return err
	}
	if skip := Gate(cfg, pid, label, 0); skip == SkipDisabled || skip == SkipProjectNotListed {
		return nil
	}
	mine := cand.asCard()
	others, err := runningCards(ctx, s.store, pid, cand.Key, cand.BotID)
	if err != nil {
		return err
	}
	for _, other := range rank(mine, others) {
		pair := cand.Key + "|" + other.key
		asked, err := s.asked(ctx, pair)
		if err != nil {
			return err
		}
		if asked {
			continue
		}
		held, err := s.claimStillHeld(ctx, cand)
		if err != nil {
			return err
		}
		if !held {
			return nil
		}
		if s.afterAsked != nil {
			s.afterAsked(pair)
		}
		slot, ok, err := s.reserveSameWork(ctx, cfg, Sample{BotID: cand.BotID, RunID: pair, ProjectID: pid, Kind: cand.AgentKind}, label, snapshotJSON(pair, mine, other))
		if err != nil {
			var skip *SkipError
			if errors.As(err, &skip) {
				return nil
			}
			return err
		}
		if !ok {
			continue
		}
		shown := "project"
		if label != "" {
			shown = Mask(label)
		}
		body, err := serdejson.MarshalSorted(sameWorkRequestBody(cfg.Model, shown, mine, other))
		if err != nil {
			return s.settleAndFail(ctx, slot, 0, err)
		}
		started := s.clock.MonoNow()
		resp, evalErr := s.llm.Evaluate(ctx, ports.JudgeRequest{Kind: cand.AgentKind, Body: body})
		ms := s.clock.Since(started).Milliseconds()
		var a answer
		if evalErr == nil {
			a, evalErr = parseNoul(resp.Body, sameWorkQuestion)
		}
		held, err = s.claimStillHeld(ctx, cand)
		if err != nil {
			return err
		}
		if !held {
			return s.settleSameWork(ctx, slot, nil, nil, ms, nil, strPtr("bot_gone"))
		}
		if evalErr != nil {
			if err := s.settleSameWork(ctx, slot, nil, nil, ms, nil, errString(evalErr)); err != nil {
				return err
			}
		} else if err := s.settleSameWork(ctx, slot, &a.value, a.model, ms, a.tokens, nil); err != nil {
			return err
		}
		status, err := s.gone(ctx, cand)
		if err != nil {
			return err
		}
		if status != "" {
			return s.markStale(ctx, slot, status)
		}
		if evalErr != nil {
			continue
		}
		if a.value >= SameWorkThreshold {
			if err := s.pushHint(ctx, deps, cand, other, a.value, pair); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) claimStillHeld(ctx context.Context, cand *Candidate) (bool, error) {
	if len(cand.LiveBots) == 0 {
		return true, nil
	}
	var alive bool
	var owner string
	if err := s.store.Read(func(q db.CoreConn) error {
		var err error
		if alive, err = supervisorinbox.BotsLive(ctx, q, cand.LiveBots); err != nil {
			return err
		}
		owner, err = supervisorinbox.ClaimOwnership(ctx, q, cand.LiveBots)
		return err
	}); err != nil {
		return false, err
	}
	if !alive || owner != cand.Ownership {
		return false, nil
	}
	if cand.Fence != nil && !cand.Fence.IsCurrentNow() {
		return false, nil
	}
	return true, nil
}

func (s *Service) asked(ctx context.Context, pair string) (bool, error) {
	n, err := countWhere(ctx, s.store, "SELECT COUNT(*) FROM judge_shadow WHERE regex_verdict = 'same_work' AND run_id = ?", pair)
	return n > 0, err
}

func (s *Service) reserveSameWork(ctx context.Context, cfg Config, sample Sample, label, matched string) (string, bool, error) {
	s.fuse.Lock()
	defer s.fuse.Unlock()
	n, err := countWhere(ctx, s.store, "SELECT COUNT(*) FROM judge_shadow WHERE regex_verdict = 'same_work' AND run_id = ?", sample.RunID)
	if err != nil || n > 0 {
		return "", false, err
	}
	id, err := s.reserveLocked(ctx, cfg, sample, label, matched, false, sameWorkKind)
	if err != nil {
		return "", false, err
	}
	return id, true, nil
}

func (s *Service) settleSameWork(ctx context.Context, id string, p *float64, model *string, ms int64, tokens *int64, errMsg *string) error {
	return s.store.Write(ctx, func(q db.CoreConn) error {
		_, err := db.Patch[ShadowRow](ctx, q, id, db.Row{
			"jev_same_work": p,
			"model":         model,
			"ms":            ms,
			"input_tokens":  tokens,
			"error":         errMsg,
		})
		return err
	})
}

func (s *Service) gone(ctx context.Context, cand *Candidate) (string, error) {
	if cand.AssignmentID == "" {
		return "", nil
	}
	status := "missing"
	if err := s.store.Read(func(q db.CoreConn) error {
		a, err := supervisorinbox.AssignmentByID(ctx, q, cand.AssignmentID)
		if err != nil || a == nil {
			return err
		}
		status = a.Status
		return nil
	}); err != nil {
		return "", err
	}
	if containsString(startable, status) {
		return "", nil
	}
	return status, nil
}

func (s *Service) markStale(ctx context.Context, id, status string) error {
	return s.store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE judge_shadow SET matched_line = json_set(matched_line, '$.stale', ?) WHERE id=?", status, id)
		return err
	})
}

func (s *Service) pushHint(ctx context.Context, deps Deps, cand *Candidate, other card, p float64, pair string) error {
	parent := cand.ParentBotID
	if parent == "" {
		parent = cand.BotID
	}
	existing := other.issueRef
	if existing == "" {
		existing = other.key
	}
	action := Badge(&p) + fmt.Sprintf("：可能與進行中的工作重疊（same_work %.2f：%s）。這是提示，不是判定：%s。不阻擋這次派工、不關票、不改認領、不按鍵。", p, truncate(other.title, 80), HintNoise)
	payload := Mark(map[string]any{
		"assignment_id":   optionalString(cand.AssignmentID),
		"parent_bot_id":   optionalString(cand.ParentBotID),
		"probability":     p,
		"threshold":       SameWorkThreshold,
		"source":          other.source,
		"candidate_ref":   cand.Key,
		"candidate_title": cand.Title,
		"existing_ref":    existing,
		"existing_title":  other.title,
		"shadow":          true,
		"action":          action,
	}, &p)
	eventKey := "judge_same_work:" + pair
	var assignment *string
	if cand.AssignmentID != "" {
		assignment = strPtr(cand.AssignmentID)
	}
	var inserted bool
	var err error
	if len(cand.LiveBots) == 0 {
		_, inserted, err = supervisorinbox.PushInbox(ctx, s.store, eventKey, "judge_same_work", assignment, &parent, nil, payload)
	} else {
		write := func(ctx context.Context) error {
			var err error
			_, inserted, err = supervisorinbox.PushInboxIfLive(ctx, s.store, eventKey, "judge_same_work", assignment, &parent, nil, payload, cand.LiveBots, cand.Ownership)
			return err
		}
		if cand.Fence != nil {
			_, err = cand.Fence.RunCurrent(ctx, write)
		} else {
			err = write(ctx)
		}
	}
	if err != nil {
		return err
	}
	if inserted {
		deps.Emit(ctx, "supervisor_changed", map[string]any{"judge_same_work": eventKey})
	}
	return nil
}

func snapshotJSON(pair string, cand, other card) string {
	body, _ := serdejson.MarshalSorted(map[string]any{
		"pair":            pair,
		"candidate_ref":   cand.key,
		"existing_ref":    other.key,
		"candidate_title": truncate(cand.title, 180),
		"existing_title":  truncate(other.title, 180),
		"source":          other.source,
	})
	return string(body)
}

func runningCards(ctx context.Context, store *db.CoreStore, projectID, skipKey, skipBot string) ([]card, error) {
	var asgs []supervisorinbox.Assignment
	if err := store.Read(func(q db.CoreConn) error {
		var err error
		asgs, err = supervisorinbox.UnsettledAssignments(ctx, q)
		return err
	}); err != nil {
		return nil, err
	}
	var cards []card
	for _, a := range asgs {
		if a.ExpectsReview == 0 {
			continue
		}
		key := "asg:" + a.ID
		if key == skipKey {
			continue
		}
		bot, err := botByID(ctx, store, a.TargetBotID)
		if err != nil {
			return nil, err
		}
		if bot == nil || bot.DeletedAt != nil || bot.ProjectID != projectID || bot.ID == skipBot {
			continue
		}
		c := assignmentCard(key, a.Text)
		c.botID = bot.ID
		cards = append(cards, c)
	}

	type agg struct {
		cwd, title       string
		hasCwd, hasTitle bool
		topLevel         bool
	}
	by := map[string]*agg{}
	var order []string
	rows, err := runningBotRows(ctx, store, projectID)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		slot, ok := by[r.id]
		if !ok {
			slot = &agg{topLevel: r.parent == ""}
			by[r.id] = slot
			order = append(order, r.id)
		}
		if !slot.hasCwd && r.cwd != "" {
			slot.cwd, slot.hasCwd = r.cwd, true
		}
		if strings.TrimSpace(r.title) != "" {
			slot.title, slot.hasTitle = r.title, true
		}
	}
	sort.Strings(order)
	for _, id := range order {
		if id == skipBot {
			continue
		}
		g := by[id]
		titleSource, branchSource, jevKind := "child_title", "worktree_branch", "an assignment another agent is working on right now"
		if g.topLevel {
			titleSource, branchSource, jevKind = "top_level_title", "top_level_branch", "a same-project top-level bot that is currently running"
		}
		if g.hasTitle {
			titled := titleOf(g.title)
			key := "title:" + id
			if key != skipKey && titled != "" && !hasTitle(cards, titled) {
				c := textCard(key, titleSource, jevKind, g.title)
				c.issueRef = firstIssueRef(issueNumbers(g.title))
				c.botID = id
				cards = append(cards, c)
			}
		}
		if g.hasCwd {
			if branch, ok := branchOf(g.cwd); ok {
				key := "branch:" + id
				if key != skipKey && !hasTitle(cards, branch) {
					c := textCard(key, branchSource, jevKind, branch)
					c.summary = summarize("worktree branch " + branch)
					c.issueRef = firstIssueRef(issueNumbers(branch))
					c.botID = id
					cards = append(cards, c)
				}
			}
		}
	}

	out := cards[:0]
	for _, c := range cards {
		if c.key != skipKey && c.title != "" {
			out = append(out, c)
		}
	}
	return out, nil
}

type runningBotRow struct {
	id, cwd, title, parent string
}

func runningBotRows(ctx context.Context, store *db.CoreStore, projectID string) ([]runningBotRow, error) {
	var out []runningBotRow
	err := store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT b.id, b.cwd, r.agent_title, b.parent_bot_id FROM bots b JOIN runs r ON r.bot_id = b.id AND r.state = 'running' WHERE b.project_id = ? AND b.deleted_at IS NULL", projectID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var cwd, title, parent sql.NullString
			if err := rows.Scan(db.StrictDests(&id, &cwd, &title, &parent)...); err != nil {
				return err
			}
			out = append(out, runningBotRow{id: id, cwd: cwd.String, title: title.String, parent: parent.String})
		}
		return rows.Err()
	})
	return out, err
}

func hasTitle(cards []card, title string) bool {
	for _, c := range cards {
		if c.title == title {
			return true
		}
	}
	return false
}

func assignmentCard(key, text string) card {
	c := textCard(key, "assignment", "an assignment another agent is working on right now", text)
	if n := issueNumbers(text); len(n) > 0 {
		c.source = "claimed_issue"
		c.jevKind = "an issue that is already open"
		c.issueRef = "#" + n[0]
	}
	return c
}

func textCard(key, source, jevKind, raw string) card {
	return card{
		key:      key,
		source:   source,
		jevKind:  jevKind,
		title:    titleOf(raw),
		summary:  summarize(raw),
		touches:  pathsOf(raw),
		issueRef: firstIssueRef(issueNumbers(raw)),
	}
}

func rank(cand card, others []card) []card {
	issues := issueNumbers(cand.title + " " + cand.summary)
	if cand.issueRef != "" {
		issues = pushNum(issues, strings.TrimPrefix(cand.issueRef, "#"))
	}
	bases := map[string]bool{}
	for _, p := range cand.touches {
		bases[basename(p)] = true
	}
	sort.SliceStable(others, func(i, j int) bool {
		oi, oj := overlaps(others[i], issues, bases), overlaps(others[j], issues, bases)
		if oi != oj {
			return oi
		}
		return others[i].key < others[j].key
	})
	if len(others) > MaxPairs {
		others = others[:MaxPairs]
	}
	return others
}

func overlaps(c card, issues []string, bases map[string]bool) bool {
	if c.issueRef != "" {
		n := strings.TrimPrefix(c.issueRef, "#")
		for _, i := range issues {
			if i == n {
				return true
			}
		}
	}
	for _, p := range c.touches {
		if bases[basename(p)] {
			return true
		}
	}
	return false
}

func sameWorkRequestBody(model, project string, cand, existing card) map[string]any {
	ref := existing.issueRef
	if ref == "" {
		ref = "in-flight"
	}
	return map[string]any{
		"model": model,
		"state": map[string]any{
			"project": project,
			"candidate": map[string]any{
				"kind":    "work somebody is about to start",
				"title":   cand.title,
				"summary": cand.summary,
				"touches": nonNilStrings(cand.touches),
			},
			"existing": map[string]any{
				"kind":    existing.jevKind,
				"ref":     ref,
				"title":   existing.title,
				"summary": existing.summary,
				"touches": nonNilStrings(existing.touches),
			},
		},
		"questions": map[string]any{sameWorkQuestion: map[string]any{
			"type":         "noul",
			"instructions": map[string]any{"question": SameWorkQuestion, "focus": SameWorkFocus},
			"criteria": map[string]any{
				"true":  "A maintainer would stop and connect the two items first",
				"false": "The two items can proceed as separate work",
			},
		}},
	}
}

func nonNilStrings(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

func firstIssueRef(numbers []string) string {
	if len(numbers) == 0 {
		return ""
	}
	return "#" + numbers[0]
}

func derefString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func optionalString(s string) any {
	if s == "" {
		return nil
	}
	return s
}
