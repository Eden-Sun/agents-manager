package aiapi

import (
	"context"
	"net/http"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/api/axumjson"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/services/ai/changelogtext"
)

type translationAnswer func(s *changelogtext.Service, ctx context.Context, q changelogtext.Query) (map[string]any, bool)

func translation(answer translationAnswer) handler {
	return func(rt *Runtime, r *http.Request) (map[string]any, error) {
		var kind, host, from, to *string
		if err := readQuery(r, axumjson.Option("kind", &kind), axumjson.Option("host", &host), axumjson.Option("from", &from), axumjson.Option("to", &to)); err != nil {
			return nil, err
		}
		body, ok := answer(rt.Changelog, r.Context(), changelogtext.Query{Kind: text(kind), Host: text(host), From: text(from), To: text(to)})
		if !ok {
			return nil, onlyRust(errConfigUnreadable)
		}
		return body, nil
	}
}

func text(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

var (
	getTranslation  = translation((*changelogtext.Service).Get)
	postTranslation = translation((*changelogtext.Service).Post)
)
