package admin

import (
	"log/slog"
	"strconv"
)

func lenLabel(kind string, parts ...int) string {
	s := kind + "{"
	for i, n := range parts {
		if i > 0 {
			s += " "
		}
		s += strconv.Itoa(n)
	}
	return s + "}"
}

func (f RFSFrame) String() string       { return lenLabel("RFSFrame", len(f.Tag), len(f.Data)) }
func (f RFSFrame) GoString() string     { return f.String() }
func (f RFSFrame) LogValue() slog.Value { return slog.StringValue(f.String()) }

func (f PrivateFile) String() string       { return lenLabel("PrivateFile", len(f.Name), len(f.Data)) }
func (f PrivateFile) GoString() string     { return f.String() }
func (f PrivateFile) LogValue() slog.Value { return slog.StringValue(f.String()) }

func (r ReadWithStat) String() string       { return lenLabel("ReadWithStat", len(r.Name), len(r.Data)) }
func (r ReadWithStat) GoString() string     { return r.String() }
func (r ReadWithStat) LogValue() slog.Value { return slog.StringValue(r.String()) }

func (r PhotoResult) String() string       { return lenLabel("PhotoResult", len(r.Data), len(r.Err)) }
func (r PhotoResult) GoString() string     { return r.String() }
func (r PhotoResult) LogValue() slog.Value { return slog.StringValue(r.String()) }

func (f RemoteFile) String() string       { return lenLabel("RemoteFile", int(f.Len), len(f.Head)) }
func (f RemoteFile) GoString() string     { return f.String() }
func (f RemoteFile) LogValue() slog.Value { return slog.StringValue(f.String()) }
