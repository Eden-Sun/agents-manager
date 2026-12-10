package compose

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/share/admin"
)

const RemotePhotosTotalMax = 64 * 1024 * 1024

func Embed(svg []byte, folder string) ([]byte, bool) {
	return EmbedWith(svg, LocalSource{Folder: folder})
}

type LocalOutcome int

const (
	LocalUnchanged LocalOutcome = iota
	LocalEmbedded
	LocalBusy
)

func EmbedLocal(ctx context.Context, slots *Slots, svg []byte, folder string, haveFolder bool) ([]byte, LocalOutcome) {
	if !WantsEmbed(svg) || !haveFolder {
		return svg, LocalUnchanged
	}
	release, ok := slots.Acquire(ctx, ComposeWait)
	if !ok {
		return nil, LocalBusy
	}
	defer release()
	out, changed := Embed(svg, folder)
	if !changed {
		return svg, LocalUnchanged
	}
	return out, LocalEmbedded
}

type RemotePhotos interface {
	PhotoStats(ctx context.Context, rels [][]string) ([]*admin.PhotoStat, error)
	PhotoFetch(ctx context.Context, rels [][]string, eachMax, totalMax uint64) ([]admin.PhotoResult, error)
}

func AuthorityScope(site *admin.RemoteSite) string {
	if site == nil || site.Conn == nil {
		return ""
	}
	return fmt.Sprintf("%s#%d", site.Conn.Fence.HostID, site.Conn.Fence.Generation)
}

func EmbedRemote(ctx context.Context, site *admin.RemoteSite, svg []byte) []byte {
	return embedRemote(ctx, site, site.Host, AuthorityScope(site), site.Workspace, svg)
}

func embedRemote(ctx context.Context, photos RemotePhotos, host, authority, workspace string, svg []byte) []byte {
	if !WantsEmbed(svg) {
		return svg
	}
	rels := ReferencedRels(svg)
	if len(rels) == 0 {
		return svg
	}
	metas := make([]*PhotoMeta, len(rels))
	stats, err := photos.PhotoStats(ctx, rels)
	if err != nil {
		slog.Warn("share svg: could not stat the photos on the remote host", "host", host, "error", err)
	} else {
		for i := 0; i < len(rels) && i < len(stats); i++ {
			if s := stats[i]; s != nil {
				metas[i] = &PhotoMeta{Ino: s.Ino, Len: s.Size, MtimeNS: s.MtimeNS}
			}
		}
	}
	scope := ScopeOf(authority, workspace)
	var need []int
	for i, m := range metas {
		if m != nil && m.Len <= PhotoSourceMax && !IsCached(scope, rels[i], *m) {
			need = append(need, i)
		}
	}
	data := make([]*PhotoData, len(rels))
	if len(need) > 0 {
		wanted := make([][]string, len(need))
		for k, i := range need {
			wanted[k] = rels[i]
		}
		fetched, err := photos.PhotoFetch(ctx, wanted, PhotoSourceMax, RemotePhotosTotalMax)
		if err != nil {
			slog.Warn("share svg: could not fetch the photos from the remote host", "host", host, "error", err)
			for _, i := range need {
				data[i] = &PhotoData{Err: "read_failed"}
			}
		} else {
			for k, i := range need {
				if k < len(fetched) {
					data[i] = &PhotoData{Data: fetched[k].Data, Err: fetched[k].Err}
				}
			}
		}
	}
	src := NewPrefetchedSource(authority, workspace, rels, metas, data)
	if out, ok := EmbedWith(svg, src); ok {
		return out
	}
	return svg
}
