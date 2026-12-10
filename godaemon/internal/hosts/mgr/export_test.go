//go:build unix

package mgr

var (
	NewTestManager = newTestManager
	ServeLocalPing = serveLocalPing
	GPUCfg         = gpuCfg
	WaitFor        = waitFor
)

func CtlPath(m *Manager, name string) string { return m.ctlPath(name) }
