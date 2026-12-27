package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/meetingapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/meeting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/meeting/joiner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/meetingguest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
)

const (
	meetingFolder   = "meeting"
	meetingHostFile = "meeting.host"
)

type meetings struct {
	c    *core
	dir  string
	macs *macHosts
	mac  *voicecall.Mac

	mu     sync.Mutex
	svc    *meeting.Service
	closed bool
}

func (c *core) newMeetings(dataDir string, macs *macHosts, mac *voicecall.Mac) *meetings {
	return &meetings{c: c, dir: filepath.Join(dataDir, meetingFolder), macs: macs, mac: mac}
}

func (m *meetings) open(ctx context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.svc != nil || m.closed {
		return
	}
	host := m.host()
	if host == "" {
		return
	}
	j, err := joiner.New(joiner.Config{Dir: filepath.Join(m.dir, "browser")})
	if err == nil {
		m.svc, err = meeting.New(ctx, m.config(host, loggedJoiner{j}))
	}
	if err != nil {
		slog.Warn("meeting: not available yet; tried again", "error", err)
		return
	}
	meetingapi.Configure(m.svc)
}

func (m *meetings) config(host string, j meeting.Joiner) meeting.Config {
	port := &meetingguest.Port{Guests: m.c.guests, Engine: m.c.calls, Source: m.source, Name: m.name}
	return meeting.Config{
		Host: host, Name: m.name, Guest: port, Joiner: j, Calls: m.c.calls, Dir: m.dir, RecoverGuest: m.recoverGuest,
		Entry: m.entry,
		Eligible: func(ctx context.Context, bot string) bool {
			from, err := m.source(ctx, bot)
			return err == nil && from.Host == host
		},
		Emit: func(ctx context.Context, kind string, v any) error { return m.c.bus.Emit(ctx, kind, v) },
	}
}

func (m *meetings) recoverGuest(ctx context.Context) bool {
	return m.mac.Recover(ctx) && m.c.guests.Recover(ctx) && m.c.calls.Settle(ctx)
}

func (m *meetings) name() (string, []string) {
	cfg, err := m.c.hosts.cfg.Get()
	if err != nil {
		return config.MeetingNameDefault, nil
	}
	return cfg.Meeting.Name, cfg.Meeting.NameSounds
}

func (m *meetings) entry(ctx context.Context, bot string) bool {
	cfg, err := m.c.hosts.cfg.Get()
	if err != nil || cfg.Meeting.Project == "" {
		return false
	}
	lead := ""
	err = m.c.store.Read(func(q db.CoreConn) error {
		var err error
		lead, err = meeting.Lead(ctx, q, cfg.Meeting.Project)
		return err
	})
	if err != nil {
		slog.Warn("meeting: the lead of the chosen project could not be read", "error", err)
		return false
	}
	return lead != "" && lead == bot
}

func (m *meetings) host() string {
	cfg, err := m.c.hosts.cfg.Get()
	if err != nil {
		return ""
	}
	known := func(name string) bool {
		for _, h := range cfg.Hosts {
			if h.Name == name {
				return true
			}
		}
		return false
	}
	path := filepath.Join(m.dir, meetingHostFile)
	if raw, err := os.ReadFile(path); err == nil && known(string(raw)) {
		return string(raw)
	}
	for _, h := range cfg.Hosts {
		if !m.macs.isMac(h.Name) {
			continue
		}
		if err := errors.Join(os.MkdirAll(m.dir, 0o700), os.WriteFile(path, []byte(h.Name), 0o600)); err != nil {
			slog.Warn("meeting: the host could not be noted", "error", err)
			return ""
		}
		return h.Name
	}
	return ""
}

var errNoMeetingSource = errors.New("this bot cannot be represented in a meeting")

func (m *meetings) source(ctx context.Context, id string) (meetingguest.Source, error) {
	bot, project, run, shared, err := m.c.callHost.load(ctx, id)
	if err != nil {
		return meetingguest.Source{}, err
	}
	if bot == nil || run == nil || run.State != "running" || optText(run.NativeSessionID) == "" || !m.macs.isMac(project.Host) || !m.c.callHost.supported(*bot, project.Host, shared) {
		return meetingguest.Source{}, errNoMeetingSource
	}
	fence, err := m.macs.fence(ctx, project.Host)
	if err != nil {
		return meetingguest.Source{}, err
	}
	home, err := m.c.hosts.auth.Home(ctx, fence)
	if err != nil {
		return meetingguest.Source{}, err
	}
	env, ok := m.c.callHost.botEnv(*bot, project.Host, home)
	if !ok {
		return meetingguest.Source{}, errNoMeetingSource
	}
	return meetingSource(*bot, *project, *run, env, home), nil
}

func meetingSource(bot db.Bot, project db.Project, run db.Run, env map[string]string, home string) meetingguest.Source {
	from := meetingguest.Source{
		Host: project.Host, ConfigDir: env["CLAUDE_CONFIG_DIR"], Folder: config.ExpandHome(start.BotCwd(bot, project), home),
		Session: optText(run.NativeSessionID), Model: optText(run.RuntimeModel),
	}
	if from.Model == "" {
		from.Model = optText(bot.Model)
	}
	return from
}

func (m *meetings) current() *meeting.Service {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.svc
}

func (m *meetings) shutdown(wait time.Duration) {
	m.mu.Lock()
	m.closed = true
	svc := m.svc
	m.mu.Unlock()
	if svc == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	if err := svc.Shutdown(ctx); err != nil {
		slog.Warn("meeting: not closed before the daemon stopped; the next one finishes it", "error", err)
	}
}

func (c *core) activeTalk() (string, bool) {
	if svc := c.meetings.current(); svc != nil {
		if v := svc.Current(); v != nil && (v.State == meeting.Joining || v.State == meeting.InMeeting || v.State == meeting.Leaving) {
			return v.BotID, true
		}
	}
	return c.calls.ActiveCall()
}

type loggedJoiner struct{ meeting.Joiner }

func logMeetingEnd(step string, err error) {
	code := ""
	var coded interface{ Problem() (string, string) }
	if errors.As(err, &coded) {
		code, _ = coded.Problem()
	}
	slog.Info("meeting: the page reports", "step", step, "code", code, "detail", strings.TrimPrefix(err.Error(), "meeting: "))
}

func (j loggedJoiner) Join(ctx context.Context, id, link, password string) error {
	err := j.Joiner.Join(ctx, id, link, password)
	if err != nil {
		logMeetingEnd("join", err)
	}
	return err
}

func (j loggedJoiner) Done() <-chan error {
	from := j.Joiner.Done()
	if from == nil {
		return nil
	}
	to := make(chan error, 1)
	go func() {
		defer gosafe.Recover("meeting page end")
		defer close(to)
		if err := <-from; err != nil {
			logMeetingEnd("end", err)
			to <- err
		}
	}()
	return to
}
