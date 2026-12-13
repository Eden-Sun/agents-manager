package main

import (
	"fmt"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func liveRequires(c *core, group string, reason any) error {
	if c.rt.Mode != ports.ModeLive {
		return nil
	}
	return fmt.Errorf("live 模式缺 %s 的接線，拒絕啟動：%v", group, reason)
}
