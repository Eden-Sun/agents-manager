package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/agentrelay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/meetingapi"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/meeting"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/meeting/intro"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/meeting/joiner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/voicecall/introline"
)

const meetingFolder = "meeting"

var oldMeetingFiles = []string{"meeting.host", "meeting.wishes"}

type meetings struct {
	c    *core
	dir  string
	macs *macHosts
	mac  *voicecall.Mac
	say  *intro.Maker
	line *intro.Maker
	rule *intro.Maker

	again *intro.Maker
	share *intro.Maker

	mu     sync.Mutex
	svc    *meeting.Service
	closed bool
}

var oldCueSound = regexp.MustCompile(`^cue-[0-9a-f]{16}\.pcm$`)

func (c *core) newMeetings(dataDir string, macs *macHosts, mac *voicecall.Mac) *meetings {
	m := &meetings{c: c, dir: filepath.Join(dataDir, meetingFolder), macs: macs, mac: mac}
	m.say = &intro.Maker{Dir: m.dir, Say: m.speak}
	m.line = &intro.Maker{Dir: m.dir, Say: m.speak, Prefix: "line-", Min: voicecall.SampleRate / 2, Tight: true}
	m.rule = &intro.Maker{Dir: m.dir, Say: m.speak, Prefix: "rule-", Min: voicecall.SampleRate / 2, Tight: true}
	m.again = &intro.Maker{Dir: m.dir, Say: m.speak, Prefix: "again-", Min: voicecall.SampleRate / 2}
	m.share = &intro.Maker{Dir: m.dir, Say: m.speak, Prefix: "share-", Min: voicecall.SampleRate / 2}
	found, _ := os.ReadDir(m.dir)
	for _, f := range found {
		if f.Type().IsRegular() && oldCueSound.MatchString(f.Name()) {
			_ = os.Remove(filepath.Join(m.dir, f.Name()))
		}
	}
	return m
}

func (m *meetings) open(ctx context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.svc != nil || m.closed {
		return
	}
	for _, name := range oldMeetingFiles {
		if err := os.Remove(filepath.Join(m.dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("meeting: a file of the previous version could not be removed", "file", name, "error", err)
		}
	}
	j, err := joiner.New(joiner.Config{Dir: filepath.Join(m.dir, "browser"), Name: func() string {
		name, _ := m.name()
		return name
	}, Slides: m.slides(), SlidesEvent: func(payload string) {
		if m.svc != nil {
			m.svc.SlidesEvent(payload)
		}
	}})
	if err == nil {
		m.svc, err = meeting.New(ctx, m.config(loggedJoiner{j}))
	}
	if err != nil {
		slog.Warn("meeting: not available yet; tried again", "error", err)
		return
	}
	meetingapi.Configure(m.svc)
	go func() {
		defer gosafe.Recover("meeting unused browser")
		if err := j.Leave(ctx, ""); err != nil {
			slog.Info("meeting: a browser left by the previous daemon is closed by the next start", "error", err)
		}
	}()
}

func (m *meetings) config(j meeting.Joiner) meeting.Config {
	return meeting.Config{
		Name: m.name, Style: m.style, Role: m.role, Phone: meeting.EnginePhone{Intro: m.say.Frames, Again: func() [][]byte { return m.again.Text(introline.Repeat) }, Share: func(sharing bool) [][]byte {
			if sharing {
				return m.share.Text(introline.Sharing)
			}
			return m.share.Text(introline.Stopped)
		}}, Joiner: j, Calls: m.c.calls, Dir: m.dir,
		GainDB: m.gainDB, Entry: m.entry, Lead: m.lead, Eligible: m.eligible, Working: m.working, Notify: m.notifyUpcoming, Notices: meetingNotices{m}, Slides: m.slides(),
		LeadMinutes: m.leadMinutes, AutoJoinNew: m.autoJoinNew, NotifyGuest: m.notifyGuest, Project: m.project, Member: m.member,
		Emit: func(ctx context.Context, kind string, v any) error { return m.c.bus.Emit(ctx, kind, v) },
	}
}

type meetingNotices struct{ m *meetings }

func (n meetingNotices) Send(ctx context.Context, bot, text, crid string) error {
	send := n.m.c.lcSend.send
	if send == nil {
		return errors.New("the prompt path is not ready")
	}
	from := agentrelay.DaemonSender
	_, err := send.Orchestrator.PromptFromAPIQueueIfBusy(ctx, bot, text, crid, nil, prompt.DaemonNoticeRelay(&from), false, nil)
	return err
}

func (n meetingNotices) turn(ctx context.Context, bot, crid string) (id, status, delivery string, err error) {
	err = n.m.c.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT t.id, t.status, t.delivery FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE c.bot_id=? AND t.client_request_id=?", bot, crid)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&id, &status, &delivery)
		}
		return rows.Err()
	})
	return id, status, delivery, err
}

func (n meetingNotices) State(ctx context.Context, bot, crid string) (meeting.NoticeState, error) {
	id, status, delivery, err := n.turn(ctx, bot, crid)
	switch {
	case err != nil || id == "":
		return meeting.NoticeAbsent, err
	case status == "queued":
		return meeting.NoticeWaiting, nil
	case status == "failed" && (delivery == "pending" || delivery == "failed"):
		return meeting.NoticeLost, nil
	}
	return meeting.NoticeArrived, nil
}

