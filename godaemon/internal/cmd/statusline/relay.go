package statusline

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

const maxStatuslineOutput = 64 * 1024

type commandOutput struct {
	bytes     []byte
	truncated bool
}

type readResult struct {
	out commandOutput
	err error
}

func relayUserCommand(cmdText, input string, deadline time.Time, stdout, stderr io.Writer) (string, bool) {
	out, ok := runUserCommand(cmdText, input, deadline, stderr)
	if !ok {
		return "", false
	}
	_, _ = stdout.Write(out.bytes)
	if out.truncated {
		return "", false
	}
	text := strings.TrimSpace(stripANSI(lossyUTF8(out.bytes)))
	return text, text != ""
}

func runUserCommand(cmdText, input string, deadline time.Time, stderr io.Writer) (commandOutput, bool) {
	inR, inW, err := os.Pipe()
	if err != nil {
		fmt.Fprintf(stderr, "agents-managerd statusline: spawn user command: %v\n", err)
		return commandOutput{}, false
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		fmt.Fprintf(stderr, "agents-managerd statusline: spawn user command: %v\n", err)
		return commandOutput{}, false
	}
	cmd := exec.Command("/bin/sh", "-c", cmdText)
	cmd.Stdin = inR
	cmd.Stdout = outW
	configureGroup(cmd)
	err = cmd.Start()
	inR.Close()
	outW.Close()
	if err != nil {
		inW.Close()
		outR.Close()
		fmt.Fprintf(stderr, "agents-managerd statusline: spawn user command: %v\n", err)
		return commandOutput{}, false
	}

	go func() {
		_, _ = io.WriteString(inW, input)
		_ = inW.Close()
	}()

	outCh := make(chan readResult, 1)
	go func() {
		defer outR.Close()
		out, err := drainBounded(outR, maxStatuslineOutput)
		outCh <- readResult{out: out, err: err}
	}()

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	childDone := false
	waitC := (<-chan error)(waitCh)
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()

	stop := func() {
		if !childDone {
			killGroup(cmd)
			_ = cmd.Process.Kill()
			<-waitCh
		}
	}

	for {
		select {
		case <-waitC:
			childDone = true
			waitC = nil
			killGroup(cmd)
		case res := <-outCh:
			stop()
			if res.err != nil {
				return commandOutput{}, false
			}
			return res.out, true
		case <-timer.C:
			stop()
			return commandOutput{}, false
		}
	}
}

func drainBounded(r io.Reader, limit int) (commandOutput, error) {
	var out commandOutput
	chunk := make([]byte, 8192)
	for {
		n, err := r.Read(chunk)
		keep := min(limit-len(out.bytes), n)
		out.bytes = append(out.bytes, chunk[:keep]...)
		out.truncated = out.truncated || keep < n
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
	}
}

func stripANSI(s string) string {
	rs := []rune(s)
	var out strings.Builder
	for i := 0; i < len(rs); i++ {
		if rs[i] != 0x1b {
			out.WriteRune(rs[i])
			continue
		}
		if i+1 >= len(rs) {
			continue
		}
		switch rs[i+1] {
		case '[':
			j := i + 2
			for j < len(rs) {
				c := rs[j]
				j++
				if c >= 0x40 && c <= 0x7e {
					break
				}
			}
			i = j - 1
		case ']':
			j := i + 2
			for j < len(rs) {
				c := rs[j]
				j++
				if c == 0x07 {
					break
				}
				if c == 0x1b && j < len(rs) && rs[j] == '\\' {
					j++
					break
				}
			}
			i = j - 1
		default:
			i++
		}
	}
	return out.String()
}
