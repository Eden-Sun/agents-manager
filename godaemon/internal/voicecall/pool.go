package voicecall

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
)

const (
	defaultLocalHost = "local"
	pendingPrefix    = "pending-"
	pendingSuffix    = ".json"
)

func hostKey(host string) string {
	sum := sha256.Sum256([]byte(host))
	return hex.EncodeToString(sum[:8])
}

func pendingHostFile(host string) string {
	return pendingPrefix + hostKey(host) + pendingSuffix
}

type Pool struct {
	Bots     Bots
	Audio    Audio
	Talk     Talk
	Greeting func() [][]byte
	Language func() [][]byte
	NewID    func() string
	Timing   Timing
	HostOf   func(ctx context.Context, botID string) (string, error)
	Local    string

	records    *ALSA
	recovering chan struct{}
	admitMu    sync.Mutex
	mu         sync.Mutex
	hosts      map[string]*Service
	stopped    bool
}

func (p *Pool) localName() string {
	if p.Local != "" {
		return p.Local
	}
	return defaultLocalHost
}

func (p *Pool) hostOf(ctx context.Context, botID string) (string, error) {
	if p.HostOf == nil {
		return p.localName(), nil
	}
	host, err := p.HostOf(ctx, botID)
	if err != nil {
		return "", err
	}
	if host == "" {
		return p.localName(), nil
	}
	return host, nil
}

func (p *Pool) forHost(host string) *Service {
	if host == "" {
		host = p.localName()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.hosts == nil {
		p.hosts = make(map[string]*Service)
	}
	if svc, ok := p.hosts[host]; ok {
		return svc
	}
	svc := &Service{
		Bots:       p.Bots,
		Audio:      p.Audio,
		Talk:       p.Talk,
		Greeting:   p.Greeting,
		Language:   p.Language,
		NewID:      p.NewID,
		Timing:     p.Timing,
		records:    p.records,
		recovering: p.recovering,
		host:       host,
		local:      host == p.localName(),
		stopped:    p.stopped,
	}
	p.hosts[host] = svc
	return svc
}

func (p *Pool) snapshot() []*Service {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.hosts) == 0 {
		return nil
	}
	names := make([]string, 0, len(p.hosts))
	for name := range p.hosts {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]*Service, 0, len(names))
	for _, name := range names {
		out = append(out, p.hosts[name])
	}
	return out
}

func (p *Pool) waitRecovery(ctx context.Context) *Refusal {
	if p.recovering == nil {
		return nil
	}
	wait := p.Timing.Start
	if wait <= 0 {
		wait = DefaultTiming().Start
	}
	select {
	case <-p.recovering:
		return nil
	case <-ctx.Done():
		return &Refusal{Reason: RefuseEnding}
	case <-time.After(wait):
		return &Refusal{Reason: RefuseEnding}
	}
}

func (p *Pool) hasBot(botID string) bool {
	if botID == "" {
		return false
	}
	for _, svc := range p.snapshot() {
		svc.mu.Lock()
		busy := (svc.current != nil && svc.current.BotID == botID) || (svc.meeting != nil && svc.meeting.botID == botID)
		svc.mu.Unlock()
		if busy {
			return true
		}
	}
	return false
}

func (p *Pool) Start(ctx context.Context, botID string) (*Call, *Link, *Refusal) {
	if no := p.waitRecovery(ctx); no != nil {
		return nil, nil, no
	}
	host, err := p.hostOf(ctx, botID)
	if err != nil {
		slog.Warn("voice call: the bot's host could not be read, the call is refused", "bot", botID, "error", err)
		return nil, nil, &Refusal{Reason: EndRefused}
	}
	p.admitMu.Lock()
	defer p.admitMu.Unlock()
	target := p.forHost(host)
	if p.busyFor(botID, target) {
		return nil, nil, &Refusal{Reason: RefuseBusy}
	}
	return target.Start(ctx, botID)
}

func (p *Pool) ReserveMeetingFor(ctx context.Context, botID string) (*MeetingReservation, bool) {
	if no := p.waitRecovery(ctx); no != nil {
		return nil, false
	}
	host, err := p.hostOf(ctx, botID)
	if err != nil {
		return nil, false
	}
	p.admitMu.Lock()
	defer p.admitMu.Unlock()
	if p.hasBot(botID) {
		return nil, false
	}
	return p.forHost(host).reserveMeetingFor(botID)
}

func (p *Pool) Resume(botID, callID string, confirm bool) (*Call, *Link, *Refusal) {
	var refusal *Refusal
	for _, svc := range p.snapshot() {
		call, link, no := svc.Resume(botID, callID, confirm)
		if call != nil {
			return call, link, nil
		}
		if no != nil && no.Reason != RefuseGone {
			refusal = no
		}
	}
	if refusal != nil {
		return nil, nil, refusal
	}
	return nil, nil, &Refusal{Reason: RefuseGone}
}

func (p *Pool) HangUpCall(botID, callID string) bool {
	for _, svc := range p.snapshot() {
		if svc.HangUpCall(botID, callID) {
			return true
		}
	}
	return false
}

func (p *Pool) HoldStatus(botID, callID string) (HoldState, bool) {
	for _, svc := range p.snapshot() {
		if h, ok := svc.HoldStatus(botID, callID); ok {
			return h, true
		}
	}
	return HoldState{}, false
}

func (p *Pool) HangUp(botID string) {
	for _, svc := range p.snapshot() {
		svc.HangUp(botID)
	}
}

func (p *Pool) ActiveCall() (string, bool) {
	for _, svc := range p.snapshot() {
		if id, ok := svc.ActiveCall(); ok {
			return id, true
		}
	}
	return "", false
}

