package config

type LedgerCfg struct {
	AutoIngest bool `toml:"auto_ingest"`
}

func (l LedgerCfg) IsDefault() bool { return !l.AutoIngest }
