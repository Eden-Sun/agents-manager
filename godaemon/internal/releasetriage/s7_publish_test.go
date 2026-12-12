package releasetriage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

const s7Version = "2.1.277"
const s7Marker = "claude@2.1.277#entry-0"
const s7Title = "claude 2.1.277: Proposal 0（提防）"
const s7Repo = "example/triage"
const s7Issue = "https://github.com/example/triage/issues/"

type s7IssueRow struct {
	Number int64  `json:"number"`
	URL    string `json:"url"`
	Title  string `json:"title"`
	Body   string `json:"body"`
}

type s7Gh struct {
	t     *testing.T
	mu    sync.Mutex
	runMu sync.Mutex
	calls []string
	run   func(operation string, args []string) (string, error)
}

func (g *s7Gh) PortMode() ports.Mode { return ports.ModeReplay }

func (g *s7Gh) Run(_ context.Context, bin string, args []string) (string, error) {
	if bin != "gh" || len(args) < 2 {
		g.t.Errorf("unexpected executable call %q %q", bin, args)
		return "", errors.New("unexpected executable")
	}
	operation := strings.Join(args[:2], " ")
	if i := slices.Index(args, "--search"); i >= 0 {
		operation = "search " + args[i+1]
	} else if slices.Contains(args, "--label") && operation == "issue list" {
		operation = "labelled"
	}
	g.mu.Lock()
	g.calls = append(g.calls, operation)
	g.mu.Unlock()
	g.runMu.Lock()
	defer g.runMu.Unlock()
	return g.run(operation, args)
}

func (g *s7Gh) want(t *testing.T, calls ...string) {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	if !slices.Equal(g.calls, calls) {
		t.Fatalf("gh calls = %q, want %q", g.calls, calls)
	}
}

type s7Publish struct {
	t         *testing.T
	ctx       context.Context
	store     *db.CoreStore
	raw       *sql.DB
	cfg       config.ReleaseTriageCfg
	svc       *Service
	gh        *s7Gh
	labelled  []s7IssueRow
	searched  map[string][]s7IssueRow
	comments  []string
	onCreate  func() error
	listError bool
	authError bool
}

func newS7Publish(t *testing.T) *s7Publish {
	t.Helper()
	clock := portstest.NewFakeClock(time.Now().UTC().Truncate(time.Second).UnixMilli())
	t.Cleanup(db.SetNowFunc(clock.Now))
	store, path := testdb.ShadowStore(t, "")
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	repo := s7Repo
	f := &s7Publish{t: t, ctx: context.Background(), store: store, raw: raw,
		cfg: config.ReleaseTriageCfg{Publish: true, Repo: &repo}, searched: map[string][]s7IssueRow{}}
	f.gh = &s7Gh{t: t, run: f.run}
	f.svc = New(Options{Store: store, Gh: f.gh, Config: func() (config.Config, error) {
		cfg := config.DefaultConfig()
		cfg.ReleaseTriage = f.cfg
		return cfg, nil
	}})
	return f
}

