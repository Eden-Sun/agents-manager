//go:build unix

package outbox

import (
	"errors"
	"os"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/fsbound"
)

const ShareKeepMark = ".am-share-keep"

var errBotID = errors.New("outbox bot id is not a single alphanumeric token")

func OpenTrustedDir(dataDir, botID string) (*os.File, error) {
	if _, ok := DirFor(dataDir, botID); !ok {
		return nil, errBotID
	}
	owner, err := statUID(dataDir)
	if err != nil {
		return nil, err
	}
	return fsbound.OpenBoundDir(dataDir, []string{"outbox", botID}, &owner)
}

func TreeUsage(dir *os.File) (Usage, error) {
	var u Usage
	seen := 0
	err := walkUsage(dir, 0, &u, &seen)
	return u, err
}

func walkUsage(dir *os.File, depth int, u *Usage, seen *int) error {
	var subs []string
	if _, err := fsbound.ReadDirBound(dir, func(e fsbound.BoundEntry) bool {
		*seen++
		if *seen > walkMaxEntries {
			u.Truncated = true
			return false
		}
		if e.IsFile {
			if depth == 0 && e.Name == ShareKeepMark {
				return true
			}
			u.Bytes = addSaturating(u.Bytes, uint64(e.Size))
			u.Files++
		} else if e.IsDir {
			subs = append(subs, e.Name)
		}
		return true
	}); err != nil {
		return err
	}
	if len(subs) == 0 || u.Truncated {
		return nil
	}
	if depth >= walkMaxDepth {
		u.Truncated = true
		return nil
	}
	for _, name := range subs {
		if u.Truncated {
			break
		}
		child, err := fsbound.OpenDirEntry(dir, name)
		if err != nil {
			continue
		}
		err = walkUsage(child, depth+1, u, seen)
		child.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func addSaturating(a, b uint64) uint64 {
	if a+b < a {
		return ^uint64(0)
	}
	return a + b
}

func ShareUsage(dataDir, botID string) map[string]any {
	var u Usage
	if dir, err := OpenTrustedDir(dataDir, botID); err == nil {
		if got, err := TreeUsage(dir); err == nil {
			u = got
		}
		dir.Close()
	}
	return shareUsageJSON(u)
}
