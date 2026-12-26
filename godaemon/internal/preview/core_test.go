package preview

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func dirs(cwd string, files []string, subs map[string][]string) ([]string, []string) {
	fs := map[string]bool{}
	for _, f := range files {
		fs[f] = true
	}
	return DetectDirs(cwd, func(p string) bool { return fs[p] }, func(d string) []string { return subs[d] }, func(string) bool { return false })
}

func TestDetectListsRootThenWebThenTheRestByDepthAndPath(t *testing.T) {
	subs := map[string][]string{"/p": {"/p/packages", "/p/web", "/p/apps"}, "/p/apps": {"/p/apps/b", "/p/apps/a", "/p/apps/none"}, "/p/packages": {"/p/packages/x"}}
	got, _ := dirs("/p", []string{"/p/vite.config.ts", "/p/web/vite.config.mts", "/p/apps/b/vite.config.js", "/p/apps/a/vite.config.mjs", "/p/packages/x/vite.config.ts"}, subs)
	if !reflect.DeepEqual(got, []string{"/p"}) {
		t.Fatal(got)
	}
	got, _ = dirs("/p", []string{"/p/web/vite.config.mts", "/p/apps/b/vite.config.js", "/p/apps/a/vite.config.mjs", "/p/packages/x/vite.config.ts"}, subs)
	if want := []string{"/p/web", "/p/apps/a", "/p/apps/b", "/p/packages/x"}; !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
}

func TestDetectFindsAViteThreeLevelsDownButNotFour(t *testing.T) {
	got, _ := dirs("/wt", []string{"/wt/webui/apps/web/vite.config.ts"}, map[string][]string{"/wt": {"/wt/webui"}, "/wt/webui": {"/wt/webui/apps"}, "/wt/webui/apps": {"/wt/webui/apps/web"}})
	if !reflect.DeepEqual(got, []string{"/wt/webui/apps/web"}) {
		t.Fatal(got)
	}
	deep, tried := dirs("/wt", []string{"/wt/a/b/c/web/vite.config.ts"}, map[string][]string{"/wt": {"/wt/a"}, "/wt/a": {"/wt/a/b"}, "/wt/a/b": {"/wt/a/b/c"}, "/wt/a/b/c": {"/wt/a/b/c/web"}})
	if deep != nil || tried == nil {
		t.Fatal("第四層不找", deep)
	}
}

func TestDetectSkipsDependencyBuildHiddenAndWorktreeDirs(t *testing.T) {
	got, _ := dirs("/p", []string{
		"/p/node_modules/x/vite.config.ts", "/p/.git/hooks/vite.config.ts", "/p/.claude/worktrees/w/vite.config.ts",
		"/p/target/vite.config.ts", "/p/dist/vite.config.ts", "/p/worktrees/w/vite.config.ts", "/p/app/vite.config.ts",
	}, map[string][]string{
		"/p":              {"/p/node_modules", "/p/.git", "/p/.claude", "/p/target", "/p/dist", "/p/worktrees", "/p/app"},
		"/p/node_modules": {"/p/node_modules/x"}, "/p/.git": {"/p/.git/hooks"}, "/p/worktrees": {"/p/worktrees/w"},
	})
	if !reflect.DeepEqual(got, []string{"/p/app"}) {
		t.Fatal(got)
	}
}

func TestDetectCapsCandidatesAndDirectoriesVisited(t *testing.T) {
	var names, files []string
	for i := 0; i < 30; i++ {
		n := fmt.Sprintf("/p/app%02d", i)
		names = append(names, n)
		files = append(files, n+"/vite.config.ts")
	}
	got, _ := dirs("/p", files, map[string][]string{"/p": names})
	if len(got) != MaxCandidates || got[0] != "/p/app00" {
		t.Fatal(got)
	}
	var wide []string
	for i := 0; i < SearchMaxDirs+500; i++ {
		wide = append(wide, fmt.Sprintf("/p/d%05d", i))
	}
	if got, _ := dirs("/p", []string{wide[len(wide)-1] + "/vite.config.ts"}, map[string][]string{"/p": wide}); got != nil {
		t.Fatal("超過上限的那些沒被走到")
	}
}

