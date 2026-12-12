package projgit

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gitsh"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/hosts"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Deps struct {
	DB     db.CoreConn
	Auth   ports.HostAuthority
	Exec   ports.HostExecPort
	Remote func(host ports.HostID) (hosts.HostCfg, bool)
}

type Service struct {
	db  db.CoreConn
	git gitsh.Runner
}

var current atomic.Pointer[Service]

func absent(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	kind := rv.Kind()
	if kind == reflect.Pointer || kind == reflect.Func || kind == reflect.Map || kind == reflect.Interface {
		return rv.IsNil()
	}
	return false
}

func New(d Deps) (*Service, error) {
	var missing []string
	for _, f := range []struct {
		name string
		v    any
	}{{"DB", d.DB}, {"Auth", d.Auth}, {"Exec", d.Exec}, {"Remote", d.Remote}} {
		if absent(f.v) {
			missing = append(missing, f.name)
		}
	}
	if len(missing) > 0 {
		return nil, errors.New("projgit: missing " + strings.Join(missing, ", "))
	}
	for _, p := range []struct {
		name string
		mode ports.Mode
	}{{"Auth", d.Auth.PortMode()}, {"Exec", d.Exec.PortMode()}} {
		if p.mode != ports.ModeLive {
			return nil, fmt.Errorf("projgit: %s port mode is %q, git only runs on live ports", p.name, p.mode)
		}
	}
	return &Service{db: d.DB, git: gitsh.Runner{Auth: d.Auth, Exec: d.Exec, Remote: d.Remote}}, nil
}

func Configure(s *Service) { current.Store(s) }

func Reset() { current.Store(nil) }

type Summary struct {
	Git        bool    `json:"git"`
	Branch     *string `json:"branch"`
	Upstream   *string `json:"upstream"`
	Ahead      int64   `json:"ahead"`
	Behind     int64   `json:"behind"`
	Changed    int64   `json:"changed"`
	Untracked  int64   `json:"untracked"`
	Insertions int64   `json:"insertions"`
	Deletions  int64   `json:"deletions"`
}

func upstream(err error) *ports.LcError {
	return &ports.LcError{Kind: ports.LcUpstream, Message: err.Error()}
}

func (s *Service) project(ctx context.Context, id string) (*db.Project, error) {
	p, err := db.ProjectByID(ctx, s.db, id)
	if err != nil {
		return nil, upstream(err)
	}
	if p == nil || p.DeletedAt != nil {
		return nil, &ports.LcError{Kind: ports.LcNotFound, Message: "project"}
	}
	return p, nil
}

func number(s string) int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func lines(s string) []string {
	out := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	for i, l := range out {
		out[i] = strings.TrimSuffix(l, "\r")
	}
	return out
}

func trackedChange(line string) bool {
	return strings.HasPrefix(line, "1 ") || strings.HasPrefix(line, "2 ") || strings.HasPrefix(line, "u ")
}

func ParseSummary(status, shortstat string) Summary {
	s := Summary{Git: true}
	for _, line := range lines(status) {
		if rest, ok := strings.CutPrefix(line, "# branch.head "); ok {
			s.Branch = nil
			if b := strings.TrimSpace(rest); b != "(detached)" {
				s.Branch = &b
			}
		} else if rest, ok := strings.CutPrefix(line, "# branch.upstream "); ok {
			u := strings.TrimSpace(rest)
			s.Upstream = &u
		} else if rest, ok := strings.CutPrefix(line, "# branch.ab "); ok {
			for _, tok := range strings.Fields(rest) {
				if n, ok := strings.CutPrefix(tok, "+"); ok {
					s.Ahead = number(n)
				} else if n, ok := strings.CutPrefix(tok, "-"); ok {
					s.Behind = number(n)
				}
			}
		} else if trackedChange(line) {
			s.Changed++
		} else if strings.HasPrefix(line, "? ") {
			s.Untracked++
		}
	}
	for _, part := range strings.Split(shortstat, ",") {
		var n int64
		if f := strings.Fields(part); len(f) > 0 {
			n = number(f[0])
		}
		if strings.Contains(part, "insertion") {
			s.Insertions = n
		} else if strings.Contains(part, "deletion") {
			s.Deletions = n
		}
	}
	return s
}

func (s *Service) Summary(ctx context.Context, id string) (Summary, error) {
	p, err := s.project(ctx, id)
	if err != nil {
		return Summary{}, err
	}
	st, err := s.git.Git(ctx, p.Host, p.Path, []string{"status", "--porcelain=v2", "--branch"}, gitsh.GitTimeout)
	if err != nil {
		return Summary{}, upstream(err)
	}
	if !st.OK() {
		return Summary{}, nil
	}
	stat := ""
	for _, line := range lines(st.Stdout) {
		if !trackedChange(line) {
			continue
		}
		if o, err := s.git.Git(ctx, p.Host, p.Path, []string{"diff", "--shortstat", "HEAD"}, gitsh.GitTimeout); err == nil && o.OK() {
			stat = o.Stdout
		}
		break
	}
	return ParseSummary(st.Stdout, stat), nil
}

