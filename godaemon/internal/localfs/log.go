package localfs

import (
	"context"
	"errors"
	"os"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func AppendLog(files ports.LocalFS, path, line string) error {
	if files == nil || files.PortMode() == ports.ModeLive {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o666)
		if err != nil {
			return err
		}
		_, err = f.WriteString(line)
		return errors.Join(err, f.Close())
	}
	ctx := context.Background()
	f, err := files.OpenAppendPrivate(ctx, path)
	if err != nil {
		return err
	}
	return errors.Join(f.Append(ctx, []byte(line)), f.Close())
}
