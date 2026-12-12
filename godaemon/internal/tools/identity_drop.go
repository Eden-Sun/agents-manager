package tools

func (c *Cache) DropConfigIdentity(host, name string, touches func(host string) bool) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var gone []string
	if _, ok := c.hosts[host]; !ok {
		gone = append(gone, host)
	}
	for h, ht := range c.hosts {
		if !touches(h) {
			continue
		}
		delete(ht.Identities, name)
		shell, ok := identityNamed(ht.ShellIdentities, name)
		if !ok {
			gone = append(gone, h)
			continue
		}
		if ht.Identities == nil {
			ht.Identities = map[string]IdentityInfo{}
		}
		var dir *string
		if d, ok := shell.Env["CLAUDE_CONFIG_DIR"]; ok {
			dir = &d
		}
		ht.Identities[name] = UnknownIdentity(shell.Name, shell.Kind, SourceShell, dir)
	}
	return gone
}

func identityNamed(list []Identity, name string) (Identity, bool) {
	for _, i := range list {
		if i.Name == name {
			return i, true
		}
	}
	return Identity{}, false
}
