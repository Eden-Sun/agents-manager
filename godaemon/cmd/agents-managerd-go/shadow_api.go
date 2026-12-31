package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appdir"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/wsticket"
)

const (
	shadowNoUpstream  = "shadow_no_upstream"
	shadowRefused     = "shadow_refused"
	shadowUITokenFile = "ui-token"
	shadowTokenLimit  = 4096
)

var shadowRefusedRoutes = map[string]bool{
	http.MethodPost + " /api/fs/dirs": true,
}

func shadowDenied(reason string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _, pattern := deps.IsGoOwnedRoute(r)
		if pattern == "" && r.Pattern != "/" {
			pattern = r.Pattern
		}
		var route any
		if pattern != "" {
			route = pattern[strings.Index(pattern, " ")+1:]
		}
		body, err := json.Marshal(struct {
			Error      string `json:"error"`
			Reason     string `json:"reason"`
			Method     string `json:"method"`
			Route      any    `json:"route"`
			Registered bool   `json:"registered"`
		}{"unavailable", reason, r.Method, route, route != nil})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write(body)
	})
}

func shadowReject() http.Handler {
	return deps.Forwarded(shadowDenied(shadowNoUpstream))
}

func shadowRefuseRoute(method, pattern string) http.Handler {
	if shadowRefusedRoutes[method+" "+pattern] {
		return shadowDenied(shadowRefused)
	}
	return nil
}

type shadowToken struct {
	dir *os.Root
	rel string
}

func (t shadowToken) Current() (string, error) {
	link, err := t.dir.Lstat(t.rel)
	if err != nil {
		return "", err
	}
	h, err := t.dir.OpenFile(t.rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer h.Close()
	st, err := h.Stat()
	if err != nil {
		return "", err
	}
	if !link.Mode().IsRegular() || !os.SameFile(link, st) || db.NlinkFile(h, st) != 1 {
		return "", fmt.Errorf("影子目錄的 %s 必須是唯一硬連結的一般檔案", t.rel)
	}
	if st.Mode().Perm()&0o077 != 0 {
		if err := h.Chmod(0o600); err != nil {
			return "", err
		}
	}
	raw, err := io.ReadAll(io.LimitReader(h, shadowTokenLimit))
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return "", fmt.Errorf("影子目錄的 %s 是空的", t.rel)
	}
	return token, nil
}

func shadowUIToken(dir *os.Root) (auth.Token, error) {
	token := shadowToken{dir: dir, rel: shadowUITokenFile}
	h, err := dir.OpenFile(shadowUITokenFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		secret := make([]byte, 32)
		if _, err = rand.Read(secret); err == nil {
			_, err = h.WriteString(hex.EncodeToString(secret) + "\n")
		}
		if err = errors.Join(err, h.Close()); err != nil {
			_ = dir.Remove(shadowUITokenFile)
			return nil, err
		}
	} else if !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	if _, err := token.Current(); err != nil {
		return nil, err
	}
	return token, nil
}

func (c *core) openShadowAPI() error {
	if _, err := shadowConfigPath(c); err != nil {
		return err
	}
	shadowCfg, err := config.Load(c.shadowRoot)
	if err != nil {
		return err
	}
	token, err := shadowUIToken(c.shadowDir)
	if err != nil {
		return fmt.Errorf("影子 UI token：%w", err)
	}
	services := map[string]auth.Token{}
	for _, id := range serviceTokenIDs {
		services[id] = shadowToken{dir: c.shadowDir, rel: auth.ServiceTokenPath(id)}
	}
	release, err := db.AdoptShadowRW(c.shadowRoot, c.conn)
	if err != nil {
		return err
	}
	deps.SetEmitter(nil)
	deps.Configure(deps.Deps{
		DB: c.conn, DataDir: c.shadowRoot, UIToken: token, OutboxExpiredKeepDays: shadowCfg.Server.OutboxExpiredKeepDaysOrDefault(), ServiceTokens: services,
		FleetOperators: c.fleetOperators, Upstream: shadowReject(),
		Refuse: shadowRefuseRoute, WSTickets: wsticket.New(),
	})
	c.onShutdown = append(c.onShutdown, func() {
		liveWS.Store(nil)
		deps.SetEmitter(nil)
		deps.Reset()
		release()
	})
	return nil
}

func formalDataDirs(liveDataDir string) []string {
	dirs := []string{liveDataDir}
	def := appdir.DefaultDir()
	if def != liveDataDir {
		dirs = append(dirs, def)
	}
	if dir := os.Getenv("AM_DATA_DIR"); dir != "" && dir != liveDataDir && dir != def {
		dirs = append(dirs, dir)
	}
	return dirs
}

func resolveExisting(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return resolveMissing(path, 0)
}

func resolveMissing(path string, links int) (string, error) {
	real, err := filepath.EvalSymlinks(path)
	if err == nil || !errors.Is(err, fs.ErrNotExist) || filepath.Dir(path) == path {
		return real, err
	}
	if links >= 40 {
		return "", fmt.Errorf("too many symbolic links: %s", path)
	}
	parent, err := resolveMissing(filepath.Dir(path), links)
	if err != nil {
		return "", err
	}
	path = filepath.Join(parent, filepath.Base(path))
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return path, nil
	}
	if err != nil {
		return "", err
	}
	if info.Mode()&fs.ModeSymlink == 0 {
		return path, nil
	}
	target, err := os.Readlink(path)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(parent, target)
	}
	return resolveMissing(target, links+1)
}

