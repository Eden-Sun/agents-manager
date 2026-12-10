//go:build !unix

package outbox

func ShareFileReadWithLimit(dataDir, botID, requested string, maxBytes uint64) (ShareFileRead, error) {
	return ShareFileRead{}, ErrShareUnavailable
}
