package deploywhatsnew

import (
	"context"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/deploynow"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

const (
	SourceSummary  = "summary"
	SourceFallback = "fallback"
	SourceEmpty    = "empty"

	maxCommits         = 200
	maxFallbackItems   = 5
	lastDeployFile     = "last-deploy.json"
	lastDeployMaxBytes = 1 << 20
	shortSHALen        = 9
)

var (
	excludedSubjectRe = regexp.MustCompile(`(?i)^(docs|test|tests|chore|ci|style|build)(\([^)]*\))?!?:`)
	prefixStripRe     = regexp.MustCompile(`(?i)^[a-z][a-z0-9_-]*(\([^)]*\))?!?:\s*`)
)

type Summarizer interface {
	SummarizeWhatsNew(ctx context.Context, fromFull, toFull, lang string, subjects []string, retry bool) ([]string, string, bool)
}

type Reply struct {
	From         string   `json:"from"`
	To           string   `json:"to"`
	Lang         string   `json:"lang"`
	Source       string   `json:"source"`
	Items        []string `json:"items"`
	Total        int      `json:"total"`
	More         int      `json:"more"`
	RetryRefused string   `json:"retry_refused,omitempty"`
}

type Service struct {
	Git            deploynow.Git
	FS             ports.LocalFS
	Exe            func() string
	RepoDir        string
	DataDir        string
	RunningSHAFull string

	mu         sync.RWMutex
	summarizer Summarizer
}

func (s *Service) SetSummarizer(sum Summarizer) {
	s.mu.Lock()
	s.summarizer = sum
	s.mu.Unlock()
}

func (s *Service) getSummarizer() Summarizer {
	s.mu.RLock()
	sum := s.summarizer
	s.mu.RUnlock()
	return sum
}

func ValidSHA(sha string) bool {
	if len(sha) < 7 || len(sha) > 40 {
		return false
	}
	for i := 0; i < len(sha); i++ {
		c := sha[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}

func NormalizeLang(lang string) string {
	l := strings.ToLower(strings.TrimSpace(lang))
	if l == "en" || strings.HasPrefix(l, "en-") {
		return "en"
	}
	return "zh-TW"
}

func shortSHA(sha string) string {
	if len(sha) <= shortSHALen {
		return sha
	}
	return sha[:shortSHALen]
}

func (s *Service) repo() string {
	if s.RepoDir != "" {
		return s.RepoDir
	}
	if s.Exe != nil {
		return deploynow.RepoDir(s.Exe())
	}
	return ""
}

func (s *Service) gitRun(ctx context.Context, repo string, args ...string) (deploynow.Output, error) {
	if s.Git == nil {
		return deploynow.Output{}, &ports.LcError{Kind: ports.LcUpstream, Message: "git not wired"}
	}
	return s.Git.Run(ctx, repo, args...)
}

func (s *Service) resolveCommit(ctx context.Context, repo, rev string) (string, bool) {
	if rev == "" || strings.HasPrefix(rev, "-") {
		return "", false
	}
	out, err := s.gitRun(ctx, repo, "rev-parse", "--verify", "--quiet", rev+"^{commit}")
	if err != nil || !out.Success() {
		return "", false
	}
	sha := strings.TrimSpace(strings.ToValidUTF8(string(out.Stdout), ""))
	return sha, sha != ""
}

func (s *Service) isAncestor(ctx context.Context, repo, older, newer string) (bool, error) {
	out, err := s.gitRun(ctx, repo, "merge-base", "--is-ancestor", older, newer)
	if err != nil {
		return false, err
	}
	if out.Success() {
		return true, nil
	}
	if out.Exited && out.Code == 1 {
		return false, nil
	}
	return false, &ports.LcError{Kind: ports.LcUpstream, Message: "git merge-base failed"}
}

func (s *Service) previousDeploySHA(ctx context.Context) string {
	if s.FS == nil || s.DataDir == "" {
		return ""
	}
	raw, err := s.FS.ReadFile(ctx, filepath.Join(s.DataDir, lastDeployFile), lastDeployMaxBytes)
	if err != nil || !utf8.Valid(raw) {
		return ""
	}
	v, err := serdejson.DecodeAny(string(raw))
	if err != nil {
		return ""
	}
	m, _ := v.(map[string]any)
	prev, _ := m["previous"].(map[string]any)
	sha, _ := prev["sha"].(string)
	sha = strings.TrimSpace(sha)
	if !ValidSHA(sha) {
		return ""
	}
	return sha
}

func isExcludedSubject(subject string) bool {
	return excludedSubjectRe.MatchString(strings.TrimSpace(subject))
}

func isExcludedFile(path string) bool {
	p := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(path)), "./")
	if p == "" {
		return true
	}
	if strings.HasPrefix(p, "docs/") || strings.HasPrefix(p, ".github/") || strings.HasPrefix(p, "web/src/testing/") {
		return true
	}
	if strings.Contains(p, "/testdata/") || strings.HasPrefix(p, "testdata/") {
		return true
	}
	if strings.HasSuffix(p, ".md") || strings.HasSuffix(p, "_test.go") ||
		strings.HasSuffix(p, ".test.ts") || strings.HasSuffix(p, ".test.tsx") ||
		strings.HasSuffix(p, ".test.js") || strings.HasSuffix(p, ".test.mjs") ||
		strings.HasSuffix(p, ".spec.ts") || strings.HasSuffix(p, ".spec.tsx") ||
		strings.HasSuffix(p, "_test.sh") || strings.HasSuffix(p, "_test.py") {
		return true
	}
	base := filepath.Base(p)
	switch base {
	case ".gitignore", ".editorconfig", ".prettierrc", "agents.md", "claude.md", "readme.md":
		return true
	}
	if strings.HasPrefix(p, "scripts/ci") || strings.HasPrefix(p, "scripts/ops/ubuntu-ci") {
		return true
	}
	return false
}

func parseSubjects(raw string) []string {
	var out []string
	for _, entry := range strings.Split(raw, "\x1e") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		lines := strings.Split(entry, "\n")
		header := strings.TrimSuffix(lines[0], "\r")
		_, subject, ok := strings.Cut(header, "\x1f")
		if !ok {
			continue
		}
		subject = strings.TrimSpace(subject)
		if subject == "" || isExcludedSubject(subject) {
			continue
		}
		var files []string
		for _, fl := range lines[1:] {
			fl = strings.TrimSpace(strings.TrimSuffix(fl, "\r"))
			if fl != "" {
				files = append(files, fl)
			}
		}
		if len(files) == 0 {
			continue
		}
		hasNonExcluded := false
		for _, fl := range files {
			if !isExcludedFile(fl) {
				hasNonExcluded = true
				break
			}
		}
		if !hasNonExcluded {
			continue
		}
		out = append(out, subject)
	}
	return out
}

