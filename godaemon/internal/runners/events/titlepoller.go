package events

import (
	"context"
	"errors"
	"time"
)

const TitlePollEvery = 4 * time.Second

type TitleHost struct {
	Name      string
	Local     bool
	Connected bool
}

type TitleDeps struct {
	Hosts            func(ctx context.Context) []TitleHost
	SessionFor       func(ctx context.Context, host string) (string, bool)
	Poll             func(ctx context.Context, host, session, fallback string)
	MainSession      func() string
	DefaultConnected func() bool
}

type TitlePoller struct {
	d     TitleDeps
	every time.Duration
}

func NewTitlePoller(d TitleDeps) (*TitlePoller, error) {
	if d.Hosts == nil || d.SessionFor == nil || d.Poll == nil || d.MainSession == nil || d.DefaultConnected == nil {
		return nil, errors.New("title poller: every dependency is required")
	}
	return &TitlePoller{d: d, every: TitlePollEvery}, nil
}

func (p *TitlePoller) Round(ctx context.Context) {
	for _, h := range p.d.Hosts(ctx) {
		if !h.Local && !h.Connected {
			continue
		}
		session, ok := p.d.SessionFor(ctx, h.Name)
		if !ok {
			continue
		}
		p.d.Poll(ctx, h.Name, session, session)
	}
	if main := p.d.MainSession(); main != "default" && p.d.DefaultConnected() {
		p.d.Poll(ctx, LocalHost, "default", main)
	}
}

func (p *TitlePoller) Run(ctx context.Context) {
	for {
		if !sleep(ctx, p.every) {
			return
		}
		p.Round(ctx)
	}
}
