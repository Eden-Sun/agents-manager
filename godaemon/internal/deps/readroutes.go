package deps

import (
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
)

const ReadRoutesEnv = "AM_GO_READ_ROUTES"

func listedReads() (patterns []string, limited bool) {
	raw, limited := os.LookupEnv(ReadRoutesEnv)
	for p := range strings.SplitSeq(raw, ",") {
		if p = strings.TrimSpace(p); p != "" {
			patterns = append(patterns, p)
		}
	}
	return patterns, limited
}

func servedByGo(method, pattern, group string) bool {
	if standalone() {
		return true
	}
	if method == http.MethodGet {
		if patterns, limited := listedReads(); limited {
			return slices.Contains(patterns, pattern)
		}
	}
	return group == "" || P2GroupEnabled(group)
}

func ServedByGo(method, pattern string) bool {
	routeMetaMu.RLock()
	group, ok := "", false
	for _, r := range routeMeta {
		if r.method == method && r.pattern == pattern {
			group, ok = r.group, true
		}
	}
	routeMetaMu.RUnlock()
	if !ok {
		return false
	}
	return servedByGo(method, pattern, group)
}

func CheckReadRoutes() error {
	patterns, _ := listedReads()
	var unknown []string
	for _, p := range patterns {
		if _, ok := AccessOf(http.MethodGet, p); !ok {
			unknown = append(unknown, p)
		}
	}
	if len(unknown) > 0 {
		return fmt.Errorf("%s 列了沒有登記成 GET 的路由：%s", ReadRoutesEnv, strings.Join(unknown, "、"))
	}
	return nil
}