func (n meetingNotices) Withdraw(ctx context.Context, bot, crid string) error {
	id, _, _, err := n.turn(ctx, bot, crid)
	if err != nil || id == "" {
		return err
	}
	if n.m.c.lcRun.start == nil {
		return errors.New("the prompt path is not ready")
	}
	_, err = n.m.c.lcRun.start.WithdrawTurn(ctx, ports.TurnID(id))
	return err
}

func (n meetingNotices) Running(ctx context.Context, bot string) bool {
	running := true
	_ = n.m.c.store.Read(func(q db.CoreConn) error {
		run, err := db.ActiveRun(ctx, q, bot)
		if err == nil {
			running = run != nil
		}
		return err
	})
	return running
}

func (n meetingNotices) Answering(ctx context.Context, bot, meetingID string) bool {
	busy := false
	_ = n.m.c.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT 1 FROM turns t JOIN conversations c ON c.id=t.conversation_id WHERE c.bot_id=? AND t.status='in_flight' AND t.client_request_id LIKE ? LIMIT 1", bot, "meeting-rules-start:"+meetingID+"%")
		if err != nil {
			return err
		}
		defer rows.Close()
		busy = rows.Next()
		return rows.Err()
	})
	return busy
}

func (n meetingNotices) Gone(ctx context.Context, bot string) bool {
	live := 0
	err := n.m.c.store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, "SELECT 1 FROM bots WHERE id=? AND deleted_at IS NULL", bot)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			live++
		}
		return rows.Err()
	})
	return err == nil && live == 0
}

func (m *meetings) project() string {
	cfg, err := m.c.hosts.cfg.Get()
	if err != nil {
		return ""
	}
	return cfg.Meeting.Project
}

func (m *meetings) member(ctx context.Context, id string) (string, string, error) {
	bot, _, _, _, err := m.c.callHost.load(ctx, id)
	if err != nil || bot == nil {
		return "", "", err
	}
	return bot.ProjectID, bot.Name, nil
}

func (m *meetings) eligible(ctx context.Context, id string) bool {
	bot, project, run, shared, err := m.c.callHost.load(ctx, id)
	return err == nil && bot != nil && run != nil && run.State == "running" && m.c.callHost.supported(*bot, project.Host, shared)
}

func (m *meetings) prepareName(ctx context.Context) {
	cfg, err := m.c.hosts.cfg.Get()
	if err != nil || cfg.Meeting.Project == "" {
		return
	}
	targets := make([]intro.Target, 0, len(cfg.Meeting.Roles))
	for _, r := range cfg.Meeting.Roles {
		targets = append(targets, intro.Target{Name: r.Name, Style: r.Style})
	}
	m.say.Prepare(ctx, targets...)
	m.again.PrepareText(ctx, introline.Repeat)
	m.share.PrepareText(ctx, introline.Sharing, introline.Stopped)
}

func (m *meetings) greets() bool {
	cfg, err := m.c.hosts.cfg.Get()
	return err == nil && cfg.VoiceCall.Greet
}

func (m *meetings) greeting() [][]byte {
	if m == nil || !m.greets() {
		return nil
	}
	return m.line.Text(introline.Opening)
}

func (m *meetings) prepareLine(ctx context.Context) {
	if m.greets() {
		m.line.PrepareText(ctx, introline.Opening)
	}
}

func (m *meetings) ruled() bool {
	cfg, err := m.c.hosts.cfg.Get()
	return err == nil && cfg.VoiceCall.LanguageRule
}

func (m *meetings) language() [][]byte {
	if m == nil || !m.ruled() {
		return nil
	}
	return m.rule.Text(introline.Language)
}

func (m *meetings) prepareLanguage(ctx context.Context) {
	if m.ruled() {
		m.rule.PrepareText(ctx, introline.Language)
	}
}

func (m *meetings) speak(ctx context.Context, script string, text []byte) (string, error) {
	cfg, err := m.c.hosts.cfg.Get()
	if err != nil {
		return "", err
	}
	err = intro.ErrNoMac
	for _, h := range cfg.Hosts {
		if up, _ := m.macs.Known(h.Name); !up || !m.macs.isMac(h.Name) {
			continue
		}
		code, out, failed := m.macs.Exec(ctx, h.Name, script, text)
		if failed == nil && code == 0 {
			return out, nil
		}
		err = errors.Join(fmt.Errorf("the Mac answered %d", code), failed)
	}
	return "", err
}

func (m *meetings) name() (string, []string) {
	cfg, err := m.c.hosts.cfg.Get()
	if err != nil {
		return config.MeetingNameDefault, nil
	}
	return cfg.Meeting.Name, cfg.Meeting.NameSounds
}

func (m *meetings) slides() bool {
	cfg, err := m.c.hosts.cfg.Get()
	if err != nil || cfg.Meeting.Slides == nil {
		return true
	}
	return *cfg.Meeting.Slides
}

