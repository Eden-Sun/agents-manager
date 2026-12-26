package voicecall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	RefuseWorking         = "bot_working"
	RefuseBackgroundJobs  = "bot_background_jobs"
	RefuseJobsUnreadable  = "bot_jobs_unreadable"
	RefuseModeUnreadable  = "bot_mode_unreadable"
	RefuseNoConversation  = "bot_no_conversation"
	RefuseSwitching       = "bot_switching"
	RefuseLoginMissing    = "login_missing"
	RefuseLoginUnusable   = "login_unusable"
	RefuseStateUnreadable = "state_unreadable"
	EndSwitchFailed       = "switch_failed"

	PhoneOff       = "off"
	PhoneSwitching = "switching"
	PhoneOn        = "on"
	PhoneReturning = "returning"
	PhoneStuck     = "stuck"

	WaitWork       = "work"
	WaitPermission = "permission"
	WaitDraft      = "draft"

	phoneFile      = "phone.json"
	phoneSwitchMax = 2 * time.Minute
)

var ErrRunChanged = errors.New("the bot's run changed before the return began")

var phoneRetries = []time.Duration{0, 5 * time.Second, 30 * time.Second}

type PhoneBot struct {
	Supported bool
	RunID     string
	RunState  string
	Session   string
	LastRun   string
	LastState string
	Settling  bool
}

func (b PhoneBot) running() bool { return b.RunID != "" && b.RunState == "running" }

type PhoneHost interface {
	PhoneBot(ctx context.Context, botID, runID string) (*PhoneBot, error)
	CheckLogin(ctx context.Context, botID string) *Refusal
	OwnMode(ctx context.Context, botID, runID string) (mode string, no *Refusal)
	SwitchOn(ctx context.Context, botID, fromRun string, stopJobs uint32, launching func(run string) error) *Refusal
	OnVoiceLogin(ctx context.Context, botID, runID string) error
	SwitchOff(ctx context.Context, botID, runID, session string, force bool) (waiting string, err error)
	StartNormal(ctx context.Context, botID, session string) error
	Hold(botID string, held, canStart bool)
	ModeRecorded(ctx context.Context, session, phoneRun string) (bool, error)
	Flush(botID string)
	Stopped(botID string)
	Changed(botID string)
}

type phoneState struct {
	BotID    string `json:"bot_id"`
	FromRun  string `json:"from_run"`
	Run      string `json:"run"`
	Session  string `json:"session"`
	Switched bool   `json:"switched"`
	Leaving  bool   `json:"leaving,omitempty"`
	OwnMode  string `json:"own_mode,omitempty"`
}

type Phone struct {
	Dir  string
	Host PhoneHost
	Poll time.Duration

	op    sync.Mutex
	modes sync.Mutex

	mu      sync.Mutex
	st      *phoneState
	broken  string
	mode    string
	waiting string
	detail  string
	calling bool
	force   bool
	leaving bool
	tries   int
	retryAt time.Time
	wake    chan struct{}
}

func NewPhone(dataDir string, host PhoneHost) *Phone {
	return &Phone{Dir: Dir(dataDir), Host: host, Poll: time.Second, mode: PhoneOff, wake: make(chan struct{}, 1)}
}

func (p *Phone) path() string { return filepath.Join(p.Dir, phoneFile) }

func (p *Phone) Load() {
	p.mu.Lock()
	defer p.mu.Unlock()
	raw, err := os.ReadFile(p.path())
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	var st phoneState
	if err == nil {
		err = json.Unmarshal(raw, &st)
	}
	if err == nil && (st.BotID == "" || st.FromRun == "" || st.Session == "") {
		err = errors.New("the record is incomplete")
	}
	if err != nil {
		p.broken = fmt.Sprintf("%s: %v", p.path(), err)
		slog.Error("phone mode: the saved state cannot be read, so no bot was touched; restart the bot that was in phone mode normally, then remove this file", "file", p.path(), "error", err)
		return
	}
	p.st, p.mode, p.leaving = &st, PhoneReturning, st.Leaving
	p.Host.Hold(st.BotID, true, false)
	slog.Info("phone mode: a bot was in phone mode when the daemon stopped; it goes back to normal", "bot", st.BotID, "run", st.Run)
}