func sanitizePlain(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			b.WriteByte(' ')
		case r < 0x20 || r == 0x7f:
			continue
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

func CleanSubject(subject string) string {
	s := sanitizePlain(subject)
	if stripped := strings.TrimSpace(prefixStripRe.ReplaceAllString(s, "")); stripped != "" {
		return stripped
	}
	return s
}

func fallbackItems(subjects []string) ([]string, int, int) {
	cleaned := make([]string, 0, len(subjects))
	for _, subj := range subjects {
		if c := CleanSubject(subj); c != "" {
			cleaned = append(cleaned, c)
		}
	}
	total := len(cleaned)
	if total <= maxFallbackItems {
		return cleaned, total, 0
	}
	return cleaned[:maxFallbackItems], total, total - maxFallbackItems
}

func (s *Service) WhatsNew(ctx context.Context, fromParam, toParam, langParam string, retry bool) (Reply, error) {
	lang := NormalizeLang(langParam)
	from := strings.TrimSpace(fromParam)
	explicit := from != "" && !strings.EqualFold(from, deploynow.UnknownSHA)
	if explicit && !ValidSHA(from) {
		return Reply{}, &ports.LcError{Kind: ports.LcBad, Message: "from must be 7 to 40 hex characters"}
	}
	to := strings.TrimSpace(toParam)
	explicitTo := to != ""
	if explicitTo && !ValidSHA(to) {
		return Reply{}, &ports.LcError{Kind: ports.LcBad, Message: "to must be 7 to 40 hex characters"}
	}
	repo := s.repo()
	var toFull string
	if explicitTo {
		if repo == "" || s.Git == nil {
			return Reply{From: "", To: shortSHA(to), Lang: lang, Source: SourceEmpty, Items: []string{}}, nil
		}
		var ok bool
		toFull, ok = s.resolveCommit(ctx, repo, to)
		if !ok {
			return Reply{}, &ports.LcError{Kind: ports.LcBad, Message: "to commit is not in repository"}
		}
		originMain, ok := s.resolveCommit(ctx, repo, "origin/main")
		if !ok {
			return Reply{}, &ports.LcError{Kind: ports.LcBad, Message: "origin/main is not in repository"}
		}
		onMain, err := s.isAncestor(ctx, repo, toFull, originMain)
		if err != nil {
			return Reply{}, err
		}
		if !onMain {
			return Reply{}, &ports.LcError{Kind: ports.LcBad, Message: "to commit is not on origin/main"}
		}
	} else {
		running := strings.TrimSpace(s.RunningSHAFull)
		if running == "" || running == deploynow.UnknownSHA {
			return Reply{From: "", To: deploynow.UnknownSHA, Lang: lang, Source: SourceEmpty, Items: []string{}}, nil
		}
		if repo == "" || s.Git == nil {
			return Reply{From: "", To: shortSHA(running), Lang: lang, Source: SourceEmpty, Items: []string{}}, nil
		}
		var ok bool
		toFull, ok = s.resolveCommit(ctx, repo, running)
		if !ok {
			return Reply{From: "", To: shortSHA(running), Lang: lang, Source: SourceEmpty, Items: []string{}}, nil
		}
	}
	if !explicit {
		from = s.previousDeploySHA(ctx)
		if from == "" {
			return Reply{From: "", To: shortSHA(toFull), Lang: lang, Source: SourceEmpty, Items: []string{}}, nil
		}
	}
	fromFull, ok := s.resolveCommit(ctx, repo, from)
	if !ok {
		if explicit {
			return Reply{}, &ports.LcError{Kind: ports.LcBad, Message: "from commit is not in repository"}
		}
		return Reply{From: "", To: shortSHA(toFull), Lang: lang, Source: SourceEmpty, Items: []string{}}, nil
	}
	anc, err := s.isAncestor(ctx, repo, fromFull, toFull)
	if err != nil {
		return Reply{}, err
	}
	if !anc {
		if explicit {
			return Reply{}, &ports.LcError{Kind: ports.LcBad, Message: "from commit is not an ancestor of target version"}
		}
		return Reply{From: "", To: shortSHA(toFull), Lang: lang, Source: SourceEmpty, Items: []string{}}, nil
	}
	if fromFull == toFull {
		return Reply{From: shortSHA(fromFull), To: shortSHA(toFull), Lang: lang, Source: SourceEmpty, Items: []string{}}, nil
	}
	out, err := s.gitRun(ctx, repo, "log", "--no-merges", "-n", "200", "--name-only", "--format=%x1e%H%x1f%s", fromFull+".."+toFull)
	if err != nil {
		return Reply{}, err
	}
	if !out.Success() {
		return Reply{From: shortSHA(fromFull), To: shortSHA(toFull), Lang: lang, Source: SourceEmpty, Items: []string{}}, nil
	}
	subjects := parseSubjects(strings.ToValidUTF8(string(out.Stdout), ""))
	if len(subjects) == 0 {
		return Reply{From: shortSHA(fromFull), To: shortSHA(toFull), Lang: lang, Source: SourceEmpty, Items: []string{}}, nil
	}
	var refused string
	if sum := s.getSummarizer(); sum != nil {
		items, why, ok := sum.SummarizeWhatsNew(ctx, fromFull, toFull, lang, subjects, retry)
		if ok && len(items) > 0 {
			return Reply{
				From:   shortSHA(fromFull),
				To:     shortSHA(toFull),
				Lang:   lang,
				Source: SourceSummary,
				Items:  items,
				Total:  len(subjects),
				More:   0,
			}, nil
		}
		refused = why
	}
	items, total, more := fallbackItems(subjects)
	return Reply{
		From:         shortSHA(fromFull),
		To:           shortSHA(toFull),
		Lang:         lang,
		Source:       SourceFallback,
		Items:        items,
		Total:        total,
		More:         more,
		RetryRefused: refused,
	}, nil
}
