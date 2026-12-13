package start

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/herdr"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/setup"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/transcript"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/muse"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/tools"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

const localHost = "local"

type NativeResumeFailure struct {
	Reason    string
	SessionID *string
}

type resumePlan struct {
	SessionID string
	Args      []string
}

func (s *Service) grokLatestFacts(ctx context.Context, bot db.Bot, host string) (GrokLatestFacts, error) {
	var facts GrokLatestFacts
	project, err := s.project(ctx, bot.ProjectID)
	if err != nil {
		return facts, err
	}
	if project == nil {
		return facts, errors.New("project not found")
	}
	cwd := BotCwd(bot, *project)
	key, ok := GrokSessionDirKey(cwd)
	if !ok {
		return facts, fmt.Errorf("cwd `%s` has characters whose grok encoding is unverified", cwd)
	}
	var others int64
	if _, err := s.queryRow(ctx, sqlOtherGrokBotsInCwd, []any{bot.ID, host, cwd}, &others); err != nil {
		return facts, err
	}
	conv, err := s.conversationID(ctx, bot.ID)
	if err != nil {
		return facts, err
	}
	var said int64
	if _, err := s.queryRow(ctx, sqlSaidCount, []any{conv}, &said); err != nil {
		return facts, err
	}
	facts.HadConversation, facts.OtherGrokBotsInCwd = said > 0, others
	if !facts.HadConversation || others > 0 {
		return facts, nil
	}
	fence, err := s.d.Hosts.Fence(ctx, host)
	if err != nil {
		return facts, err
	}
	if fence == nil {
		return facts, fmt.Errorf("unknown host `%s`", host)
	}
	home, err := s.d.Hosts.Home(ctx, *fence)
	if err != nil {
		return facts, err
	}
	env := map[string]string{}
	if v, err := serdejson.DecodeAny(bot.EnvJSON); err == nil {
		if m, ok := v.(map[string]any); ok {
			for k, x := range m {
				if s, ok := x.(string); ok {
					env[k] = s
				}
			}
		}
	}
	grokHome := setup.GrokHome(env, home)
	if !strings.HasPrefix(grokHome, "/") {
		return facts, fmt.Errorf("GROK_HOME `%s` is not absolute", grokHome)
	}
	script := tools.LoginAbsSh("grok") + "; \"$p\" --version; echo " + grokProbeMark + "; for d in " +
		herdr.ShQuote(grokHome+"/sessions/"+key) + "/*/; do [ -d \"$d\" ] && echo S; done; :"
	out, err := s.d.Hosts.Stdout(ctx, host, script, 5*time.Second, "grok --version")
	if err != nil {
		return facts, err
	}
	facts.Version, facts.SessionsInCwd = ParseGrokProbe(out)
	return facts, nil
}

func (s *Service) grokResumeLatest(ctx context.Context, bot db.Bot, host string) bool {
	facts, err := s.grokLatestFacts(ctx, bot, host)
	if err != nil {
		slog.Warn("grok --resume=-1 fallback not checkable; not using it", "bot", bot.Name, "error", err)
		return false
	}
	ok := GrokResumeLatestAllowed(facts)
	slog.Info("grok has no recorded session; checked the --resume=-1 fallback", "bot", bot.Name, "facts", facts, "ok", ok)
	return ok
}

func (s *Service) agyConversationArchived(ctx context.Context, bot db.Bot, host, sessionID string) bool {
	if kinds.Harness(bot.Kind) != "agy" || !transcript.AgyValidSessionID(strings.TrimSpace(sessionID)) {
		return false
	}
	fence, err := s.d.Hosts.Fence(ctx, host)
	if err != nil || fence == nil {
		slog.Debug("agy archived check: unknown host, resuming anyway", "bot", bot.Name, "host", host, "error", err)
		return false
	}
	home, err := s.d.Hosts.Home(ctx, *fence)
	if err != nil || home == "" {
		slog.Debug("agy archived check: home unknown, resuming anyway", "bot", bot.Name, "host", host, "error", err)
		return false
	}
	if name := strings.TrimSpace(str(bot.Identity)); name != "" {
		if id := s.d.Identities.ForHost(ctx, host, name); id != nil && id.Kind == "agy" {
			if v, ok := tools.AgyIdentityHome(id.Env); ok {
				home = config.ExpandHome(v, home)
			}
		}
	}
	ann := home + "/.gemini/antigravity-cli/annotations/" + strings.TrimSpace(sessionID) + ".pbtxt"
	script := "f=" + herdr.ShQuote(ann) + "; [ -f \"$f\" ] && cat \"$f\"; :"
	out, err := s.d.Hosts.Stdout(ctx, host, script, 5*time.Second, "agy annotations")
	if err != nil {
		slog.Debug("agy archived check failed, resuming anyway", "bot", bot.Name, "error", err)
		return false
	}
	return transcript.AgyAnnotationsArchived(out)
}