func TestDetectReportsWhatItTried(t *testing.T) {
	_, tried := dirs("/p", nil, nil)
	if len(tried) != 9 || tried[0] != "/p/vite.config.ts" || tried[7] != "/p/web/vite.config.mjs" || !strings.HasPrefix(tried[8], "/p/**/vite.config.*") {
		t.Fatal(tried)
	}
}

func TestDevServersAreRecognisedByCommandLine(t *testing.T) {
	for _, c := range [][2]string{
		{"node /x/node_modules/.bin/vite --port 5173", "vite"}, {"bun x vite --host 0.0.0.0", "vite"},
		{"node /x/node_modules/vite/bin/vite.js", "vite"}, {"next-server (v16.3.5)", "next"},
		{"node /x/node_modules/.bin/next dev -p 3200", "next"}, {"node /x/node_modules/.bin/webpack serve", "webpack"},
		{"node /x/webpack-dev-server --hot", "webpack"}, {"node /x/.bin/astro dev", "astro"},
		{"node /x/.bin/remix-serve build", "remix"}, {"node /x/.bin/storybook dev -p 6006", "storybook"},
		{"node /x/.bin/nuxi dev", "nuxt"}, {"node /x/.bin/rsbuild dev", "rsbuild"},
		{"node /x/.bin/parcel src/index.html", "parcel"}, {"node /x/.bin/ng serve", "angular"},
		{"node /x/.bin/react-scripts start", "react-scripts"}, {"bun --hot server.ts", "bun"},
	} {
		if k, ok := DevKind(c[0]); !ok || k != c[1] {
			t.Errorf("%s → %q", c[0], k)
		}
	}
	for _, c := range []string{"node /x/.bin/vitest run", "vim vite.config.ts", "/usr/bin/vitepress dev", "node /x/.bin/next build", "bun run build", "/usr/sbin/sshd -D", "ng build"} {
		if _, ok := DevKind(c); ok {
			t.Errorf("%s", c)
		}
	}
}

func TestAListenerCountsByCommandOrByLivingUnderAProject(t *testing.T) {
	roots := []string{"/home/wt"}
	check := func(cmd, cwd, want string) {
		t.Helper()
		k, ok := ClassifyListener(cmd, cwd, roots)
		if (want == "") == ok || k != want {
			t.Errorf("%s @ %s → %q %v", cmd, cwd, k, ok)
		}
	}
	check("next-server (v16)", "/elsewhere", "next")
	check("node server.js", "/home/wt/litware-ops", "unknown")
	check("node server.js", "/home/wt", "unknown")
	check("node server.js", "/home/wt-other/x", "")
	check("node server.js", "/elsewhere", "")
	for _, c := range []string{"/x/target/release/agents-managerd serve", "/x/target/release/agents-managerd-go serve", "/x/agents-managerd-go --live", "ssh -N host", "/usr/local/bin/postgres -D data", "herdr server"} {
		check(c, "/home/wt/agents-manager", "")
	}
}

func TestJoinServersFiltersAndLabelsListeners(t *testing.T) {
	ports := map[int32][]uint16{1: {3200}, 2: {7788}, 3: {22}, 4: {9999}, 5: {5173, 5174}, 6: {7789}, 7: {3000}}
	cwds := map[int32]string{1: "/home/wt/litware-ops", 2: "/home/wt/agents-manager", 3: "/home/wt", 4: "/unrelated", 5: "/unrelated/web", 6: "/home/wt/agents-manager", 7: "/home/wt/app"}
	cmds := map[int32]string{1: "next-server (v16.3.5)", 2: "/x/agents-managerd serve", 3: "sshd: me", 4: "node other.js", 5: "node /x/.bin/vite", 6: "/x/target/release/agents-managerd-go serve", 7: "node server.js"}
	got := JoinServers(ports, cwds, cmds, []string{"/home/wt"}, 999)
	var brief []string
	for _, p := range got {
		brief = append(brief, fmt.Sprintf("%d:%s", p.Port, p.Kind))
	}
	if !reflect.DeepEqual(brief, []string{"3000:unknown", "3200:next", "5173:vite", "5174:vite"}) {
		t.Fatal(brief)
	}
	for _, p := range JoinServers(ports, cwds, cmds, []string{"/home/wt"}, 1) {
		if p.Port == 3200 {
			t.Fatal("own pid listed")
		}
	}
}

func sp(s string) *string { return &s }

