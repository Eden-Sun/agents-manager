package voicecall

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"time"
)

const (
	legacyFile = "phone.json"
	legacyWait = 10 * time.Minute
)

var ErrRunChanged = errors.New("the bot's run changed before the restart began")

type LegacyBot struct {
	RunID     string
	RunState  string
	Session   string
	LastRun   string
	LastState string
	Settling  bool
}

type LegacyHost interface {
	LegacyBot(ctx context.Context, botID, runID string) (*LegacyBot, error)
	RestartIdle(ctx context.Context, botID, runID, session string) (busy bool, err error)
	StartAgain(ctx context.Context, botID, session string) error
}

type legacyState struct {
	BotID    string `json:"bot_id"`
	FromRun  string `json:"from_run"`
	Run      string `json:"run"`
	Session  string `json:"session"`
	Switched bool   `json:"switched"`
	Leaving  bool   `json:"leaving,omitempty"`
}

type Legacy struct {
	Dir  string
	Host LegacyHost
	Poll time.Duration
	Wait time.Duration
}

func NewLegacy(dataDir string, host LegacyHost) *Legacy {
	return &Legacy{Dir: Dir(dataDir), Host: host, Poll: 2 * time.Second, Wait: legacyWait}
}

func (l *Legacy) path() string { return filepath.Join(l.Dir, legacyFile) }

func (l *Legacy) Restore(ctx context.Context) {
	raw, err := os.ReadFile(l.path())
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	var st legacyState
	if err == nil {
		err = json.Unmarshal(raw, &st)
	}
	if err != nil || st.BotID == "" || st.Session == "" {
		slog.Error("voice call: the record left by the removed phone mode cannot be read; it is dropped and no bot was touched. If a bot still runs on the old voice login, restart it once", "file", l.path(), "error", err)
		l.drop()
		return
	}
	slog.Info("voice call: a bot was left in the removed phone mode; it is restarted once", "bot", st.BotID, "run", st.Run)
	deadline := time.Now().Add(l.Wait)
	for ; ctx.Err() == nil; sleep(ctx, l.Poll) {
		done, why := l.step(ctx, &st)
		if !done && time.Now().After(deadline) {
			done, why = true, "the bot stayed busy; restart it once yourself to leave the old voice login"
		}
		if done {
			slog.Info("voice call: the phone mode record is closed", "bot", st.BotID, "why", why)
			l.drop()
			return
		}
	}
}

func (l *Legacy) step(ctx context.Context, st *legacyState) (done bool, why string) {
	bot, err := l.Host.LegacyBot(ctx, st.BotID, st.Run)
	switch {
	case err != nil:
		slog.Warn("voice call: the bot left in phone mode cannot be read yet", "bot", st.BotID, "error", err)
		return false, ""
	case bot == nil:
		return true, "the bot is gone"
	case bot.Settling:
		return false, ""
	}
	session := st.Session
	if bot.Session != "" {
		session = bot.Session
	}
	switch {
	case bot.RunID != "" && bot.RunID == st.Run:
		if bot.RunState != "running" {
			return false, ""
		}
		if !st.Leaving {
			st.Leaving = true
			if err := l.save(*st); err != nil {
				return true, "the record could not be updated, so the bot was not restarted: " + err.Error()
			}
		}
		busy, err := l.Host.RestartIdle(ctx, st.BotID, st.Run, session)
		switch {
		case busy || errors.Is(err, ErrRunChanged):
			return false, ""
		case err != nil:
			return true, "the restart failed; restart the bot once yourself: " + err.Error()
		}
		return true, "restarted normally"
	case bot.RunID != "":
		if bot.RunState == "stopping" || bot.RunState == "starting" {
			return false, ""
		}
		return true, "the bot already runs normally"
	case !st.Leaving && bot.LastState == "stopped" && bot.LastRun == st.Run:
		return true, "the user stopped the bot"
	}
	if err := l.Host.StartAgain(ctx, st.BotID, session); err != nil {
		return true, "the bot could not be started again; start it yourself: " + err.Error()
	}
	return true, "started again"
}

func (l *Legacy) save(st legacyState) error {
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(l.Dir, legacyFile+".*")
	if err != nil {
		return err
	}
	_, err = f.Write(raw)
	if err = errors.Join(err, f.Sync(), f.Close()); err == nil {
		err = os.Rename(f.Name(), l.path())
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

func (l *Legacy) drop() {
	if err := os.Remove(l.path()); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("voice call: the phone mode record could not be removed", "file", l.path(), "error", err)
	}
}
