package judge

import "context"

type KeyReader interface {
	ReadKey(ctx context.Context, path string) (string, error)
}

func KeyReady(ctx context.Context, keys KeyReader, keyFile string) bool {
	if keys == nil {
		return false
	}
	_, err := keys.ReadKey(ctx, keyFile)
	return err == nil
}