func (p *Phone) saveLocked() error {
	raw, err := json.Marshal(p.st)
	if err != nil {
		return err
	}
	return writeRecord(p.Dir, phoneFile, raw)
}

func writeRecord(into, name string, raw []byte) error {
	if err := os.MkdirAll(into, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(into, name+".*")
	if err != nil {
		return err
	}
	_, err = f.Write(raw)
	if err = errors.Join(err, f.Sync(), f.Close()); err == nil {
		err = os.Rename(f.Name(), filepath.Join(into, name))
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return err
	}
	dir, err := os.Open(into)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

func (p *Phone) set(botID string, edit func()) {
	p.mu.Lock()
	before := [3]string{p.mode, p.waiting, p.detail}
	edit()
	changed := before != [3]string{p.mode, p.waiting, p.detail}
	p.mu.Unlock()
	if changed {
		p.Host.Changed(botID)
	}
}

func (p *Phone) Enter(ctx context.Context, botID string, stopJobs uint32) (string, *Refusal) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), phoneSwitchMax)
	defer cancel()
	runID, resumed, no := p.claim(ctx, botID)
	if no != nil || resumed {
		return runID, no
	}
	bot, err := p.Host.PhoneBot(ctx, botID, "")
	switch {
	case err != nil:
		no = &Refusal{EndRefused, err.Error()}
	case bot == nil || !bot.Supported:
		no = &Refusal{Reason: RefuseNotSupported}
	case !bot.running():
		no = &Refusal{Reason: RefuseNotRunning}
	case bot.Session == "":
		no = &Refusal{Reason: RefuseNoConversation}
	default:
		no = p.Host.CheckLogin(ctx, botID)
	}
	own := ""
	if no == nil {
		own, no = p.Host.OwnMode(ctx, botID, bot.RunID)
	}
	if no == nil {
		p.mu.Lock()
		p.st = &phoneState{BotID: botID, FromRun: bot.RunID, Session: bot.Session, OwnMode: own}
		err = p.saveLocked()
		p.mu.Unlock()
		if err != nil {
			no = &Refusal{EndRefused, "the phone mode record could not be written: " + err.Error()}
		}
	}
	if no != nil {
		p.finish("refused")
		return "", no
	}
	p.Host.Changed(botID)
	p.Host.Hold(botID, true, false)
	no = p.Host.SwitchOn(ctx, botID, bot.RunID, stopJobs, func(run string) error {
		p.mu.Lock()
		defer p.mu.Unlock()
		if err := p.keepOwnMode(bot.Session, run, own); err != nil {
			return err
		}
		p.st.Run = run
		return p.saveLocked()
	})
	p.mu.Lock()
	runID = p.st.Run
	p.mu.Unlock()
	if no == nil {
		if err := p.Host.OnVoiceLogin(ctx, botID, runID); err != nil {
			no = &Refusal{EndSwitchFailed, err.Error()}
		}
	} else if now, err := p.Host.PhoneBot(ctx, botID, ""); err == nil && now != nil && now.running() && now.RunID == bot.RunID && runID == "" {
		p.finish("refused")
		return "", no
	} else {
		no = &Refusal{EndSwitchFailed, no.Text()}
	}
	if no != nil {
		slog.Warn("phone mode: the switch failed; the bot goes back to normal", "bot", botID, "error", no.Detail)
		p.Exit(botID)
		return "", no
	}
	left := false
	p.set(botID, func() {
		p.st.Switched, left = true, p.force
		if !left {
			p.mode = PhoneOn
		}
		if err := p.saveLocked(); err != nil {
			slog.Warn("phone mode: the record could not be updated", "bot", botID, "error", err)
		}
	})
	if left {
		p.Exit(botID)
		return "", &Refusal{Reason: RefuseSwitching}
	}
	slog.Info("phone mode: on", "bot", botID, "from_run", bot.RunID, "run", runID)
	return runID, nil
}

