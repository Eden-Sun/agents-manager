package pickrules

import (
	"context"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
)

const detachTimeout = 5 * time.Second

var inflight sync.WaitGroup

func Detach(ctx context.Context, work func(context.Context)) {
	inflight.Add(1)
	go func() {
		defer inflight.Done()
		defer gosafe.Recover("pickrules.Detach")
		own, cancel := context.WithTimeout(context.WithoutCancel(ctx), detachTimeout)
		defer cancel()
		work(own)
	}()
}

func Wait() { inflight.Wait() }
