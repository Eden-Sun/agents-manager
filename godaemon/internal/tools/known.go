package tools

func (c *Cache) IdentityKnown(host, identity string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	ht, ok := c.hosts[host]
	if !ok {
		return false
	}
	_, ok = ht.Identities[identity]
	return ok
}
