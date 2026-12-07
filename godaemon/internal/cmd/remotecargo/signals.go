package remotecargo

import (
	"os"
	"os/signal"
	"syscall"
)

func installSignalHandlers() {
	ch := make(chan os.Signal, 2)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		first := true
		for s := range ch {
			sig := int32(s.(syscall.Signal))
			if first {
				first = false
				receivedSignal.Store(sig)
				continue
			}
			os.Exit(128 + int(sig))
		}
	}()
}
