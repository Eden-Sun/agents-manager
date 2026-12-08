package hookrecv

import "github.com/Eden-Sun/agents-manager/godaemon/internal/tools"

const defaultClaudeIdentity = "cc0"

func ClaudeAccountFromTools(table map[string]tools.HostTools, host string, identity *string) (email, warning *string) {
	name := defaultClaudeIdentity
	if identity != nil {
		name = *identity
	}
	info, ok := table[host].Identities[name]
	if !ok {
		return nil, nil
	}
	loggedOut := info.LoggedIn != nil && !*info.LoggedIn
	if identity != nil && loggedOut {
		w := "身份 " + name + " 在 " + host + " 沒有登入：claude 會退回這台機器預設（cc0）的帳號執行（macOS 存在 Keychain、Linux 存在 ~/.claude/.credentials.json）。請在這個 Bot 按「登入 / 切換帳號」。"
		return nil, &w
	}
	if !loggedOut && info.Account != nil {
		account := *info.Account
		return &account, nil
	}
	return nil, nil
}
