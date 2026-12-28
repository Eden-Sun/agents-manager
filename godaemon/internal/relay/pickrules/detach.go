package pickrules

import (
	"context"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
)

const (
	detachTimeout = 5 * time.Second
	maxInflight   = 4
)

var (
	inflight sync.WaitGroup
	slots    = make(chan struct{}, maxInflight)
)

func Detach(ctx context.Context, work func(context.Context)) {
	select {
	case slots <- struct{}{}:
	default:
		return
	}
	inflight.Add(1)
	go func() {
		defer inflight.Done()
		defer func() { <-slots }()
		defer gosafe.Recover("pickrules.Detach")
		own, cancel := context.WithTimeout(context.WithoutCancel(ctx), detachTimeout)
		defer cancel()
		work(own)
	}()
}

func Wait() { inflight.Wait() }
