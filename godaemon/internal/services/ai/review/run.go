package review

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/claudeapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/triageledger"
)

type BinaryDiff struct {
	Script string
	Old    string
	New    string
}

type Job struct {
	Kind       string
	To         string
	From       string
	Changelog  string
	SourceURL  string
	Criteria   string
	BinaryDiff *BinaryDiff
}

type Config struct {
	Enabled   bool
	UseKnown  bool
	Model     string
	Effort    string
	Endpoint  string
	TimeoutMS uint64
	KeyFile   string
}

type Completer interface {
	Complete(ctx context.Context, req claudeapi.UseRequest, opt claudeapi.Options) (claudeapi.Reply, *claudeapi.Error)
}

type Started int

const (
	Spawned Started = iota
	Existing
)

type Service struct {
	API     Completer
	Config  func(ctx context.Context) Config
	Keys    claudeapi.Keys
	Triage  func(ctx context.Context, kind, version string) *triageledger.Row
	Diff    func(ctx context.Context, d BinaryDiff) string
	Spawn   func(run func(ctx context.Context))
	Notify  func(ctx context.Context, version string)
	Files   ports.LocalFS
	Clock   ports.Clock
	DataDir string

	gate sync.Mutex
}

func optional(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func Fingerprint(job Job, cfg Config) string {
	var model, effort any
	if cfg.UseKnown {
		model, effort = cfg.Model, cfg.Effort
	}
	input := []any{job.Kind, optional(job.From), job.To, job.Changelog, job.Criteria, System, model, effort, cfg.Endpoint, cfg.TimeoutMS, cfg.KeyFile, maxTokens, OutputSchema()}
	raw, _ := serdejson.MarshalSorted(input)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (s *Service) Ready(ctx context.Context) bool {
	cfg := s.Config(ctx)
	if !cfg.Enabled || !cfg.UseKnown {
		return false
	}
	_, err := s.Keys.ReadKey(ctx, cfg.KeyFile)
	return err == nil
}

func (s *Service) LoadJob(ctx context.Context, job Job) (Record, bool) {
	if rec, ok := LoadFingerprint(ctx, s.Files, s.DataDir, Fingerprint(job, s.Config(ctx))); ok {
		return rec, true
	}
	rec, ok := Load(ctx, s.Files, s.DataDir, job.Kind, job.To)
	return rec, ok && rec.Fingerprint == ""
}

func (s *Service) Start(ctx context.Context, job Job, auto bool) (Started, error) {
	s.gate.Lock()
	defer s.gate.Unlock()
	cfg := s.Config(ctx)
	fp := Fingerprint(job, cfg)
	now := s.Clock.Now()
	if rec, ok := Load(ctx, s.Files, s.DataDir, job.Kind, job.To); ok && rec.Fingerprint == "" && LiveState(rec, now) != "" {
		return Existing, nil
	}
	if raw, err := s.Files.ReadFile(ctx, fingerprintPath(s.DataDir, fp), ledgerCap); err == nil {
		rec, err := parseRecord(raw)
		if err != nil {
			return Existing, err
		}
		if auto || LiveState(rec, now) != "" {
			return Existing, Save(ctx, s.Files, s.DataDir, rec)
		}
	}
	rec := blank(job)
	rec.Fingerprint = fp
	if cfg.UseKnown {
		rec.Model = &cfg.Model
	}
	if err := Save(ctx, s.Files, s.DataDir, rec); err != nil {
		return Existing, err
	}
	s.Spawn(func(ctx context.Context) {
		s.run(ctx, job, fp)
		if s.Notify != nil {
			s.Notify(ctx, job.To)
		}
	})
	return Spawned, nil
}

func blank(job Job) Record {
	rec := Record{Kind: job.Kind, Version: job.To, Status: "pending", AskedAt: db.Now()}
	if job.From != "" {
		rec.FromVersion = &job.From
	}
	return rec
}

type analysis struct {
	text  string
	model string
	usage *claudeapi.Usage
}

func (s *Service) run(ctx context.Context, job Job, fp string) bool {
	triage := ""
	if s.Triage != nil {
		triage = TriageDigest(s.Triage(ctx, job.Kind, job.To))
	}
	diff := ""
	if job.BinaryDiff != nil && s.Diff != nil {
		diff = s.Diff(ctx, *job.BinaryDiff)
	}
	prompt := BuildPrompt(Inputs{Kind: job.Kind, To: job.To, From: job.From, Changelog: job.Changelog, SourceURL: job.SourceURL, Criteria: job.Criteria, BinaryDiff: diff, Triage: triage})
	var done *analysis
	failure := "analysis_failed"
	for attempt := 0; attempt < 3; attempt++ {
		if strings.TrimSpace(job.Changelog) == "" || strings.TrimSpace(job.Criteria) == "" {
			failure = "missing_analysis_input"
			break
		}
		sys := System
		reply, err := s.API.Complete(ctx, claudeapi.UseRequest{UseCase: UseCase, System: &sys, Prompt: prompt, MaxTokens: maxTokens, Format: OutputSchema()}, claudeapi.Options{})
		switch {
		case err != nil:
			failure = string(err.Kind)
		case reply.StopReason != "end_turn":
			failure = "incomplete_output"
		default:
			text, code := ValidateAndRender(reply.Text, job.Kind, reply.Model, diff != "", triage != "")
			if code == "" {
				done = &analysis{text: text, model: reply.Model, usage: reply.Usage}
			} else {
				failure = "bad_format:" + code
			}
		}
		if done != nil {
			break
		}
		if attempt < 2 {
			prompt += fmt.Sprintf("\nPrevious attempt failed validation or API processing: %s. Correct the response and return the required JSON.\n", failure)
		}
	}
	if done == nil && ctx.Err() != nil {
		return false
	}
	persist, stop := claudeapi.PersistContext(ctx)
	defer stop()
	s.gate.Lock()
	defer s.gate.Unlock()
	rec, ok := LoadFingerprint(persist, s.Files, s.DataDir, fp)
	if !ok {
		rec = blank(job)
	}
	now := db.Now()
	rec.Fingerprint, rec.AnsweredAt = fp, &now
	if done == nil {
		rec.Status, rec.ErrorKind, rec.FellBack = "failed", &failure, false
		_ = Save(persist, s.Files, s.DataDir, rec)
		return false
	}
	rec.Status, rec.Result, rec.Model, rec.InputTokens, rec.OutputTokens = "completed", &done.text, &done.model, nil, nil
	if done.usage != nil {
		rec.InputTokens, rec.OutputTokens = done.usage.InputTokens, done.usage.OutputTokens
	}
	_ = Save(persist, s.Files, s.DataDir, rec)
	if job.Kind == "herdr" {
		s.markHerdrKickDone(persist, job.To)
	}
	return true
}

func (s *Service) markHerdrKickDone(ctx context.Context, version string) {
	dir := filepath.Join(s.DataDir, "supervisor", "AGM")
	if st, err := s.Files.Stat(ctx, dir); err != nil || !st.IsDir() {
		return
	}
	_ = s.Files.WriteFileAtomic(ctx, filepath.Join(dir, "herdr-update.last"), []byte(version+"\n"), 0o644)
}
