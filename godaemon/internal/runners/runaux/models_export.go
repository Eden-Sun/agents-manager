package runaux

import "context"

func (m *Models) CodexRPC(ctx context.Context, host string, home *string, method string, params any) (any, error) {
	return m.codexRPCIn(ctx, host, home, method, params)
}

func (m *Models) IdentityHome(ctx context.Context, host string, identity *string, kind, varName string) (*string, error) {
	return m.identityHome(ctx, host, identity, kind, varName)
}

func (m *Models) ClaudeDefaultEffort(ctx context.Context, host string, identity *string, alias string) (string, error) {
	dir, err := m.identityHome(ctx, host, identity, "claude", "CLAUDE_CONFIG_DIR")
	if err != nil {
		return "", err
	}
	text, err := m.readOptional(ctx, host, HomeFileExpr(dir, ".claude", "settings.json"))
	if err != nil {
		return "", err
	}
	global, perModel := ParseClaudeEffortSettings(text)
	alias = asciiLower(alias)
	if effort, ok := ClaudeAccountEffort(global, perModel, alias); ok {
		return effort, nil
	}
	return ClaudeBuiltinDefaultEffort(alias), nil
}