func (m *meetings) style() string {
	cfg, err := m.c.hosts.cfg.Get()
	if err != nil {
		return config.MeetingStyleDefault
	}
	if r, ok := cfg.Meeting.Role(config.MeetingRoleA); ok {
		return r.Style
	}
	return config.MeetingStyleDefault
}

func (m *meetings) role(id string) (string, string, []string, bool) {
	cfg, err := m.c.hosts.cfg.Get()
	if err != nil {
		cfg = config.DefaultConfig()
	}
	r, ok := cfg.Meeting.Role(id)
	if !ok {
		return "", "", nil, false
	}
	var sounds []string
	if id == config.MeetingRoleA {
		sounds = cfg.Meeting.NameSounds
	}
	return r.Name, r.Style, sounds, true
}

func (m *meetings) gainDB() int {
	cfg, err := m.c.hosts.cfg.Get()
	if err != nil {
		return 0
	}
	return cfg.Meeting.OutputGainDB
}

func (m *meetings) entry(ctx context.Context, bot string) bool {
	cfg, err := m.c.hosts.cfg.Get()
	if err != nil || cfg.Meeting.Project == "" {
		return false
	}
	ok := false
	err = m.c.store.Read(func(q db.CoreConn) error {
		var err error
		ok, err = meeting.IsEntry(ctx, q, cfg.Meeting.Project, bot)
		if err == nil && ok {
			var shared bool
			shared, err = db.IsShareBot(ctx, q, bot)
			ok = !shared
		}
		return err
	})
	if err != nil {
		slog.Warn("meeting: the entry of the chosen project could not be read", "error", err)
		return false
	}
	return ok
}

func (m *meetings) lead(ctx context.Context, bot string) bool {
	cfg, err := m.c.hosts.cfg.Get()
	if err != nil || cfg.Meeting.Project == "" {
		return false
	}
	ok := false
	err = m.c.store.Read(func(q db.CoreConn) error {
		var err error
		var lead string
		lead, err = meeting.Lead(ctx, q, cfg.Meeting.Project)
		ok = err == nil && lead != "" && lead == bot
		if err == nil && ok {
			var shared bool
			shared, err = db.IsShareBot(ctx, q, bot)
			ok = !shared
		}
		return err
	})
	if err != nil {
		slog.Warn("meeting: the lead of the chosen project could not be read", "error", err)
		return false
	}
	return ok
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

func (c *core) activeTalks() []string {
	var out []string
	if svc := c.meetings.current(); svc != nil {
		if v := svc.Current(); v != nil && (v.State == meeting.Joining || v.State == meeting.InMeeting || v.State == meeting.Leaving) && v.BotID != "" {
			out = append(out, v.BotID)
		}
	}
	for _, id := range c.calls.ActiveCalls() {
		if id != "" && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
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

func (j loggedJoiner) JoinAs(ctx context.Context, id, name, link, password string) error {
	var err error
	if nj, ok := j.Joiner.(interface {
		JoinAs(context.Context, string, string, string, string) error
	}); ok {
		err = nj.JoinAs(ctx, id, name, link, password)
	} else {
		err = j.Joiner.Join(ctx, id, link, password)
	}
	if err != nil {
		logMeetingEnd("join", err)
	}
	return err
}

func (j loggedJoiner) JoinAt(ctx context.Context, id, name, link, password string, startAt time.Time) error {
	aj, ok := j.Joiner.(interface {
		JoinAt(context.Context, string, string, string, string, time.Time) error
	})
	if !ok {
		return j.JoinAs(ctx, id, name, link, password)
	}
	err := aj.JoinAt(ctx, id, name, link, password, startAt)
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

func (j loggedJoiner) Speakers() <-chan meeting.SpeakerEvent {
	if s, ok := j.Joiner.(interface {
		Speakers() <-chan meeting.SpeakerEvent
	}); ok {
		return s.Speakers()
	}
	return nil
}

func (m *meetings) working(ctx context.Context, id string) bool {
	busy := false
	err := m.c.store.Read(func(q db.CoreConn) error {
		run, err := db.ActiveRun(ctx, q, id)
		if err != nil || run == nil {
			return err
		}
		turn, err := db.InFlightTurn(ctx, q, run.ID)
		busy = run.AgentStatus == "working" || turn != nil
		return err
	})
	return err != nil || busy
}

func (m *meetings) notifyUpcoming(bot, id string) {
	if push := m.c.misc.push; push != nil {
		push.SpawnMeetingPush(context.Background(), bot, id)
	}
}

func (m *meetings) leadMinutes() int {
	cfg, err := m.c.hosts.cfg.Get()
	if err != nil {
		return config.MeetingLeadMinutesDefault
	}
	return cfg.Meeting.LeadMinutes
}

func (m *meetings) autoJoinNew() bool {
	cfg, err := m.c.hosts.cfg.Get()
	if err != nil {
		return false
	}
	return cfg.Meeting.AutoJoinNew
}

func (m *meetings) notifyGuest(bot, id string, atLead bool) {
	if push := m.c.misc.push; push != nil {
		push.SpawnMeetingGuestPush(context.Background(), bot, id, atLead)
	}
}
