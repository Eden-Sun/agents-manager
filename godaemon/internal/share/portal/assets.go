package portal

import (
	"net/http"
	"path"
	"slices"
	"strings"
)

const (
	assetPrefix    = "/assets/"
	immutableCache = "public, max-age=31536000, immutable"
)

var assetExts = []string{".js", ".css", ".woff2", ".woff", ".svg", ".png", ".webp", ".ico", ".map"}

func assetPathOK(p string) bool {
	for seg := range strings.SplitSeq(p, "/") {
		if seg == "" || strings.HasPrefix(seg, ".") {
			return false
		}
	}
	return slices.Contains(assetExts, path.Ext(p))
}

func (p *Portal) asset(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("path")
	if !assetPathOK(name) || p.d.Embedded == nil || !p.d.Embedded(w, r, "assets/"+name) {
		notFound(w)
	}
}
