package voicecall

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
)

const ownModesFile = "own-modes.json"

type ownMode struct {
	Mode string `json:"mode"`
	Run  string `json:"run"`
}

func (p *Phone) readModes() (map[string]ownMode, error) {
	raw, err := os.ReadFile(filepath.Join(p.Dir, ownModesFile))
	if errors.Is(err, os.ErrNotExist) {
		return map[string]ownMode{}, nil
	}
	if err != nil {
		return nil, err
	}
	var all map[string]ownMode
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, err
	}
	if all == nil {
		all = map[string]ownMode{}
	}
	return all, nil
}

func (p *Phone) writeModes(all map[string]ownMode) error {
	raw, err := json.Marshal(all)
	if err != nil {
		return err
	}
	return writeRecord(p.Dir, ownModesFile, raw)
}

func (p *Phone) keepOwnMode(session, run, mode string) error {
	if session == "" || run == "" || mode == "" {
		return nil
	}
	p.modes.Lock()
	defer p.modes.Unlock()
	all, err := p.readModes()
	if err != nil {
		return err
	}
	keep := ownMode{mode, run}
	if all[session] == keep {
		return nil
	}
	all[session] = keep
	return p.writeModes(all)
}

func (p *Phone) keepSessionMode(st phoneState, session string) {
	if err := p.keepOwnMode(session, st.Run, st.OwnMode); err != nil {
		slog.Warn("phone mode: the bot's own mode could not be recorded for this conversation", "bot", st.BotID, "error", err)
	}
}

func (p *Phone) OwnMode(ctx context.Context, botID, session string) string {
	p.mu.Lock()
	var st phoneState
	if p.st != nil && p.st.BotID == botID {
		st = *p.st
	}
	p.mu.Unlock()
	if st.Run != "" {
		p.keepSessionMode(st, session)
	}
	p.modes.Lock()
	defer p.modes.Unlock()
	all, err := p.readModes()
	if err != nil {
		slog.Error("phone mode: the modes from before a call cannot be read; a conversation may come back in the mode of its last call", "file", filepath.Join(p.Dir, ownModesFile), "error", err)
		return st.OwnMode
	}
	own, ok := all[session]
	if !ok {
		return ""
	}
	recorded, err := p.Host.ModeRecorded(ctx, session, own.Run)
	if err != nil {
		slog.Warn("phone mode: could not tell whether the bot's own mode is recorded again; passing it", "bot", botID, "error", err)
	}
	if err != nil || !recorded {
		return own.Mode
	}
	delete(all, session)
	if err := p.writeModes(all); err != nil {
		slog.Warn("phone mode: a settled mode could not be removed", "bot", botID, "error", err)
	}
	return ""
}