func (p *Phone) claim(ctx context.Context, botID string) (string, bool, *Refusal) {
	p.op.Lock()
	defer p.op.Unlock()
	run, no := p.claimNew(botID)
	if no != nil || run == "" {
		return "", false, no
	}
	bot, err := p.Host.PhoneBot(ctx, botID, run)
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil || bot == nil || !bot.running() || bot.RunID != run || p.st == nil || p.force {
		return "", false, &Refusal{Reason: RefuseSwitching}
	}
	p.calling, p.waiting = true, ""
	return run, true, nil
}

func (p *Phone) claimNew(botID string) (phoneRun string, no *Refusal) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case p.broken != "":
		return "", &Refusal{RefuseStateUnreadable, p.broken}
	case p.st == nil && !p.calling:
		p.calling, p.force, p.leaving, p.tries, p.retryAt = true, false, false, 0, time.Time{}
		p.mode, p.waiting, p.detail = PhoneSwitching, "", ""
		p.st = &phoneState{BotID: botID}
		p.Host.Hold(botID, true, false)
		return "", nil
	case p.st == nil || p.st.BotID != botID:
		return "", &Refusal{Reason: RefuseBusy}
	case p.calling || p.mode != PhoneOn || p.force:
		return "", &Refusal{Reason: RefuseSwitching}
	}
	return p.st.Run, nil
}

func (p *Phone) Exit(botID string) {
	p.mu.Lock()
	if p.st != nil && p.st.BotID == botID {
		p.calling, p.retryAt = false, time.Now().Add(p.Poll)
	}
	p.mu.Unlock()
	p.kick()
}

func (p *Phone) Leave(botID string) bool {
	p.mu.Lock()
	ok := p.st != nil && p.st.BotID == botID
	if ok {
		p.force, p.tries, p.retryAt = true, 0, time.Time{}
	}
	p.mu.Unlock()
	if ok {
		p.Host.Hold(botID, true, false)
		p.set(botID, func() { p.mode, p.waiting, p.detail = PhoneReturning, "", "" })
		p.kick()
	}
	return ok
}

func (p *Phone) kick() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *Phone) Run(ctx context.Context) {
	t := time.NewTicker(p.Poll)
	defer t.Stop()
	for {
		p.tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-p.wake:
		case <-t.C:
		}
	}
}