func done(op string, out gitsh.Out) (map[string]any, error) {
	if out.OK() {
		return map[string]any{"ok": true, "output": out.Trimmed()}, nil
	}
	return nil, ports.NewLcConflict("git_"+op+"_failed", map[string]any{"output": out.Message()})
}

func commitPrecheck(st gitsh.Out) error {
	if !st.OK() {
		return &ports.LcError{Kind: ports.LcUpstream, Message: st.Message()}
	}
	if strings.TrimSpace(st.Stdout) == "" {
		return ports.NewLcConflict("nothing_to_commit", nil)
	}
	return nil
}

type gitFunc func(args []string, timeout time.Duration) (gitsh.Out, error)

func (s *Service) steps(ctx context.Context, p *db.Project) gitFunc {
	return func(args []string, timeout time.Duration) (gitsh.Out, error) {
		if err := ctx.Err(); err != nil {
			return gitsh.Out{}, upstream(err)
		}
		out, err := s.git.Git(context.WithoutCancel(ctx), p.Host, p.Path, args, timeout)
		if err != nil {
			return gitsh.Out{}, upstream(err)
		}
		return out, nil
	}
}

func (s *Service) Commit(ctx context.Context, id, message string) (map[string]any, error) {
	msg := strings.TrimSpace(message)
	if msg == "" {
		return nil, &ports.LcError{Kind: ports.LcBad, Message: "commit message is empty"}
	}
	p, err := s.project(ctx, id)
	if err != nil {
		return nil, err
	}
	sess, err := s.git.Open(ctx, p.Host)
	if err != nil {
		return nil, upstream(err)
	}
	run := func(args []string, timeout time.Duration) (gitsh.Out, error) {
		if err := ctx.Err(); err != nil {
			return gitsh.Out{}, upstream(err)
		}
		out, err := sess.Git(context.WithoutCancel(ctx), p.Path, args, timeout)
		if err != nil {
			return gitsh.Out{}, upstream(err)
		}
		return out, nil
	}
	st, err := run([]string{"status", "--porcelain"}, gitsh.GitTimeout)
	if err != nil {
		return nil, err
	}
	if err := commitPrecheck(st); err != nil {
		return nil, err
	}
	add, err := run([]string{"add", "-A"}, gitsh.GitTimeout)
	if err != nil {
		return nil, err
	}
	if !add.OK() {
		return done("add", add)
	}
	out, err := sess.Git(context.WithoutCancel(ctx), p.Path, []string{"commit", "-m", msg}, gitsh.GitTimeout)
	if err != nil {
		return nil, upstream(err)
	}
	return done("commit", out)
}

func pushWith(run gitFunc) (map[string]any, error) {
	status, err := run([]string{"status", "--porcelain=v2", "--branch"}, gitsh.GitTimeout)
	if err != nil {
		return nil, err
	}
	if !status.OK() {
		return nil, &ports.LcError{Kind: ports.LcUpstream, Message: status.Message()}
	}
	args := []string{"push", "-u", "origin", "HEAD"}
	if ParseSummary(status.Stdout, "").Upstream != nil {
		args = []string{"push"}
	}
	out, err := run(args, gitsh.PushTimeout)
	if err != nil {
		return nil, err
	}
	return done("push", out)
}

func (s *Service) Push(ctx context.Context, id string) (map[string]any, error) {
	p, err := s.project(ctx, id)
	if err != nil {
		return nil, err
	}
	sess, err := s.git.Open(ctx, p.Host)
	if err != nil {
		return nil, upstream(err)
	}
	run := func(args []string, timeout time.Duration) (gitsh.Out, error) {
		if err := ctx.Err(); err != nil {
			return gitsh.Out{}, upstream(err)
		}
		out, err := sess.Git(context.WithoutCancel(ctx), p.Path, args, timeout)
		if err != nil {
			return gitsh.Out{}, upstream(err)
		}
		return out, nil
	}
	return pushWith(run)
}

func (s *Service) Pull(ctx context.Context, id string) (map[string]any, error) {
	p, err := s.project(ctx, id)
	if err != nil {
		return nil, err
	}
	out, err := s.steps(ctx, p)([]string{"pull", "--rebase", "--no-autostash"}, gitsh.PushTimeout)
	if err != nil {
		return nil, err
	}
	return done("pull", out)
}
