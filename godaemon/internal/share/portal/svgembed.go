package portal

import (
	"bytes"
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/compose"
)

type svgEmbed func(ctx context.Context, svg []byte) ([]byte, bool)

func isSVG(name string) bool {
	mime, ok := InlineImage(name)
	return ok && mime == "image/svg+xml"
}

func remoteSVGEmbed(site *admin.RemoteSite) svgEmbed {
	return func(ctx context.Context, svg []byte) ([]byte, bool) {
		if !site.Conn.IsCurrentNow() {
			return nil, false
		}
		return compose.EmbedRemote(ctx, site, svg), true
	}
}

func (a SiteAttachments) localSVGEmbed(botID string) svgEmbed {
	return func(ctx context.Context, svg []byte) ([]byte, bool) {
		if !compose.WantsEmbed(svg) {
			return svg, true
		}
		folder, ok := a.workspace(ctx, botID)
		out, res := compose.EmbedLocal(ctx, compose.DefaultSlots, svg, folder, ok)
		if res == compose.LocalBusy {
			return nil, false
		}
		return out, true
	}
}

func (p *Portal) embedSVG(ctx context.Context, name string, dl *ShareDownload) (*ShareDownload, bool) {
	if dl.embed == nil || !isSVG(name) {
		return dl, true
	}
	var buf bytes.Buffer
	collected := p.sendExact(ctx, &buf, dl)
	dl.Close()
	if !collected {
		return nil, false
	}
	out, ok := dl.embed(ctx, buf.Bytes())
	if !ok {
		return nil, false
	}
	return newDownload(dl.Name, uint64(len(out)), out, bytes.NewReader(nil), false, func() error { return nil }), true
}
