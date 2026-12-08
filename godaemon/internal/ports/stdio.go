package ports

import "context"

type StdioSpec struct {
	Program string
	Args    []string
	Env     map[string]string
}

type StdioProcess interface {
	WriteLine(ctx context.Context, line []byte) error
	ReadLine(ctx context.Context) ([]byte, error)
	Close() error
}

type StdioSpawner interface {
	ModeMarker
	Spawn(ctx context.Context, spec StdioSpec) (StdioProcess, error)
}
