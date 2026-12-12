package runtime

import "github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/core"

func (r *Runtime) startOwner(spec RunSpec, ticket *core.RunTicket, cell *joinCell, id *tag) {
	r.owners.Add(1)
	go func() {
		defer r.owners.Done()
		r.own(spec, ticket, cell, id)
	}()
}

func (r *Runtime) WaitOwners() {
	r.owners.Wait()
}
