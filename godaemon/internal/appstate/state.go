package appstate

import (
	"context"
	"sync"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type State struct {
	BotLocks       *BotLocks
	Background     *Background
	Startup        *Startup
	ForkLock       *Mutex
	DefaultSync    *Mutex
	FallbackTimers *TimerGens
	StallTimers    *TimerGens
	bootID         string
}

func New(bootID string) *State {
	if bootID == "" {
		bootID = db.NewULID()
	}
	return &State{
		BotLocks:       NewBotLocks(),
		Background:     NewBackground(),
		Startup:        NewStartup(),
		ForkLock:       NewMutex(),
		DefaultSync:    NewMutex(),
		FallbackTimers: NewTimerGens(),
		StallTimers:    NewTimerGens(),
		bootID:         bootID,
	}
}

func (s *State) PortMode() ports.Mode { return ports.ModeLive }

func (s *State) BootID() string { return s.bootID }

func (s *State) Go(ctx context.Context, name string, fn func(context.Context)) {
	s.Background.Go(ctx, name, fn)
}

func (s *State) Wait() { s.Background.Wait() }

func (s *State) Shutdown() <-chan struct{} { return s.Background.Shutdown() }

func (s *State) Stop() { s.Background.Stop() }

var daemonState = sync.OnceValue(func() *State { return New("daemon") })

func Daemon() *State { return daemonState() }