func (s *Service) NativeResumePlan(ctx context.Context, bot db.Bot, host string, includeActive bool, override *string) (*resumePlan, *NativeResumeFailure, error) {
	var sid, transcript sql.NullString
	found := false
	var err error
	switch {
	case override != nil:
		sid = sql.NullString{String: *override, Valid: true}
		_, err = s.queryRow(ctx, sqlOverrideTranscript, []any{bot.ID, *override}, &transcript)
		found = true
	case includeActive:
		found, err = s.queryRow(ctx, sqlLatestActiveSession, []any{bot.ID}, &sid, &transcript)
	default:
		found, err = s.queryRow(ctx, sqlLastNativeSession, []any{bot.ID}, &sid, &transcript)
	}
	if err != nil {
		return nil, nil, up(err)
	}
	if !found || strings.TrimSpace(sid.String) == "" {
		if bot.Kind == "grok" && override == nil && s.grokResumeLatest(ctx, bot, host) {
			return &resumePlan{SessionID: GrokResumeLatest, Args: []string{"--resume=" + GrokResumeLatest}}, nil, nil
		}
		return nil, &NativeResumeFailure{Reason: "no_session_id"}, nil
	}
	session := sid.String
	if kinds.Harness(bot.Kind) == "claude" && (transcriptread.Preserved(transcript.String) || transcriptread.Preserved(session)) {
		return nil, &NativeResumeFailure{Reason: "transcript_missing", SessionID: &session}, nil
	}
	if !includeActive && kinds.Harness(bot.Kind) == "claude" {
		s.d.Transcripts.RewindAnchor(ctx, session)
	}
	if transcript.Valid && strings.TrimSpace(transcript.String) != "" {
		if why := s.stageCrossIdentityTranscript(ctx, bot, host, transcript.String); why != "" {
			return nil, &NativeResumeFailure{Reason: why, SessionID: &session}, nil
		}
	}
	args, why := resumeArgsByKind(bot.Kind, session)
	if why != "" {
		return nil, &NativeResumeFailure{Reason: why, SessionID: &session}, nil
	}
	if s.agyConversationArchived(ctx, bot, host, session) {
		return nil, &NativeResumeFailure{Reason: "conversation_archived", SessionID: &session}, nil
	}
	return &resumePlan{SessionID: session, Args: args}, nil, nil
}

func (s *Service) IdentityConfigDir(ctx context.Context, host string, identity *string) (string, error) {
	fence, err := s.d.Hosts.Fence(ctx, host)
	if err != nil {
		return "", err
	}
	if fence == nil {
		return "", fmt.Errorf("unknown host `%s`", host)
	}
	return s.identityConfigDirForFence(ctx, host, identity, *fence)
}

func (s *Service) identityConfigDirForFence(ctx context.Context, host string, identity *string, fence ports.HostFence) (string, error) {
	home, err := s.d.Hosts.Home(ctx, fence)
	if err != nil {
		return "", err
	}
	if ok, err := s.d.Hosts.IsCurrent(ctx, fence); err != nil || !ok {
		return "", fmt.Errorf("host `%s` changed while resolving HOME", host)
	}
	if name := strings.TrimSpace(str(identity)); name != "" {
		if i := s.d.Identities.ForHost(ctx, host, name); i != nil {
			if v, ok := i.Env["CLAUDE_CONFIG_DIR"]; ok {
				return config.ExpandHome(v, home), nil
			}
		}
	}
	return home + "/.claude", nil
}

