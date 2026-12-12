package miscwrites

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumbody"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/judge"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/projection"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rustio"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/responder"
)

const maxClaimChars = 500

type ConfigStore interface {
	Get() (config.Config, error)
	Update(ctx context.Context, edit func(*config.Config) error) error
}

type KeyReader interface {
	ReadKey(ctx context.Context, path string) (string, error)
}

type JudgeSettings struct {
	Config ConfigStore
	Keys   KeyReader
	Files  ports.LocalFS
}

type judgeSettingsBody struct {
	Enabled  *bool     `json:"enabled" serde:"default"`
	Projects *[]string `json:"projects" serde:"default"`
	Token    *string   `json:"token" serde:"default"`
}

func (judgeSettingsBody) String() string { return "judgeSettingsBody{redacted}" }

func (judgeSettingsBody) GoString() string { return "judgeSettingsBody{redacted}" }

func (judgeSettingsBody) LogValue() slog.Value {
	return slog.StringValue("judgeSettingsBody{redacted}")
}

func putJudgeSettings(rt *Runtime, r *http.Request) (response, error) {
	var in judgeSettingsBody
	if err := axumbody.Decode(r, &in); err != nil {
		return response{}, err
	}
	out, err := rt.Judge.put(context.WithoutCancel(r.Context()), in)
	return response{status: http.StatusOK, body: out}, err
}

func (j *JudgeSettings) keyStatus(ctx context.Context, path string) (string, bool) {
	_, err := j.Keys.ReadKey(ctx, path)
	if err == nil {
		return "", true
	}
	if cause := errors.Unwrap(err); cause != nil {
		return "key file unreadable: " + rustio.Format(cause), false
	}
	return err.Error(), false
}

type stagedKey struct {
	files     ports.LocalFS
	tmp, dest string
}

func (s *stagedKey) publish(ctx context.Context) error {
	if err := s.files.Rename(ctx, s.tmp, s.dest); err != nil {
		return err
	}
	s.tmp = ""
	return nil
}

func (s *stagedKey) discard(ctx context.Context) {
	if s.tmp == "" {
		return
	}
	_ = s.files.Remove(ctx, s.tmp)
}

func (j *JudgeSettings) stageKey(ctx context.Context, path, key string) (*stagedKey, error) {
	key = strings.TrimSpace(key)
	if key == "" || strings.ContainsFunc(key, func(c rune) bool { return unicode.IsSpace(c) || unicode.IsControl(c) }) {
		return nil, errors.New("key must be one line without spaces")
	}
	dest := config.ExpandHome(path, os.Getenv("HOME"))
	dir := filepath.Dir(dest)
	if err := j.Files.MkdirAll(ctx, dir, 0o755); err != nil {
		return nil, errors.New(rustio.Format(err))
	}
	tmp := filepath.Join(dir, "."+db.NewULID()+".tmp")
	if err := j.Files.WriteFileAtomic(ctx, tmp, []byte(key+"\n"), 0o600); err != nil {
		_ = j.Files.Remove(ctx, tmp)
		return nil, errors.New(rustio.Format(err))
	}
	return &stagedKey{files: j.Files, tmp: tmp, dest: dest}, nil
}

