package runaux

import "context"

func (m *Models) CodexRPC(ctx context.Context, host string, home *string, method string, params any) (any, error) {
	return m.codexRPCIn(ctx, host, home, method, params)
}

func (m *Models) IdentityHome(ctx context.Context, host string, identity *string, kind, varName string) (*string, error) {
	return m.identityHome(ctx, host, identity, kind, varName)
}
