package main

import (
	"testing"

	resetAIAPI "github.com/Eden-Sun/agents-manager/godaemon/internal/api/aiapi"
	resetAITEXT "github.com/Eden-Sun/agents-manager/godaemon/internal/api/aitext"
	resetBotops "github.com/Eden-Sun/agents-manager/godaemon/internal/api/botops"
	resetBuildRemote "github.com/Eden-Sun/agents-manager/godaemon/internal/api/buildremote"
	resetCclass "github.com/Eden-Sun/agents-manager/godaemon/internal/api/cclass"
	resetDeploy "github.com/Eden-Sun/agents-manager/godaemon/internal/api/deploy"
	resetGithub "github.com/Eden-Sun/agents-manager/godaemon/internal/api/github"
	resetHerdrMaint "github.com/Eden-Sun/agents-manager/godaemon/internal/api/herdrmaint"
	resetHostChain "github.com/Eden-Sun/agents-manager/godaemon/internal/api/hostchain"
	resetHostGH "github.com/Eden-Sun/agents-manager/godaemon/internal/api/hostgh"
	resetHostHerdr "github.com/Eden-Sun/agents-manager/godaemon/internal/api/hostherdr"
	resetHostIdentity "github.com/Eden-Sun/agents-manager/godaemon/internal/api/hostidentity"
	resetHostLogin "github.com/Eden-Sun/agents-manager/godaemon/internal/api/hostlogin"
	resetHostUpdate "github.com/Eden-Sun/agents-manager/godaemon/internal/api/hostupdate"
	resetMiscReads "github.com/Eden-Sun/agents-manager/godaemon/internal/api/miscreads"
	resetMiscWrites "github.com/Eden-Sun/agents-manager/godaemon/internal/api/miscwrites"
	resetPanes "github.com/Eden-Sun/agents-manager/godaemon/internal/api/panes"
	resetPeers "github.com/Eden-Sun/agents-manager/godaemon/internal/api/peers"
	resetPreview "github.com/Eden-Sun/agents-manager/godaemon/internal/api/preview"
	resetProjGit "github.com/Eden-Sun/agents-manager/godaemon/internal/api/projgit"
	resetQuota "github.com/Eden-Sun/agents-manager/godaemon/internal/api/quotaapi"
	resetReleaseTriage "github.com/Eden-Sun/agents-manager/godaemon/internal/api/releasetriage"
	resetShare "github.com/Eden-Sun/agents-manager/godaemon/internal/api/share"
	resetUpdatesRead "github.com/Eden-Sun/agents-manager/godaemon/internal/api/updatesread"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	resetSupAPI "github.com/Eden-Sun/agents-manager/godaemon/internal/runners/supapi"
)

func releaseRouteRuntimes() {
	deps.Reset()
	resetAIAPI.Reset()
	resetAITEXT.Reset()
	resetBotops.Reset()
	resetBuildRemote.Reset()
	resetCclass.Reset()
	resetDeploy.Reset()
	resetGithub.Reset()
	resetHerdrMaint.Reset()
	resetHostChain.Reset()
	resetHostGH.Reset()
	resetHostHerdr.Reset()
	resetHostIdentity.Reset()
	resetHostLogin.Reset()
	resetHostUpdate.Reset()
	resetMiscReads.Reset()
	resetMiscWrites.Reset()
	resetPanes.Reset()
	resetPeers.Reset()
	resetPreview.Reset(resetPreview.Current())
	resetProjGit.Reset()
	resetQuota.Reset()
	resetReleaseTriage.Reset()
	resetShare.Reset()
	resetUpdatesRead.Reset()
	resetSupAPI.Reset()
}

func buildCoreForTest(t *testing.T, opts options) (*core, error) {
	t.Helper()
	t.Cleanup(releaseRouteRuntimes)
	edit := opts.beforeWire
	opts.beforeWire = func(c *core) {
		if c.rt.Mode == ports.ModeLive {
			keepLiveHTTPOffline(c)
		}
		if edit != nil {
			edit(c)
		}
	}
	c, err := buildCore(opts)
	if err == nil {
		closeMaintenanceOnCleanup(t, c)
		if !c.opts.live {
			t.Cleanup(func() { c.closeShadowResources() })
		}
	}
	return c, err
}

func closeMaintenanceOnCleanup(t *testing.T, c *core) {
	t.Helper()
	t.Cleanup(func() {
		if c.run.maintenance != nil {
			c.run.maintenance.Close()
		}
	})
}