func checkShadowPort(port uint16, liveDataDir string) error {
	for _, dir := range formalDataDirs(liveDataDir) {
		cfg, err := config.Load(dir)
		if err != nil {
			return fmt.Errorf("cannot verify ports for --shadow-db: %w", err)
		}
		addrs := []string{cfg.Server.Listen}
		if cfg.Share.Listen != nil {
			addrs = append(addrs, *cfg.Share.Listen)
		}
		reserved := port == cfg.Preview.Port()
		for _, addr := range addrs {
			_, value, err := net.SplitHostPort(strings.TrimSpace(addr))
			if err != nil {
				continue
			}
			number, err := strconv.ParseUint(value, 10, 16)
			reserved = reserved || (err == nil && uint16(number) == port)
		}
		if reserved {
			return fmt.Errorf("--shadow-db cannot use port %d reserved by the live configuration; choose another --port <unused-port>", port)
		}
	}
	return nil
}

func sameFileAbove(path, other string) bool {
	target, err := os.Stat(other)
	if err != nil {
		return false
	}
	for {
		if st, err := os.Stat(path); err == nil && os.SameFile(st, target) {
			return true
		}
		if filepath.Dir(path) == path {
			return false
		}
		path = filepath.Dir(path)
	}
}

func overlaps(a, b string) bool {
	return within(a, b) || within(b, a) || sameFileAbove(a, b) || sameFileAbove(b, a)
}

func formalHomeDir() string {
	if home, err := os.UserHomeDir(); err == nil {
		return home
	}
	if account, err := user.Current(); err == nil && account.HomeDir != "" {
		return account.HomeDir
	}
	return "."
}

func resolveConfiguredDataDir(configDir, value string) (string, error) {
	if value == "~" || strings.HasPrefix(value, "~/") {
		value = formalHomeDir() + value[1:]
	}
	path := configDir
	rest := value
	if vol := filepath.VolumeName(value); vol != "" {
		path = vol + string(filepath.Separator)
		rest = value[len(vol):]
	} else if filepath.IsAbs(value) {
		path = string(filepath.Separator)
	}
	for part := range strings.SplitSeq(rest, string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		path = filepath.Join(path, part)
		if part == ".." {
			continue
		}
		if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return "", err
		}
		real, err := filepath.EvalSymlinks(path)
		if err != nil {
			return "", err
		}
		path = real
	}
	return path, nil
}

func formalIsolationDirs(root, liveDataDir string) ([]string, error) {
	var formal []string
	for _, dir := range formalDataDirs(liveDataDir) {
		real, err := resolveExisting(dir)
		if err != nil {
			return nil, fmt.Errorf("解析正式資料目錄 %s：%w", dir, err)
		}
		formal = append(formal, real)
		configPath, err := resolveExisting(config.PathIn(real))
		if err != nil {
			return nil, fmt.Errorf("檢查正式設定所在目錄：%w", err)
		}
		if within(configPath, root) || sameFileAbove(configPath, root) {
			return nil, fmt.Errorf("正式資料目錄的設定檔與影子目錄重疊")
		}
		cfg, err := config.Load(real)
		if err != nil {
			return nil, fmt.Errorf("無法確認正式資料目錄設定")
		}
		if cfg.Server.DataDir == nil {
			continue
		}
		if value := strings.TrimSpace(*cfg.Server.DataDir); value != "" {
			data, err := resolveConfiguredDataDir(real, value)
			if err != nil {
				return nil, fmt.Errorf("解析正式資料目錄設定：%w", err)
			}
			formal = append(formal, data)
		}
	}
	return formal, nil
}

func checkShadowIsolation(root, shadowDB, liveDataDir string) error {
	formal, err := formalIsolationDirs(root, liveDataDir)
	if err != nil {
		return err
	}
	refuse := func(what, path string) error {
		for _, dir := range formal {
			if overlaps(path, dir) {
				return fmt.Errorf("%s %s 不得等於、包含或位於正式資料目錄 %s", what, path, dir)
			}
		}
		return nil
	}
	if err := refuse("影子根目錄", root); err != nil {
		return err
	}
	file, err := resolveExisting(shadowDB)
	if err != nil {
		return fmt.Errorf("解析影子 DB：%w", err)
	}
	if err := refuse("影子 DB", file); err != nil {
		return err
	}
	var liveFiles []fs.FileInfo
	names := []string{config.PathIn(""), shadowUITokenFile}
	for _, id := range serviceTokenIDs {
		names = append(names, auth.ServiceTokenPath(id))
	}
	for _, dir := range formal {
		for _, name := range names {
			path := filepath.Join(dir, name)
			real, err := resolveExisting(path)
			if err != nil {
				return fmt.Errorf("檢查正式資料目錄的檔案 %s：%w", path, err)
			}
			if within(real, root) || sameFileAbove(real, root) {
				return fmt.Errorf("正式資料目錄的檔案 %s 與影子目錄重疊", path)
			}
			st, err := os.Stat(real)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			if st.Mode().IsRegular() {
				liveFiles = append(liveFiles, st)
			}
		}
	}
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("檢查影子根目錄：%w", err)
		}
		var st fs.FileInfo
		switch {
		case entry.Type()&fs.ModeSymlink != 0:
			real, err := resolveExisting(path)
			if err != nil {
				return fmt.Errorf("解析影子根目錄裡的符號連結 %s：%w", path, err)
			}
			if err := refuse("影子根目錄裡的符號連結 "+path+" 指到的", real); err != nil {
				return err
			}
			st, err = os.Stat(path)
			if errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("影子根目錄裡有懸空符號連結 %s：%w", path, err)
			}
			if err != nil {
				return err
			}
		case entry.Type().IsRegular() && len(liveFiles) > 0:
			st, err = entry.Info()
			if err != nil {
				return err
			}
		default:
			return nil
		}
		for _, live := range liveFiles {
			if os.SameFile(st, live) {
				return fmt.Errorf("影子檔案 %s 與正式資料目錄共用檔案", path)
			}
		}
		return nil
	})
}