func cleanProjects(in []string) []string {
	out := make([]string, 0, len(in))
	for _, p := range in {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (j *JudgeSettings) put(ctx context.Context, in judgeSettingsBody) (map[string]any, error) {
	cfg, err := j.Config.Get()
	if err != nil {
		return nil, upstream(err)
	}
	prev := cfg.Judge
	var staged *stagedKey
	checked := prev.KeyFile
	if in.Token != nil && strings.TrimSpace(*in.Token) != "" {
		if staged, err = j.stageKey(ctx, prev.KeyFile, *in.Token); err != nil {
			return nil, bad(err.Error())
		}
		defer staged.discard(ctx)
		checked = staged.tmp
	}
	if in.Enabled != nil && *in.Enabled {
		if reason, ok := j.keyStatus(ctx, checked); !ok {
			return nil, &ports.LcError{Kind: ports.LcConflict, Body: map[string]any{"error": "needs_key", "reason": reason}}
		}
	}
	err = j.Config.Update(ctx, func(c *config.Config) error {
		if in.Enabled != nil {
			c.Judge.Enabled = *in.Enabled
		}
		if in.Projects != nil {
			c.Judge.Projects = cleanProjects(*in.Projects)
		}
		return nil
	})
	if err != nil {
		return nil, projection.CfgErr(err)
	}
	if staged != nil {
		if err := staged.publish(ctx); err != nil {
			if undo := j.Config.Update(ctx, func(c *config.Config) error {
				c.Judge.Enabled, c.Judge.Projects = prev.Enabled, prev.Projects
				return nil
			}); undo != nil {
				slog.Warn("judge settings were not restored after the key publish failed", "error", undo)
			}
			return nil, &ports.LcError{Kind: ports.LcUpstream, Message: "key publish failed: " + rustio.Format(err)}
		}
	}
	return j.view(ctx)
}

func (j *JudgeSettings) view(ctx context.Context) (map[string]any, error) {
	cfg, err := j.Config.Get()
	if err != nil {
		return nil, upstream(err)
	}
	projects := cfg.Judge.Projects
	if projects == nil {
		projects = []string{}
	}
	out := map[string]any{"enabled": cfg.Judge.Enabled, "projects": projects, "model": cfg.Judge.Model, "key_present": true, "key_error": nil}
	if reason, ok := j.keyStatus(ctx, cfg.Judge.KeyFile); !ok {
		out["key_present"], out["key_error"] = false, reason
	}
	return out, nil
}

type Collision struct {
	Store    *db.CoreStore
	Schedule func(ctx context.Context, ask judge.ClaimAsk)
}

type collisionBody struct {
	Issue      *uint64 `json:"issue" serde:"default"`
	Title      string  `json:"title"`
	Child      string  `json:"child"`
	ChildBotID *string `json:"child_bot_id" serde:"default"`
	ClaimID    *string `json:"claim_id" serde:"default"`
	Branch     *string `json:"branch" serde:"default"`
}

func trimmed(s *string) string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(*s)
}

func proofOf(h http.Header) responder.Proof {
	first := func(name string) *string {
		values := h.Values(name)
		if len(values) == 0 {
			return nil
		}
		v := values[0]
		if strings.ContainsFunc(v, func(c rune) bool { return c != '\t' && (c < 0x20 || c > 0x7e) }) {
			v = ""
		}
		return &v
	}
	return responder.Proof{BotIDHeader: first("X-AM-Bot-Id"), TokenHeader: first("X-AM-Bot-Token")}
}

func postCollisionCheck(rt *Runtime, r *http.Request) (response, error) {
	var in collisionBody
	if err := axumbody.Decode(r, &in); err != nil || (in.Issue != nil && *in.Issue > math.MaxInt64) {
		if err == nil {
			err = axumbody.ErrLeft
		}
		return response{}, err
	}
	caller, err := responder.VerifiedBotID(r.Context(), rt.Collision.Store, proofOf(r.Header))
	if err != nil {
		return response{}, err
	}
	if caller == nil {
		return response{}, &ports.LcError{Kind: ports.LcForbidden, Body: map[string]any{
			"error": "forbidden", "reason": "bot_only", "message": "撞題檢查只給 bot 自己用（要帶 X-AM-Bot-Id 與它的 token）",
		}}
	}
	if err := rt.Collision.queue(r.Context(), *caller, in); err != nil {
		return response{}, err
	}
	return response{status: http.StatusAccepted, body: map[string]any{"queued": true}}, nil
}

func (c *Collision) queue(ctx context.Context, caller string, in collisionBody) error {
	ask := judge.ClaimAsk{
		Caller: caller, Title: strings.TrimSpace(in.Title), Child: strings.TrimSpace(in.Child),
		ChildBotID: trimmed(in.ChildBotID), ClaimID: trimmed(in.ClaimID), Branch: trimmed(in.Branch),
	}
	if in.Issue != nil {
		n := int64(*in.Issue)
		ask.Issue = &n
	}
	if ask.Title == "" || ask.Child == "" {
		return bad("title 與 child 不能是空的")
	}
	for _, f := range []struct{ label, value string }{
		{"title", ask.Title}, {"child", ask.Child}, {"branch", ask.Branch}, {"child_bot_id", ask.ChildBotID}, {"claim_id", ask.ClaimID},
	} {
		if utf8.RuneCountInString(f.value) > maxClaimChars {
			return bad(f.label + " 最多 500 字")
		}
	}
	var bot *db.Bot
	if err := c.Store.Read(func(q db.CoreConn) (err error) {
		bot, err = db.Fetch[db.Bot](ctx, q, caller)
		return err
	}); err != nil {
		return upstream(err)
	}
	if bot == nil {
		return &ports.LcError{Kind: ports.LcNotFoundValue, Body: map[string]any{"error": "not_found", "what": "bot", "message": "bot " + caller}}
	}
	ask.ProjectID = bot.ProjectID
	c.Schedule(ctx, ask)
	return nil
}
