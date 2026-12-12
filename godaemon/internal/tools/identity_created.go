package tools

import "slices"

type CreatedIdentity struct {
	Name      string
	Kind      string
	Source    string
	ConfigDir *string
}

const createdIdentityReason = "新建於遠端，尚未登入"

func (c *Cache) RecordCreatedIdentities(host, now string, created []CreatedIdentity) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ht, ok := c.hosts[host]
	if !ok {
		ht = &HostTools{Tools: map[string]ToolInfo{}, CheckedAt: now}
		c.hosts[host] = ht
	}
	if ht.Identities == nil {
		ht.Identities = map[string]IdentityInfo{}
	}
	for _, i := range created {
		if slices.Contains(ht.UnsyncableAliases, i.Name) {
			continue
		}
		if _, known := identityNamed(ht.ShellIdentities, i.Name); i.Source == SourceShell && !known {
			env := map[string]string{}
			if i.ConfigDir != nil {
				env["CLAUDE_CONFIG_DIR"] = *i.ConfigDir
			}
			ht.ShellIdentities = append(slices.Clip(ht.ShellIdentities), Identity{Name: i.Name, Kind: i.Kind, Env: env, Args: []string{}})
		}
		info := UnknownIdentity(i.Name, i.Kind, i.Source, i.ConfigDir)
		reason := createdIdentityReason
		info.LoggedIn, info.Reason = boolPtr(false), &reason
		ht.Identities[i.Name] = info
	}
}
