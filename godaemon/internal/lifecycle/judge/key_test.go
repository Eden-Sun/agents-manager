package judge

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type keyReaderFunc func(ctx context.Context, path string) (string, error)

func (f keyReaderFunc) ReadKey(ctx context.Context, path string) (string, error) { return f(ctx, path) }

func TestKeyReadyIsReadKeySucceedingForTheJudgeKeyFile(t *testing.T) {
	var asked string
	ok := keyReaderFunc(func(_ context.Context, p string) (string, error) { asked = p; return "sk", nil })
	if !KeyReady(context.Background(), ok, ports.DefaultJudgeKeyFile) || asked != ports.DefaultJudgeKeyFile {
		t.Fatal(asked)
	}
	for _, err := range []string{"key file unreadable: missing", "key file is readable by others; chmod 600 it", "key file is empty"} {
		bad := keyReaderFunc(func(context.Context, string) (string, error) { return "", errors.New(err) })
		if KeyReady(context.Background(), bad, ports.DefaultJudgeKeyFile) {
			t.Fatal(err)
		}
	}
	if KeyReady(context.Background(), nil, ports.DefaultJudgeKeyFile) {
		t.Fatal("no reader, no key")
	}
}