func (p *Pool) ActiveCalls() []string {
	var out []string
	for _, svc := range p.snapshot() {
		if id, ok := svc.ActiveCall(); ok {
			out = append(out, id)
		}
	}
	return out
}

func (p *Pool) IsActive(botID string) bool {
	if p == nil || botID == "" {
		return false
	}
	for _, svc := range p.snapshot() {
		if id, ok := svc.ActiveCall(); ok && id == botID {
			return true
		}
	}
	return false
}

func (p *Pool) Settle(ctx context.Context) bool {
	all := true
	for _, svc := range p.snapshot() {
		if !svc.Settle(ctx) {
			all = false
		}
	}
	return all
}

func (p *Pool) HangUpLeftover(ctx context.Context, o Owner) bool {
	return p.forHost(p.localName()).HangUpLeftover(ctx, o)
}

func (p *Pool) Shutdown(wait time.Duration) {
	p.mu.Lock()
	p.stopped = true
	svcs := make([]*Service, 0, len(p.hosts))
	for _, svc := range p.hosts {
		svcs = append(svcs, svc)
	}
	p.mu.Unlock()
	var wg sync.WaitGroup
	for _, svc := range svcs {
		wg.Add(1)
		go func(s *Service) {
			defer gosafe.Recover("pool shutdown")
			defer wg.Done()
			s.Shutdown(wait)
		}(svc)
	}
	wg.Wait()
}

func (p *Pool) PrepareRecovery(audio *ALSA) func(context.Context) {
	p.mu.Lock()
	p.records = audio
	p.recovering = make(chan struct{})
	for _, svc := range p.hosts {
		svc.records = audio
		svc.recovering = p.recovering
	}
	p.mu.Unlock()
	return func(ctx context.Context) {
		defer close(p.recovering)
		if ctx.Err() != nil {
			return
		}
		if err := audio.Prepare(); err != nil {
			slog.Warn("voice call: the audio files could not be written", "error", err)
		}
		left, err := audio.Leftover()
		if err != nil {
			slog.Warn("voice call: the record of the previous call could not be read", "error", err)
		}
		loaded := map[string]*doubted{}
		entries, err := os.ReadDir(audio.Dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("voice call: the pending hang-up directory could not be read", "error", err)
		}
		for _, ent := range entries {
			name := ent.Name()
			if ent.IsDir() || !strings.HasPrefix(name, pendingPrefix) || !strings.HasSuffix(name, pendingSuffix) {
				continue
			}
			var item doubted
			raw, rerr := os.ReadFile(audio.path(name))
			if rerr == nil {
				rerr = json.Unmarshal(raw, &item)
			}
			if rerr != nil || item.BotID == "" || item.RunID == "" {
				slog.Warn("voice call: the pending hang-up could not be read", "file", name, "error", rerr)
				_ = audio.remove(name)
				continue
			}
			host := item.Host
			if host == "" {
				host = p.resolvePendingHost(ctx, item.BotID)
				item.Host = host
			}
			cp := item
			loaded[host] = &cp
		}
		raw, rerr := os.ReadFile(audio.path(pendingFile))
		if rerr == nil {
			var legacy doubted
			if jerr := json.Unmarshal(raw, &legacy); jerr != nil || legacy.BotID == "" || legacy.RunID == "" {
				slog.Warn("voice call: the pending hang-up could not be read", "file", pendingFile, "error", jerr)
			} else {
				host := legacy.Host
				if host == "" {
					host = p.resolvePendingHost(ctx, legacy.BotID)
					legacy.Host = host
				}
				if _, exists := loaded[host]; !exists {
					cp := legacy
					loaded[host] = &cp
					svc := p.forHost(host)
					svc.mu.Lock()
					svc.unsure = &cp
					svc.savePending()
					svc.mu.Unlock()
				}
			}
			_ = audio.remove(pendingFile)
		} else if !errors.Is(rerr, os.ErrNotExist) {
			slog.Warn("voice call: the pending hang-up could not be read", "file", pendingFile, "error", rerr)
		}
		local := p.localName()
		if left != nil {
			cur, ok := loaded[local]
			if !ok || cur.Owner != *left {
				item := &doubted{Owner: *left, Host: local, Until: time.Now().Add(p.Timing.RetryFor)}
				loaded[local] = item
				svc := p.forHost(local)
				svc.mu.Lock()
				svc.unsure = item
				svc.savePending()
				svc.mu.Unlock()
			}
		}
		var wg sync.WaitGroup
		for host, item := range loaded {
			svc := p.forHost(host)
			svc.mu.Lock()
			if svc.stopped {
				svc.mu.Unlock()
				continue
			}
			svc.unsure = item
			svc.mu.Unlock()
			wg.Add(1)
			go func(s *Service, d *doubted) {
				defer wg.Done()
				defer func() {
					if r := recover(); r != nil {
						slog.Error("voice call: startup recovery panicked", "host", s.host, "panic", r)
					}
				}()
				attempt, cancel := context.WithTimeout(ctx, s.Timing.HangUp)
				defer cancel()
				if s.settle(attempt) || ctx.Err() != nil {
					return
				}
				if !time.Now().Before(d.Until) {
					s.mu.Lock()
					defer s.mu.Unlock()
					if !s.stopped && s.unsure == d {
						slog.Warn("voice call: hang-up unconfirmed after the final startup check", "bot", d.BotID)
						s.clearPending()
						s.unsure = nil
					}
					return
				}
				slog.Warn("voice call: startup could not confirm the previous hang-up, retrying in the background", "bot", d.BotID)
				s.retryHangUp(4)
			}(svc, item)
		}
		wg.Wait()
	}
}

func (p *Pool) resolvePendingHost(ctx context.Context, botID string) string {
	if host, err := p.hostOf(ctx, botID); err == nil && host != "" {
		return host
	}
	return p.localName()
}