func TestPackageJSONDevScriptAndTheCommandThatFollows(t *testing.T) {
	if v, ok := ParseDevScript(`{"scripts":{"dev":"next dev -p 3200","build":"x"}}`); !ok || v != "next dev -p 3200" {
		t.Fatal(v)
	}
	for _, raw := range []string{`{"scripts":{"build":"x"}}`, `{"scripts":{"dev":"  "}}`, "not json"} {
		if _, ok := ParseDevScript(raw); ok {
			t.Fatal(raw)
		}
	}
	cases := []struct {
		dev  *string
		kind string
		lan  bool
		port uint16
		want string
	}{
		{sp("next dev"), "next", false, 5180, "bun run dev -- -H 127.0.0.1"},
		{sp("vite"), "vite", false, 5180, "bun run dev -- --host 127.0.0.1"},
		{sp("node server.js"), "unknown", false, 5180, "bun run dev"},
		{sp("next dev"), "next", true, 5180, "bun run dev"},
		{nil, "vite", false, 5181, "bunx vite --host 127.0.0.1 --port 5181 --strictPort"},
	}
	for _, c := range cases {
		if got := RunCommand(c.dev, c.kind, c.lan, c.port); got != c.want {
			t.Errorf("%q", got)
		}
	}
}

func TestClassifyAttachesOnlyToTheBotsOwnCheckout(t *testing.T) {
	procs := []ViteProc{{1, 5173, "/main/web", "vite"}, {2, 5241, "/mine/web/", "vite"}, {3, 3001, "/other/apps/web", "vite"}}
	hit, others := Classify(procs, []string{"/mine", "/mine/web"})
	if hit == nil || hit.Port != 5241 || len(others) != 2 || others[0].Port != 5173 || others[1].Port != 3001 {
		t.Fatal(hit, others)
	}
	none, all := Classify(procs, []string{"/mine/apps/x"})
	if none != nil || len(all) != 3 {
		t.Fatal(none, all)
	}
}

func set(v ...uint16) map[uint16]bool {
	m := map[uint16]bool{}
	for _, p := range v {
		m[p] = true
	}
	return m
}

func TestPickPortStartsAt5180AndSkipsTakenAndListening(t *testing.T) {
	if p, ok := PickPort(set(), set()); !ok || p != 5180 {
		t.Fatal(p)
	}
	if p, _ := PickPort(set(5180), set(5181)); p != 5182 {
		t.Fatal(p)
	}
	all := set()
	for p := PortStart; p < PortStart+PortSpan; p++ {
		all[p] = true
	}
	if _, ok := PickPort(all, set()); ok {
		t.Fatal("full")
	}
}

func TestCommandBindsByAllowLAN(t *testing.T) {
	if Command(true, 5181) != "bunx vite --host 0.0.0.0 --port 5181 --strictPort" || Command(false, 5180) != "bunx vite --host 127.0.0.1 --port 5180 --strictPort" {
		t.Fatal()
	}
}

func TestTransitions(t *testing.T) {
	o := func(alive *bool, listening bool) Observed { return Observed{PaneAlive: alive, Listening: listening} }
	yes, no := boolPtr(true), boolPtr(false)
	eq := func(got, want Next) {
		t.Helper()
		if got != want {
			t.Errorf("%+v != %+v", got, want)
		}
	}
	failed := func(got Next) {
		t.Helper()
		if !got.Move || got.To != StatusFailed || got.Why == "" {
			t.Errorf("%+v", got)
		}
	}
	eq(NextStatus(StatusStarting, false, o(yes, true), 3), to(StatusRunning, ""))
	eq(NextStatus(StatusStarting, false, o(yes, false), 3), stay())
	eq(NextStatus(StatusStarting, false, o(nil, false), 3), stay())
	failed(NextStatus(StatusStarting, false, o(yes, false), 60))
	failed(NextStatus(StatusStarting, false, o(no, false), 1))
	eq(NextStatus(StatusStarting, false, o(no, true), 1), to(StatusRunning, ""))
	eq(NextStatus(StatusRunning, false, o(yes, true), 999), stay())
	eq(NextStatus(StatusRunning, false, o(no, true), 1), to(StatusOff, ""))
	failed(NextStatus(StatusRunning, false, o(yes, false), 1))
	eq(NextStatus(StatusRunning, false, o(nil, true), 1), stay())
	eq(NextStatus(StatusOff, false, o(yes, true), 1), stay())
	eq(NextStatus(StatusFailed, false, o(yes, true), 1), stay())
	eq(NextStatus(StatusRunning, true, o(nil, false), 1), to(StatusOff, ""))
	eq(NextStatus(StatusRunning, true, o(nil, true), 1), stay())
}