func (f *s7Publish) sql(query string, args ...any) {
	f.t.Helper()
	if _, err := f.raw.Exec(query, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *s7Publish) seed(version string, triages []string, duplicate *int64) {
	f.t.Helper()
	entries := make([]triageledger.Entry, 0, len(triages))
	proposals := make([]triageledger.StoredProposal, 0, len(triages))
	for i, kind := range triages {
		id := fmt.Sprintf("entry-%d", i)
		entries = append(entries, triageledger.Entry{ID: id, Text: "Upstream change " + id, Bucket: "kept"})
		proposals = append(proposals, triageledger.StoredProposal{
			EntryIDs: []string{id}, Title: fmt.Sprintf("Proposal %d", i), Triage: kind, DuplicateOf: duplicate,
			Goal: "Check behavior", Suggestion: "Inspect the integration", Acceptance: "The behavior is preserved",
		})
	}
	f.sql(`INSERT INTO release_triage (kind,version,status,entries_json,verdicts_json,created_at,updated_at)
		VALUES ('claude',?,'judged',?,?,?,?)`, version, s7JSON(entries), s7JSON(map[string]any{"issues": proposals}), db.Now(), db.Now())
}

func s7JSON(v any) string {
	out, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(out)
}

func s7Row(number int64, title, body string) s7IssueRow {
	return s7IssueRow{Number: number, URL: s7Issue + strconv.FormatInt(number, 10), Title: title, Body: body}
}

func s7Search(marker string) string { return "search release-triage: " + marker + " in:body" }

func s7Hidden(marker string) string { return "<!-- release-triage: " + marker + " -->" }

func (f *s7Publish) wantIntent(marker, action string, target *int64) error {
	var gotAction string
	var gotTarget sql.NullInt64
	err := f.raw.QueryRow("SELECT action,target_number FROM release_triage_publish_intents WHERE marker=?", marker).Scan(&gotAction, &gotTarget)
	if err != nil || gotAction != action || gotTarget.Valid != (target != nil) || target != nil && gotTarget.Int64 != *target {
		return fmt.Errorf("external call before durable intent %s: got %q/%v, lookup error %v", marker, gotAction, gotTarget, err)
	}
	return nil
}

func (f *s7Publish) run(operation string, args []string) (string, error) {
	const markerPrefix = "<!-- release-triage: "
	want := func(expected ...string) error {
		if !slices.Equal(args, expected) {
			f.t.Errorf("gh args = %q, want %q", args, expected)
			return errors.New("unexpected arguments")
		}
		return nil
	}
	switch {
	case operation == "auth status":
		if f.authError {
			return "", errors.New("not logged in")
		}
		return "", want("auth", "status")
	case operation == "labelled":
		if f.listError {
			return "<html>502 Bad Gateway</html>", nil
		}
		return s7JSON(append([]s7IssueRow{}, f.labelled...)), want("issue", "list", "--repo", s7Repo, "--state", "all", "--label", "release-triage", "--json", "number,url,title,body", "-L", "200")
	case strings.HasPrefix(operation, "search "):
		query := strings.TrimPrefix(operation, "search ")
		fields := "number,url,body"
		if strings.HasPrefix(query, "in:title ") {
			fields = "number,url,title,body"
		}
		return s7JSON(append([]s7IssueRow{}, f.searched[operation]...)), want("issue", "list", "--repo", s7Repo, "--state", "all", "--search", query, "--json", fields, "-L", "20")
	case operation == "issue create":
		if len(args) != 14 {
			return "", fmt.Errorf("wrong create arguments %q", args)
		}
		title, body := args[5], args[7]
		triage := "adopt"
		if strings.HasSuffix(title, "（提防）") {
			triage = "guard"
		}
		if err := want("issue", "create", "--repo", s7Repo, "--title", title, "--body", body,
			"--label", "release-triage", "--label", "upstream:claude", "--label", "triage:"+triage); err != nil {
			return "", err
		}
		_, tail, _ := strings.Cut(body, markerPrefix)
		marker, _, _ := strings.Cut(tail, " -->")
		if err := f.wantIntent(marker, "create", nil); err != nil {
			f.t.Error(err)
			return "", err
		}
		if f.onCreate != nil {
			if err := f.onCreate(); err != nil {
				return "", err
			}
		}
		row := s7Row(int64(101+len(f.labelled)), title, body)
		f.labelled = append(f.labelled, row)
		return row.URL, nil
	case operation == "api --paginate":
		if err := want("api", "--paginate", "repos/"+s7Repo+"/issues/102/comments"); err != nil {
			return "", err
		}
		var out strings.Builder
		enc := json.NewEncoder(&out)
		enc.SetEscapeHTML(false)
		if len(f.comments) == 0 {
			return "[]", nil
		}
		for _, body := range f.comments {
			if err := enc.Encode([]map[string]string{{"body": body}}); err != nil {
				return "", err
			}
		}
		return out.String(), nil
	case operation == "issue comment":
		if len(args) != 7 {
			return "", fmt.Errorf("wrong comment arguments %q", args)
		}
		if err := want("issue", "comment", "102", "--repo", s7Repo, "--body", args[6]); err != nil {
			return "", err
		}
		target := int64(102)
		if err := f.wantIntent(s7Marker, "comment", &target); err != nil {
			f.t.Error(err)
			return "", err
		}
		f.comments = append(f.comments, args[6])
		return s7Issue + "102", nil
	default:
		f.t.Errorf("unexpected operation %q %q", operation, args)
		return "", errors.New("unexpected gh call")
	}
}

func (f *s7Publish) publish(version string) (Outcome, error) {
	return f.svc.PublishVersion(f.ctx, f.cfg, "claude", version)
}

func (f *s7Publish) wantOutcome(version string, want Outcome) {
	f.t.Helper()
	got, err := f.publish(version)
	if err != nil || got != want {
		f.t.Fatalf("publish = %+v, %v, want %+v", got, err, want)
	}
}

func (f *s7Publish) row(version, status string, count int) *triageledger.Row {
	f.t.Helper()
	row, err := triageledger.Get(f.ctx, f.store, "claude", version)
	if err != nil || row == nil || row.Status != status || len(row.Issues) != count {
		f.t.Fatalf("ledger = %+v, %v, want %s with %d refs", row, err, status, count)
	}
	return row
}

func (f *s7Publish) wantRef(ref triageledger.IssueRef, marker string, number int64, comment bool) {
	f.t.Helper()
	if ref.Marker != marker || ref.Number != number || ref.Comment != comment || !slices.Equal(ref.EntryIDs, []string{strings.Split(marker, "#")[1]}) {
		f.t.Fatalf("ref = %+v, want %s/%d/comment=%t", ref, marker, number, comment)
	}
}

func TestS7PublishOffDoesNotStartGhOrChangeTheLedger(t *testing.T) {
	f := newS7Publish(t)
	f.seed(s7Version, []string{"guard"}, nil)
	f.cfg.Publish = false
	f.wantOutcome(s7Version, Outcome{Kind: OutcomeDisabled})
	f.gh.want(t)
	f.row(s7Version, "judged", 0)
}

func TestS7TheHealthProbeDoesNotStartGhWhenPublishingIsOff(t *testing.T) {
	f := newS7Publish(t)
	f.cfg.Publish = false
	if body, enabled, err := f.svc.HealthProbe(f.ctx); err != nil || enabled || body != nil {
		t.Fatalf("disabled probe = %s, %t, %v", body, enabled, err)
	}
	f.gh.want(t)
}

func TestS7FailureToPersistAnIntentPreventsAnyRemoteWrite(t *testing.T) {
	for _, action := range []string{"create", "comment"} {
		t.Run(action, func(t *testing.T) {
			f := newS7Publish(t)
			var target *int64
			if action == "comment" {
				n := int64(102)
				target = &n
				f.labelled = []s7IssueRow{s7Row(n, "known", "prior issue")}
			}
			f.seed(s7Version, []string{"guard"}, target)
			f.sql("CREATE TRIGGER refuse_intent BEFORE INSERT ON release_triage_publish_intents BEGIN SELECT RAISE(ABORT, 'injected intent write failure'); END")
			if out, err := f.publish(s7Version); err == nil || !strings.Contains(err.Error(), "injected intent write failure") {
				t.Fatalf("publish without a durable intent = %+v, %v", out, err)
			}
			f.gh.want(t, "auth status", "labelled", s7Search(s7Marker))
			f.row(s7Version, "judged", 0)
		})
	}
}

func TestS7TwoPublishersOnlyOpenOneIssueWithADurableIntentAndMarker(t *testing.T) {
	f := newS7Publish(t)
	f.seed(s7Version, []string{"guard"}, nil)
	entered, release := make(chan struct{}), make(chan struct{})
	var atCreate sync.Once
	f.onCreate = func() error {
		atCreate.Do(func() { close(entered) })
		<-release
		return nil
	}
	type result struct {
		out Outcome
		err error
	}
	first, second := make(chan result, 1), make(chan result, 1)
	go func() { o, err := f.publish(s7Version); first <- result{o, err} }()
	select {
	case r := <-first:
		t.Fatalf("publisher stopped before create = %+v", r)
	case <-entered:
	}
	started := make(chan struct{})
	go func() {
		close(started)
		o, err := f.publish(s7Version)
		second <- result{o, err}
	}()
	<-started
	held := len(f.svc.publishing)
	close(release)
	a, b := <-first, <-second
	if held != 1 || a.err != nil || a.out != (Outcome{Kind: OutcomePublished, Created: 1}) || b.err == nil || !strings.Contains(b.err.Error(), "published") {
		t.Fatalf("lock held = %d, first = %+v, second = %+v", held, a, b)
	}
	f.gh.want(t, "auth status", "labelled", s7Search(s7Marker), "issue create")
	if len(f.labelled) != 1 || f.labelled[0].Title != s7Title || !strings.Contains(f.labelled[0].Body, s7Hidden(s7Marker)) || !strings.Contains(f.labelled[0].Body, "> Upstream change entry-0") {
		t.Fatalf("created issues = %+v", f.labelled)
	}
	f.wantRef(f.row(s7Version, "published", 1).Issues[0], s7Marker, 101, false)
}

func TestS7RemoteLookupPreventsDuplicateIssuesWithoutConfusingCollidingTitles(t *testing.T) {
	for _, tc := range []struct {
		name  string
		where string
		row   s7IssueRow
	}{
		{name: "AClosedIssueFoundBySearchIsNeverReopened", where: "search", row: s7Row(42, "closed issue", s7Hidden(s7Marker))},
		{name: "ALabelledIssueIsFoundBeforeSearchIndexesIt", where: "label", row: s7Row(77, "different title", s7Hidden(s7Marker))},
		{name: "AListedIssueWithoutItsMarkerMatchesByExactTitle", where: "label", row: s7Row(88, s7Title, "edited body")},
		{name: "AnIssueWithAnotherMarkerAndTheSameTitleDoesNotSuppressCreate", where: "collision", row: s7Row(99, s7Title, s7Hidden("claude@2.1.277#other"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newS7Publish(t)
			f.seed(s7Version, []string{"guard"}, nil)
			calls := []string{"auth status", "labelled"}
			switch tc.where {
			case "search":
				f.searched[s7Search(s7Marker)] = []s7IssueRow{tc.row}
				calls = append(calls, s7Search(s7Marker))
			default:
				f.labelled = []s7IssueRow{tc.row}
			}
			if tc.where == "collision" {
				f.wantOutcome(s7Version, Outcome{Kind: OutcomePublished, Created: 1})
				f.wantRef(f.row(s7Version, "published", 1).Issues[0], s7Marker, 102, false)
				calls = append(calls, s7Search(s7Marker), "issue create")
			} else {
				f.wantOutcome(s7Version, Outcome{Kind: OutcomePublished, Existing: 1})
				ref := f.row(s7Version, "published", 1).Issues[0]
				if ref.Number != tc.row.Number || ref.Marker != s7Marker || ref.URL != tc.row.URL {
					t.Fatalf("recovered ref = %+v", ref)
				}
			}
			f.gh.want(t, calls...)
		})
	}
}

func TestS7AnUncertainCreateChecksRemoteAgainBeforeRetrying(t *testing.T) {
	f := newS7Publish(t)
	f.seed(s7Version, []string{"guard"}, nil)
	f.onCreate = func() error { return errors.New("rate limit") }
	f.wantOutcome(s7Version, Outcome{Kind: OutcomeFailed, Error: "rate limit"})
	before := f.row(s7Version, "judged", 0)
	if before.PublishError == nil || *before.PublishError != "rate limit" || len(before.Verdicts) == 0 {
		t.Fatalf("retryable ledger = %+v", before)
	}
	f.onCreate = nil
	f.wantOutcome(s7Version, Outcome{Kind: OutcomePublished, Created: 1})
	f.gh.want(t, "auth status", "labelled", s7Search(s7Marker), "issue create",
		"auth status", "labelled", s7Search(s7Marker), "search in:title \"claude 2.1.277\"", s7Search(s7Marker), "issue create")
	after := f.row(s7Version, "published", 1)
	if after.PublishError != nil || string(after.Verdicts) != string(before.Verdicts) {
		t.Fatalf("finished ledger = %+v", after)
	}
}

const s7RefuseLedger = "CREATE TRIGGER refuse_ledger BEFORE UPDATE OF issue_numbers_json ON release_triage WHEN OLD.version='2.1.277' BEGIN SELECT RAISE(ABORT, 'injected ledger write failure'); END"

func TestS7PublishRecoversTheLostCreateAndContinuesWithTheNextProposal(t *testing.T) {
	f := newS7Publish(t)
	f.seed(s7Version, []string{"guard", "adopt"}, nil)
	f.sql(s7RefuseLedger)
	if out, err := f.publish(s7Version); err == nil || !strings.Contains(err.Error(), "injected ledger write failure") {
		t.Fatalf("publish with lost ledger update = %+v, %v", out, err)
	}
	f.row(s7Version, "judged", 0)
	f.sql("DROP TRIGGER refuse_ledger")
	f.wantOutcome(s7Version, Outcome{Kind: OutcomePublished, Created: 1})
	f.gh.want(t, "auth status", "labelled", s7Search(s7Marker), "issue create",
		"auth status", "labelled", s7Search("claude@2.1.277#entry-1"), "issue create")
	refs := f.row(s7Version, "published", 2).Issues
	f.wantRef(refs[0], s7Marker, 101, false)
	f.wantRef(refs[1], "claude@2.1.277#entry-1", 102, false)
}

func TestS7PublishingAnotherVersionRecoversTheLostCreateAcrossListingLimits(t *testing.T) {
	for _, where := range []string{"label", "marker", "title"} {
		t.Run(where, func(t *testing.T) {
			f := newS7Publish(t)
			f.seed(s7Version, []string{"guard"}, nil)
			f.seed("2.1.278", []string{"guard"}, nil)
			if _, err := triageledger.EnsurePublishIntent(f.ctx, f.store, "claude", s7Version, s7Marker, "create", nil); err != nil {
				t.Fatal(err)
			}
			calls := []string{"auth status", "labelled"}
			if where != "label" {
				for i := range 200 {
					f.labelled = append(f.labelled, s7Row(int64(1000+i), fmt.Sprintf("newer %d", i), s7Hidden("unrelated")))
				}
				calls = append(calls, s7Search(s7Marker))
			}
			lost := s7Row(42, s7Title, s7Hidden(s7Marker))
			switch where {
			case "label":
				f.labelled = append(f.labelled, lost)
			case "marker":
				f.searched[s7Search(s7Marker)] = []s7IssueRow{lost}
			case "title":
				lost.Body = "edited"
				query := "search in:title \"claude 2.1.277\""
				f.searched[query] = []s7IssueRow{lost}
				calls = append(calls, query)
			}
			f.wantOutcome("2.1.278", Outcome{Kind: OutcomePublished, Created: 1})
			f.wantRef(f.row(s7Version, "judged", 1).Issues[0], s7Marker, 42, false)
			f.row("2.1.278", "published", 1)
			f.gh.want(t, append(calls, s7Search("claude@2.1.278#entry-0"), "issue create")...)
		})
	}
}

func TestS7RetryOfACommentWhoseLedgerWriteFailedDoesNotPostAgain(t *testing.T) {
	f := newS7Publish(t)
	target := int64(102)
	f.seed(s7Version, []string{"guard"}, &target)
	f.labelled = []s7IssueRow{s7Row(target, "known", "existing")}
	f.comments = []string{s7Hidden("old@0#one"), s7Hidden("old@0#two")}
	f.sql(s7RefuseLedger)
	if out, err := f.publish(s7Version); err == nil || !strings.Contains(err.Error(), "injected ledger write failure") {
		t.Fatalf("publish with lost comment update = %+v, %v", out, err)
	}
	f.row(s7Version, "judged", 0)
	f.sql("DROP TRIGGER refuse_ledger")
	f.wantOutcome(s7Version, Outcome{Kind: OutcomePublished, Commented: 1})
	f.gh.want(t, "auth status", "labelled", s7Search(s7Marker), "api --paginate", "issue comment",
		"auth status", "labelled", s7Search(s7Marker), "api --paginate")
	if len(f.comments) != 3 || !strings.Contains(f.comments[2], s7Hidden(s7Marker)) {
		t.Fatalf("comments = %q", f.comments)
	}
	f.wantRef(f.row(s7Version, "published", 1).Issues[0], s7Marker, 102, true)
}

func TestS7AnUntrustworthyRemoteAnswerCannotTriggerCreate(t *testing.T) {
	for _, reason := range []string{"list", "auth", "repo"} {
		t.Run(reason, func(t *testing.T) {
			f := newS7Publish(t)
			f.seed(s7Version, []string{"guard"}, nil)
			var calls []string
			var expected string
			switch reason {
			case "list":
				f.listError = true
				calls, expected = []string{"auth status", "labelled"}, "不是 JSON"
			case "auth":
				f.authError = true
				calls, expected = []string{"auth status"}, "not logged in"
			case "repo":
				f.cfg.Repo = nil
				expected = "repo 沒設定"
			}
			got, err := f.publish(s7Version)
			if err != nil || got.Kind != OutcomeFailed || !strings.Contains(got.Error, expected) {
				t.Fatalf("publish = %+v, %v, want failure %q", got, err, expected)
			}
			row := f.row(s7Version, "judged", 0)
			if row.PublishError == nil || *row.PublishError != got.Error {
				t.Fatalf("stored error = %v, want %q", row.PublishError, got.Error)
			}
			f.gh.want(t, calls...)
		})
	}
}

func TestS7AProposalCannotCommentOnAnUnknownIssue(t *testing.T) {
	f := newS7Publish(t)
	unknown := int64(7)
	f.seed(s7Version, []string{"guard"}, &unknown)
	f.wantOutcome(s7Version, Outcome{Kind: OutcomePublished, Created: 1})
	f.gh.want(t, "auth status", "labelled", s7Search(s7Marker), "issue create")
	f.wantRef(f.row(s7Version, "published", 1).Issues[0], s7Marker, 101, false)
}

func TestS7AllProposalsPublishWithTheGuardFirst(t *testing.T) {
	f := newS7Publish(t)
	f.seed(s7Version, []string{"adopt", "adopt", "adopt", "adopt", "adopt", "guard"}, nil)
	f.wantOutcome(s7Version, Outcome{Kind: OutcomePublished, Created: 6})
	refs := f.row(s7Version, "published", 6).Issues
	var calls = []string{"auth status", "labelled"}
	for n, entry := range []int{5, 0, 1, 2, 3, 4} {
		marker := fmt.Sprintf("claude@2.1.277#entry-%d", entry)
		calls = append(calls, s7Search(marker), "issue create")
		f.wantRef(refs[n], marker, int64(101+n), false)
	}
	f.gh.want(t, calls...)
}
