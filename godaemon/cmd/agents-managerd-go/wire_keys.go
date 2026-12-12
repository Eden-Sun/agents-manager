package main

import (
	"context"
	"io/fs"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/keyfile"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (c *core) keyStore() keyfile.Store {
	if c.rt.Mode == ports.ModeLive {
		return keyfile.Store{Files: c.rt.LocalFS, Config: c.rt.ConfigReader}
	}
	return keyfile.Store{Files: shadowKeyFiles{c: c, LocalFS: c.rt.LocalFS}, Config: c.rt.ConfigReader}
}

type shadowKeyFiles struct {
	c *core
	ports.LocalFS
}

func (f shadowKeyFiles) ReadFile(context.Context, string, int64) ([]byte, error) {
	return nil, f.c.outbound.guard("讀金鑰檔")
}

func (f shadowKeyFiles) ReadDir(context.Context, string) ([]fs.DirEntry, error) {
	return nil, f.c.outbound.guard("讀金鑰檔")
}

func (f shadowKeyFiles) Stat(context.Context, string) (fs.FileInfo, error) {
	return nil, f.c.outbound.guard("讀金鑰檔")
}

func (f shadowKeyFiles) Lstat(context.Context, string) (fs.FileInfo, error) {
	return nil, f.c.outbound.guard("讀金鑰檔")
}

func (f shadowKeyFiles) OpenRegular(context.Context, string) (ports.FileHandle, error) {
	return nil, f.c.outbound.guard("讀金鑰檔")
}

func (f shadowKeyFiles) OpenFollow(context.Context, string) (ports.FileHandle, error) {
	return nil, f.c.outbound.guard("讀金鑰檔")
}

func (f shadowKeyFiles) StatIdentity(context.Context, string) (ports.FileStat, error) {
	return ports.FileStat{}, f.c.outbound.guard("讀金鑰檔")
}

func (f shadowKeyFiles) Readlink(context.Context, string) (string, error) {
	return "", f.c.outbound.guard("讀金鑰檔")
}

func (f shadowKeyFiles) Canonicalize(context.Context, string) (string, error) {
	return "", f.c.outbound.guard("讀金鑰檔")
}
