package core

import "sync"

type ProjRuntime struct {
	Projects   ProjectHooks
	Relocator  Relocator
	Hosts      Hosts
	Deputy     DeputyValidator
	ExpertGate func(host string) sync.Locker
}
