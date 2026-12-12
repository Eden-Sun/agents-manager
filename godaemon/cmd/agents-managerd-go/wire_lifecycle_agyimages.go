package main

import (
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/agyimages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/runwire"
)

func wireLifecycleAgyImages(c *core) error {
	images, err := agyimages.New(agyimages.Deps{
		Store: c.store, Files: c.rt.LocalFS, Exec: c.rt.HostExec, Clock: c.rt.Clock,
		Hosts: scheduleAgyHosts{c.hosts.authority}, Identities: pendingIdentities{c},
		DataDir: c.rt.RuntimeMeta.DataDir(),
		Bind:    runwire.StartingSends{}.BindAttachmentsTx,
		Emit:    c.lcPoll.messages.EmitMessageAdded,
	})
	if err != nil {
		return err
	}
	c.lcSend.peers.AgyImagesBegin = images.Begin
	c.lcRun.peers.AgyImagesLoop = images.Loop
	for i := range c.loops {
		if c.loops[i].name == runwire.LoopAgyImages {
			c.loops[i].restartable = true
		}
	}
	return nil
}
