package herdr

import (
	"net"
	"strings"
	"testing"
)

func TestPaneProcessInfoReadsArgvAndPid(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		if req.Method != "pane.process_info" || req.Params["pane_id"] != "p1" {
			replyErr(conn, req.ID, "invalid", "bad params")
			return
		}
		replyOK(conn, req.ID, map[string]any{"process_info": map[string]any{"foreground_processes": []map[string]any{
			{"argv": []string{"claude", "--model", "opus"}, "argv0": "claude", "pid": 42},
		}}})
	})
	procs, err := NewClient(sock).PaneProcessInfo("p1")
	if err != nil || len(procs) != 1 || procs[0].Argv[0] != "claude" || procs[0].Pid == nil || *procs[0].Pid != 42 || procs[0].Argv0 == nil {
		t.Fatalf("process_info %+v %v", procs, err)
	}
}

func TestPaneProcessInfoEmptyWhenNothingIsInForeground(t *testing.T) {
	for name, result := range map[string]map[string]any{
		"empty process_info": {"process_info": map[string]any{}},
		"no wrapper":         {},
		"empty list":         {"process_info": map[string]any{"foreground_processes": []any{}}},
	} {
		t.Run(name, func(t *testing.T) {
			sock := fakeServer(t, func(conn net.Conn, req fakeReq) { replyOK(conn, req.ID, result) })
			procs, err := NewClient(sock).PaneProcessInfo("p1")
			if err != nil || len(procs) != 0 {
				t.Fatalf("want empty, got %+v %v", procs, err)
			}
		})
	}
}

func TestPaneProcessInfoNullsAreErrors(t *testing.T) {
	cases := map[string]map[string]any{
		"null process_info":         {"process_info": nil},
		"null foreground_processes": {"process_info": map[string]any{"foreground_processes": nil}},
		"null argv":                 {"process_info": map[string]any{"foreground_processes": []map[string]any{{"argv": nil, "pid": 1}}}},
	}
	for name, result := range cases {
		t.Run(name, func(t *testing.T) {
			sock := fakeServer(t, func(conn net.Conn, req fakeReq) { replyOK(conn, req.ID, result) })
			if _, err := NewClient(sock).PaneProcessInfo("p1"); err == nil {
				t.Fatal("must fail")
			}
		})
	}
}

func TestPaneShellKeepsShellPIDAndAcceptsAbsentList(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		replyOK(conn, req.ID, map[string]any{"process_info": map[string]any{"shell_pid": 7}})
	})
	s, err := NewClient(sock).PaneShell("p1")
	if err != nil || s.ShellPID == nil || *s.ShellPID != 7 || s.ForegroundProcesses != nil {
		t.Fatalf("shell %+v %v", s, err)
	}
	bare := fakeServer(t, func(conn net.Conn, req fakeReq) {
		replyOK(conn, req.ID, map[string]any{"process_info": map[string]any{}})
	})
	s, err = NewClient(bare).PaneShell("p1")
	if err != nil || s.ShellPID != nil {
		t.Fatalf("bare shell %+v %v", s, err)
	}
}

func TestPaneShellNullForegroundProcessesIsError(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		replyOK(conn, req.ID, map[string]any{"process_info": map[string]any{"shell_pid": 7, "foreground_processes": nil}})
	})
	if _, err := NewClient(sock).PaneShell("p1"); err == nil || !strings.Contains(err.Error(), "foreground_processes") {
		t.Fatalf("null foreground_processes must fail naming the field, got %v", err)
	}
}

func TestPaneShellNullProcessInfoIsError(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		replyOK(conn, req.ID, map[string]any{"process_info": nil})
	})
	if _, err := NewClient(sock).PaneShell("p1"); err == nil {
		t.Fatal("null process_info must fail")
	}
}

func TestPaneMoveToNewTabSendsDestinationAndReturnsTabs(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		dest, _ := req.Params["destination"].(map[string]any)
		if req.Method != "pane.move" || req.Params["pane_id"] != "p1" || dest["type"] != "new_tab" || dest["label"] != "bot" || req.Params["focus"] != false {
			replyErr(conn, req.ID, "invalid", "bad params")
			return
		}
		replyOK(conn, req.ID, map[string]any{"move_result": map[string]any{
			"pane":            map[string]any{"pane_id": "p1", "workspace_id": "w1", "tab_id": "w1:t9"},
			"previous_tab_id": "w1:t1",
		}})
	})
	newTab, prev, err := NewClient(sock).PaneMoveToNewTab("p1", "bot")
	if err != nil || newTab != "w1:t9" || prev != "w1:t1" {
		t.Fatalf("move %q %q %v", newTab, prev, err)
	}
}

func TestPaneMoveNeedsPaneTabID(t *testing.T) {
	cases := map[string]map[string]any{
		"no pane":     {"move_result": map[string]any{"previous_tab_id": "w1:t1"}},
		"null tab_id": {"move_result": map[string]any{"pane": map[string]any{"tab_id": nil}}},
	}
	for name, result := range cases {
		t.Run(name, func(t *testing.T) {
			sock := fakeServer(t, func(conn net.Conn, req fakeReq) { replyOK(conn, req.ID, result) })
			_, _, err := NewClient(sock).PaneMoveToNewTab("p1", "bot")
			if err == nil || !strings.Contains(err.Error(), "pane.tab_id") {
				t.Fatalf("must fail naming pane.tab_id, got %v", err)
			}
		})
	}
}

func TestPaneSplitSendsTargetAndReturnsNewPane(t *testing.T) {
	sock := fakeServer(t, func(conn net.Conn, req fakeReq) {
		if req.Method != "pane.split" || req.Params["target_pane_id"] != "p1" || req.Params["direction"] != "right" || req.Params["cwd"] != "/tmp" || req.Params["focus"] != false {
			replyErr(conn, req.ID, "invalid", "bad params")
			return
		}
		replyOK(conn, req.ID, map[string]any{"pane": map[string]any{"pane_id": "p2", "workspace_id": "w1", "tab_id": "w1:t1"}})
	})
	p, err := NewClient(sock).PaneSplit("p1", "right", "/tmp", map[string]any{})
	if err != nil || p.PaneID != "p2" {
		t.Fatalf("split %+v %v", p, err)
	}
	bad := fakeServer(t, func(conn net.Conn, req fakeReq) { replyOK(conn, req.ID, map[string]any{}) })
	if _, err := NewClient(bad).PaneSplit("p1", "right", "/tmp", nil); err == nil || !strings.Contains(err.Error(), "pane") {
		t.Fatalf("missing pane must fail, got %v", err)
	}
}
