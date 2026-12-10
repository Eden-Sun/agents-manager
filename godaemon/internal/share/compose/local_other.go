//go:build !unix

package compose

type LocalSource struct {
	Folder string
}

func (l LocalSource) Scope() string { return l.Folder }

func (l LocalSource) Stat([]string) (PhotoMeta, string) { return PhotoMeta{}, "unsupported_on_windows" }

func (l LocalSource) Read([]string, uint64) ([]byte, string) { return nil, "unsupported_on_windows" }