func (p *Phone) tick(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), phoneSwitchMax)
	defer cancel()
	p.op.Lock()
	defer p.op.Unlock()
	p.mu.Lock()
	if p.st == nil || p.calling || time.Now().Before(p.retryAt) {
		p.mu.Unlock()
		return
	}
	st, force, stuck, leaving := *p.st, p.force, p.mode == PhoneStuck, p.leaving
	p.mu.Unlock()
	bot, err := p.Host.PhoneBot(ctx, st.BotID, st.Run)
	if err != nil {
		slog.Warn("phone mode: the bot's state cannot be read yet", "bot", st.BotID, "error", err)
		return
	}
	if bot != nil && st.Run != "" && (bot.RunID == st.Run || (bot.RunID == "" && bot.LastRun == st.Run)) {
		p.keepSessionMode(st, bot.Session)
	}
	switch {
	case bot != nil && bot.Settling:
	case bot == nil:
		p.finish("the bot is gone")
		return
	case stuck && (bot.RunID == "" || bot.RunID == st.Run):
	case bot.RunID != "" && bot.RunID == st.Run:
		if bot.RunState != "running" {
			return
		}
		session := st.Session
		if bot.Session != "" {
			session = bot.Session
		}
		p.set(st.BotID, func() {
			if p.waiting == "" {
				p.mode = PhoneReturning
			}
		})
		p.markLeaving(st.BotID)
		waiting, err := p.Host.SwitchOff(ctx, st.BotID, st.Run, session, force)
		if waiting != "" || errors.Is(err, ErrRunChanged) {
			p.setLeaving(false)
		} else if err != nil {
			now, nerr := p.Host.PhoneBot(ctx, st.BotID, st.Run)
			p.setLeaving(nerr != nil || now == nil || now.RunID != st.Run)
		}
		switch {
		case errors.Is(err, ErrRunChanged):
		case err != nil:
			p.failed(st.BotID, err)
		case waiting != "":
			p.set(st.BotID, func() {
				if !p.force && !p.calling {
					p.mode, p.waiting = PhoneOn, waiting
				}
			})
		default:
			p.finish("returned")
		}
	case bot.RunID != "":
		if bot.RunState == "stopping" || bot.RunState == "starting" {
			return
		}
		p.finish("the bot already runs normally")
	case !leaving && bot.LastState == "stopped" && bot.LastRun == st.Run:
		p.finish("the user stopped the bot")
		p.Host.Stopped(st.BotID)
	default:
		session := st.Session
		if bot.Session != "" {
			session = bot.Session
		}
		p.set(st.BotID, func() { p.mode, p.waiting = PhoneReturning, "" })
		if err := p.Host.StartNormal(ctx, st.BotID, session); err != nil {
			p.failed(st.BotID, err)
			return
		}
		p.finish("restarted normally")
	}
}

func (p *Phone) setLeaving(on bool) {
	p.mu.Lock()
	p.leaving = on
	p.mu.Unlock()
}

func (p *Phone) markLeaving(botID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.leaving = true
	if p.st == nil || p.st.Leaving {
		return
	}
	p.st.Leaving = true
	if err := p.saveLocked(); err != nil {
		slog.Warn("phone mode: the record could not be updated", "bot", botID, "error", err)
	}
}

func (p *Phone) failed(botID string, err error) {
	p.set(botID, func() {
		p.tries++
		if p.tries < len(phoneRetries) {
			p.retryAt = time.Now().Add(phoneRetries[p.tries])
			slog.Warn("phone mode: could not go back to normal yet; trying again", "bot", botID, "attempt", p.tries, "error", err)
			return
		}
		p.mode, p.waiting, p.detail = PhoneStuck, "", err.Error()
		p.Host.Hold(botID, true, true)
		slog.Error("phone mode: the bot could not go back to normal; its conversation is untouched", "bot", botID, "error", err)
	})
}

func (p *Phone) finish(why string) {
	p.mu.Lock()
	st := p.st
	if err := os.Remove(p.path()); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("phone mode: the record could not be removed", "file", p.path(), "error", err)
	}
	p.st, p.calling, p.force = nil, false, false
	p.mode, p.waiting, p.detail = PhoneOff, "", ""
	p.mu.Unlock()
	if st != nil {
		p.Host.Hold(st.BotID, false, false)
		slog.Info("phone mode: off", "bot", st.BotID, "why", why)
		p.Host.Flush(st.BotID)
		p.Host.Changed(st.BotID)
	}
}

func (p *Phone) View(botID string, notReady *Refusal) map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := map[string]any{"ready": true, "reason": nil, "mode": PhoneOff, "waiting": nil, "detail": nil}
	if p.broken != "" {
		notReady = &Refusal{RefuseStateUnreadable, p.broken}
	}
	if notReady != nil {
		out["ready"], out["reason"] = false, notReady.Reason
		if notReady.Detail != "" {
			out["detail"] = notReady.Detail
		}
	}
	if p.st != nil && p.st.BotID == botID {
		out["mode"] = p.mode
		if p.waiting != "" {
			out["waiting"] = p.waiting
		}
		if p.detail != "" {
			out["detail"] = p.detail
		}
	}
	return out
}
