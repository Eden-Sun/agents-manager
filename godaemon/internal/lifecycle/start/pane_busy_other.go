//go:build !windows

package start

import (
	"context"
	"time"
)

func logPaneWait(context.Context, HerdrClient, string, uint32, time.Time, bool) {}