func rk(common, origin string) RepoKey {
	return RepoKey{Common: common, Origin: origin, HasOrigin: origin != ""}
}

func TestSameRepoByCommonDirOrByOrigin(t *testing.T) {
	if !SameRepo(rk("/a/.git", ""), rk("/a/.git", "")) || !SameRepo(rk("/a/.git", "git@h:x/y.git"), rk("/b/.git", "git@h:x/y.git")) {
		t.Fatal()
	}
	if SameRepo(rk("/a/.git", "git@h:x/y.git"), rk("/b/.git", "git@h:x/z.git")) || SameRepo(rk("/a/.git", ""), rk("/b/.git", "git@h:x/y.git")) || SameRepo(rk("/a/.git", ""), rk("/b/.git", "")) {
		t.Fatal()
	}
}

func TestRelationAndRepoName(t *testing.T) {
	p := func(d string) ViteProc { return ViteProc{1, 1, d, "vite"} }
	cands := []string{"/am/web"}
	mine := rk("/am/.git", "")
	other := rk("/am/.git", "")
	h := rk("/h/.git", "")
	if RelationOf(p("/am/web/"), cands, nil, nil) != RelationSameDir || RelationOf(p("/am-main/web"), cands, &mine, &other) != RelationSameRepo ||
		RelationOf(p("/h/web"), cands, &mine, &h) != RelationOther || RelationOf(p("/am-main/web"), cands, &mine, nil) != RelationOther ||
		RelationOf(p("/am-main/web"), cands, nil, &mine) != RelationOther {
		t.Fatal()
	}
	if !(RelationSameDir < RelationSameRepo && RelationSameRepo < RelationOther) {
		t.Fatal()
	}
	a, b := rk("/x/sample-agents/.git", ""), rk("/x/bare.git", "")
	if RepoName(&a, "/x/sample-agents/wt/web") != "sample-agents" || RepoName(&b, "/d") != "bare.git" || RepoName(nil, "/x/not-git/web/") != "web" {
		t.Fatal()
	}
}

func TestRepoKeyParsingResolvesARelativeCommonDirAndTreatsNothingAsUnknown(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	k, ok := ParseRepoKey(dir, ".git\n", "https://h/x/y.git\n")
	real, _ := filepath.EvalSymlinks(filepath.Join(dir, ".git"))
	if !ok || k.Common != real || !k.HasOrigin || k.Origin != "https://h/x/y.git" {
		t.Fatal(k)
	}
	if k, _ := ParseRepoKey(dir, ".git", ""); k.HasOrigin {
		t.Fatal(k)
	}
	if _, ok := ParseRepoKey(dir, "  \n", "x"); ok {
		t.Fatal("空輸出＝判不出來")
	}
}

func TestDetectCountsADevScriptAndStillLooksInsideAMonorepoRoot(t *testing.T) {
	files := map[string]bool{"/p/apps/web/vite.config.ts": true}
	devs := map[string]bool{"/p": true, "/p/apps/site": true}
	subs := map[string][]string{"/p": {"/p/apps"}, "/p/apps": {"/p/apps/web", "/p/apps/site"}}
	got, _ := DetectDirs("/p", func(f string) bool { return files[f] }, func(d string) []string { return subs[d] }, func(d string) bool { return devs[d] })
	if !reflect.DeepEqual(got, []string{"/p", "/p/apps/site", "/p/apps/web"}) {
		t.Fatal("根目錄的 dev script（turbo）不擋住裡面真正的 app", got)
	}
}

func TestPathComparisonIsComponentWiseLikeRustPathBuf(t *testing.T) {
	if comparePath("/p/a/b", "/p/a-b") >= 0 || !pathEq("/p/", "/p") || !pathEq("/p//web", "/p/web") {
		t.Fatal()
	}
	if joinPath("/p/", "web") != "/p/web" || joinPath("/p", "/abs") != "/abs" {
		t.Fatal()
	}
}
