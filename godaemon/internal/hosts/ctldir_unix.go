//go:build unix

package hosts

import (
	"fmt"
	"os"
	"strconv"
	"syscall"
)

func ShortDir(slug string, hasSlug bool) string {
	base := "/tmp/agents-manager-" + strconv.Itoa(os.Geteuid())
	if hasSlug {
		return base + "-" + slug
	}
	return base
}

func EnsurePrivateDir(path string) error {
	if err := os.Mkdir(path, 0o700); err != nil && !os.IsExist(err) {
		return fmt.Errorf("建立 ssh 控制目錄 %s: %w", path, err)
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("檢查 ssh 控制目錄 %s: %w", path, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return fmt.Errorf("不安全的 ssh 控制目錄 %s：不是一般目錄（可能是符號連結）", path)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("不安全的 ssh 控制目錄 %s：無法讀取擁有者", path)
	}
	if me := os.Geteuid(); int(st.Uid) != me {
		return fmt.Errorf("不安全的 ssh 控制目錄 %s：擁有者是 uid %d，不是目前的 uid %d", path, st.Uid, me)
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("不安全的 ssh 控制目錄 %s：權限 %o 允許其他人存取（需要 0700）", path, perm)
	}
	return nil
}
