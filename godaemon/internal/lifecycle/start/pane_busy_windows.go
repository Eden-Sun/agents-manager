//go:build windows

package start

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"golang.org/x/sys/windows"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/memproc"
)

func logPaneWait(ctx context.Context, client HerdrClient, paneID string, refused uint32, since time.Time, ready bool) {
	if refused == 0 {
		return
	}
	attrs := []any{"pane", paneID, "refused", refused, "waited_ms", time.Since(since).Milliseconds(), "ready", ready}
	if !ready {
		attrs = append(attrs, "shell", describePaneShell(ctx, client, paneID))
	}
	slog.Warn("pane was not an available shell", attrs...)
}

func describePaneShell(ctx context.Context, client HerdrClient, paneID string) string {
	probe, ok := client.(museProbeClient)
	if !ok {
		return "unreadable: no process probe"
	}
	_, shell, err := probe.MusePaneState(ctx, paneID)
	if err != nil || shell.ShellPID == nil {
		return fmt.Sprintf("unreadable: %v", err)
	}
	dump, _, err := memproc.WindowsProbe{}.ShellTree(ctx, 0)
	if err != nil {
		return "unreadable: " + err.Error()
	}
	procs := memproc.ParsePs(dump)
	children := memproc.ChildIndex(procs)
	names := map[int32]string{}
	for _, p := range procs {
		names[p.PID] = p.Argv
	}
	root := int32(*shell.ShellPID)
	born := processBorn(root)
	var out []string
	seen := map[int32]bool{root: true}
	queue := []int32{root}
	for len(queue) > 0 {
		pid := queue[0]
		queue = queue[1:]
		for _, child := range children[pid] {
			if seen[child] {
				continue
			}
			seen[child] = true
			queue = append(queue, child)
			out = append(out, fmt.Sprintf("%s pid=%d parent=%d born_after_shell_ms=%d", names[child], child, pid, processBorn(child)-born))
		}
	}
	return fmt.Sprintf("%s pid=%d descendants=[%s]", names[root], root, strings.Join(out, "; "))
}

func inheritedPaneShell(ctx context.Context, client HerdrClient, paneID string) bool {
	probe, ok := client.(museProbeClient)
	if !ok {
		return false
	}
	_, shell, err := probe.MusePaneState(ctx, paneID)
	if err != nil || shell.ShellPID == nil {
		return false
	}
	dump, _, err := memproc.WindowsProbe{}.ShellTree(ctx, 0)
	if err != nil {
		return false
	}
	root := int32(*shell.ShellPID)
	var born []int64
	for _, child := range memproc.ChildIndex(memproc.ParsePs(dump))[root] {
		born = append(born, processBorn(child))
	}
	return onlyOlderChildren(processBorn(root), born)
}

func processBorn(pid int32) int64 {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return 0
	}
	defer windows.CloseHandle(h)
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &created, &exited, &kernel, &user); err != nil {
		return 0
	}
	return created.Nanoseconds() / int64(time.Millisecond)
}
