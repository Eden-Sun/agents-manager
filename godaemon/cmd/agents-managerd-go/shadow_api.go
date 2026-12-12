package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/auth"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/deps"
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
	cfg, err := config.Load(c.shadowRoot)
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
		DB: c.conn, DataDir: c.shadowRoot, UIToken: token, ServiceTokens: services,
		FleetOperators: cfg.Agents.FleetOperators, Upstream: shadowReject(),
		Standalone: true, Refuse: shadowRefuseRoute,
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
	dirs := []string{liveDataDir, defaultDataDir()}
	if dir := os.Getenv("AM_DATA_DIR"); dir != "" {
		dirs = append(dirs, dir)
	}
	return dirs
}

func resolveExisting(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	rest := ""
	for {
		real, err := filepath.EvalSymlinks(path)
		if err == nil {
			return filepath.Join(real, rest), nil
		}
		if !errors.Is(err, fs.ErrNotExist) || filepath.Dir(path) == path {
			return "", err
		}
		rest = filepath.Join(filepath.Base(path), rest)
		path = filepath.Dir(path)
	}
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

func checkShadowIsolation(root, shadowDB, liveDataDir string) error {
	var formal []string
	for _, dir := range formalDataDirs(liveDataDir) {
		real, err := resolveExisting(dir)
		if err != nil {
			return fmt.Errorf("解析正式資料目錄 %s：%w", dir, err)
		}
		formal = append(formal, real)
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
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("檢查影子根目錄：%w", err)
		}
		if entry.Type()&fs.ModeSymlink == 0 {
			return nil
		}
		target, err := os.Readlink(path)
		if err != nil {
			return err
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}
		real, err := resolveExisting(target)
		if err != nil {
			return fmt.Errorf("解析影子根目錄裡的符號連結 %s：%w", path, err)
		}
		return refuse("影子根目錄裡的符號連結 "+path+" 指到的", real)
	})
}
