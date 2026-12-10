package tools

func (c *Cache) HerdrCLI(host string) *string {
	c.mu.Lock()
	defer c.mu.Unlock()
	ht, ok := c.hosts[host]
	if !ok || ht.HerdrCLI == nil {
		return nil
	}
	cli := *ht.HerdrCLI
	return &cli
}

func (c *Cache) SetHerdrCLI(host string, cli *string, current func() bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !current() {
		return false
	}
	if ht, ok := c.hosts[host]; ok {
		ht.HerdrCLI = cli
	}
	return true
}