func (s *Service) stageCrossIdentityTranscript(ctx context.Context, bot db.Bot, host, transcript string) string {
	if transcriptread.Preserved(transcript) {
		return "transcript_missing"
	}
	if kinds.Harness(bot.Kind) != "claude" {
		return ""
	}
	if host == localHost {
		newDir, err := s.IdentityConfigDir(ctx, localHost, bot.Identity)
		if err == nil && muse.IsMetaClaudeBot(bot.Kind, str(bot.Model)) {
			if home := s.d.Identities.LocalHome(); home != "" {
				newDir = muse.ClaudeAPIConfigDir(home)
			}
		}
		if err != nil {
			slog.Warn("identity switch：無法確認本機 HOME，改開新對話", "bot", bot.Name, "error", err)
			return "transcript_missing"
		}
		return s.d.Transcripts.StageLocal(ctx, bot.Name, transcript, newDir+"/projects")
	}
	return s.stageCrossIdentityTranscriptRemote(ctx, bot, host, transcript)
}

func (s *Service) stageCrossIdentityTranscriptRemote(ctx context.Context, bot db.Bot, host, transcript string) string {
	if !s.d.Transcripts.HasClaudeShape(transcript) {
		slog.Warn("identity switch：遠端來源不是 projects/<cwd>/<id>.jsonl，不複製，改開新對話", "bot", bot.Name, "host", host, "transcript", transcript)
		return "transcript_missing"
	}
	cwdDir, fname := path.Split(transcript)
	cwdDir = strings.TrimSuffix(cwdDir, "/")
	oldProjects, cwdKey := path.Split(cwdDir)
	oldProjects = strings.TrimSuffix(oldProjects, "/")
	if fname == "" || cwdKey == "" || oldProjects == "" {
		return "transcript_missing"
	}
	fence, err := s.d.Hosts.Fence(ctx, host)
	if err != nil || fence == nil {
		slog.Warn("identity switch：主機沒連線，改開新對話", "bot", bot.Name, "host", host)
		return "transcript_missing"
	}
	newDir, err := s.identityConfigDirForFence(ctx, host, bot.Identity, *fence)
	if err != nil {
		slog.Warn("identity switch：無法確認遠端身份目錄，改開新對話", "bot", bot.Name, "host", host, "error", err)
		return "transcript_missing"
	}
	var stem *string
	if i := strings.LastIndex(fname, "."); i > 0 {
		st := fname[:i]
		stem = &st
	} else {
		st := fname
		stem = &st
	}
	script := remoteStageScript(oldProjects, newDir+"/projects", cwdKey, fname, stem)
	out, current, err := s.d.Hosts.ExecIfCurrent(ctx, *fence, script)
	if !current {
		slog.Warn("identity switch：搬檔前主機權威已變更，改開新對話", "bot", bot.Name, "host", host)
		return "transcript_missing"
	}
	if err != nil {
		slog.Warn("identity switch：搬遠端 session 檔的 ssh 指令失敗，改開新對話", "bot", bot.Name, "host", host, "error", err)
		return "transcript_missing"
	}
	if why := parseStageOutput(out); why != "" {
		slog.Warn("identity switch：遠端搬 session 檔失敗，改開新對話", "bot", bot.Name, "host", host, "output", strings.TrimSpace(out))
		return why
	}
	slog.Info("identity switch：遠端 session 檔已搬到新身份的 projects 目錄，可以接回對話", "bot", bot.Name, "host", host)
	return ""
}

func (s *Service) resolveHostIdentity(ctx context.Context, host, idn string) (*ports.IdentityInfo, error) {
	if i := s.d.Identities.ForHost(ctx, host, idn); i != nil {
		return i, nil
	}
	if err := s.d.Identities.EnsureHostToolsDetected(ctx, host); err != nil {
		return nil, upstream(fmt.Sprintf("主機 %s 工具與身份尚在偵測中，暫時無法驗證身份 `%s`（%s）；請稍後重試", host, idn, err))
	}
	if i := s.d.Identities.ForHost(ctx, host, idn); i != nil {
		return i, nil
	}
	return nil, conflict("identity is not known on this host", map[string]any{
		"identity": idn, "host": host,
		"hint": fmt.Sprintf("主機 %s 沒有 `%s` 這個身份（config.toml 的 [[identities]] 或該機 zshrc 的 ccN alias）；先在那台建好，或到主機設定按「重新偵測」", host, idn),
	})
}

func (s *Service) project(ctx context.Context, id string) (p *db.Project, err error) {
	err = s.read(func(q db.CoreConn) (err error) {
		p, err = db.ProjectByID(ctx, q, id)
		return err
	})
	return p, err
}
