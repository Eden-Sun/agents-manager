package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"runtime"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/extaccess"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func liveConfigInfo(dataDir string) (os.FileInfo, bool, error) {
	path := config.PathIn(dataDir)
	info, err := os.Stat(path)
	if err == nil {
		return info, false, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, false, err
	}
	if _, lerr := os.Lstat(path); !errors.Is(lerr, fs.ErrNotExist) {
		return nil, false, fmt.Errorf("設定檔 %s 是解析不了的 symlink，拒絕用空白設定啟動：%w", path, err)
	}
	switch _, dberr := os.Lstat(db.Path(dataDir)); {
	case dberr == nil:
		return nil, false, fmt.Errorf("資料庫 %s 還在，但找不到設定檔 %s。用空白設定啟動會移除所有專案，所以拒絕啟動：請先把 config.toml 還原到原位；要全新開始，請先把資料庫移到別的地方", db.Path(dataDir), path)
	case !errors.Is(dberr, fs.ErrNotExist):
		return nil, false, dberr
	}
	if err := config.CreateDefaultIfMissing(context.Background(), path, localfs.New()); err != nil {
		return nil, false, err
	}
	return nil, true, nil
}

func persistFreshExternalAccess(path, exe string) error {
	ctx := context.Background()
	store, err := config.OpenLiveStore(ctx, path, localfs.New())
	if err == nil {
		_, err = extaccess.InitializeConfig(ctx, store, false, runtime.GOOS == "windows", exe)
	}
	if err != nil {
		return fmt.Errorf("新安裝要先把 external_access = false 寫進 %s 才能建立資料庫，寫不進去所以拒絕啟動：%w", path, err)
	}
	return nil
}
