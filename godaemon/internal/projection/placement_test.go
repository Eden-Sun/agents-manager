package projection

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
)

type located struct{ id, host, sub string }

type placement struct{ *env }

func newPlacement(t *testing.T, before ...located) *placement {
	t.Helper()
	p := &placement{newEnv(t)}
	if err := p.projectText(p.textOf(before)); err != nil {
		t.Fatal(err)
	}
	if got, want := p.live(), p.expected(before); got != want {
		t.Fatalf("seed: got %s want %s", got, want)
	}
	return p
}

func (p *placement) sub(name string) string {
	d := filepath.Join(p.dir, name)
	if err := os.MkdirAll(d, 0o755); err != nil {
		p.t.Fatal(err)
	}
	return d
}

func (p *placement) textOf(projects []located) string {
	text := bareServer
	for _, l := range projects {
		text += fmt.Sprintf("\n# 手寫備註 %s\n[[projects]]\nid = '%s'\nlabel = 'label-%s'  # 行尾備註\nfuture_key = 'keep-%s'\nhost = '%s'\npath = '%s'\n", l.id, l.id, l.id, l.id, l.host, p.sub(l.sub))
	}
	return text
}

func (p *placement) expected(projects []located) string {
	parts := make([]string, len(projects))
	for i, l := range projects {
		parts[i] = l.id + "|" + l.host + "|" + p.sub(l.sub)
	}
	return strings.Join(parts, ",")
}

func (p *placement) live() string {
	var parts []string
	for _, r := range p.liveProjects() {
		parts = append(parts, r.ID+"|"+r.Host+"|"+r.Path)
	}
	return strings.Join(parts, ",")
}

func (p *placement) all() string {
	return flat(p.rows("SELECT id, host, path, deleted_at FROM projects ORDER BY id"))
}

func (p *placement) move(after []located, startup bool) error {
	if startup {
		return p.projectText(p.textOf(after))
	}
	next, err := config.Parse([]byte(p.textOf(after)))
	if err != nil {
		p.t.Fatal(err)
	}
	return p.svc(p.load()).UpdateAndProject(bg, func(c *config.Config) error {
		c.Projects = next.Projects
		return nil
	})
}

func (p *placement) failProjectUpdates() {
	p.ddl("CREATE TRIGGER db_fails BEFORE UPDATE OF position ON projects BEGIN SELECT RAISE(ABORT, 'injected'); END")
}

func (p *placement) insertDeletedBot(id, project string) {
	p.exec("INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES (?, ?, ?, 'claude', ?, 't')", id, project, id, id)
	p.exec("UPDATE bots SET deleted_at = '2026-01-01T00:00:00.000Z' WHERE id = ?", id)
}

func (p *placement) identity(project string) [][]string {
	return p.rows("SELECT b.id, b.hook_token, c.id FROM bots b JOIN conversations c ON c.bot_id = b.id WHERE b.project_id = ? AND b.deleted_at IS NULL", project)
}

const botBack = "\n[[projects.bots]]\nid = 'back'\nname = 'back'\nkind = 'claude'\n"

type withBots struct {
	project located
	bots    []string
}

func (p *placement) withBots(projects ...withBots) string {
	text := bareServer
	for _, w := range projects {
		text += strings.TrimPrefix(p.textOf([]located{w.project}), bareServer)
		for _, b := range w.bots {
			text += strings.ReplaceAll(botBack, "back", b)
		}
	}
	return text
}

func TestProjectsCanTradePlacesAtStartupAndAtRuntime(t *testing.T) {
	cases := []struct {
		what          string
		before, after []located
	}{
		{"互換", []located{{"p1", "local", "a"}, {"p2", "local", "b"}}, []located{{"p1", "local", "b"}, {"p2", "local", "a"}}},
		{"在前的接手在後的", []located{{"p1", "local", "a"}, {"p2", "local", "b"}}, []located{{"p1", "local", "b"}, {"p2", "local", "c"}}},
		{"在後的接手在前的", []located{{"p1", "local", "a"}, {"p2", "local", "b"}}, []located{{"p1", "local", "c"}, {"p2", "local", "a"}}},
		{"同路徑換 id", []located{{"p1", "local", "a"}, {"p2", "local", "b"}}, []located{{"p1", "local", "a"}, {"p3", "local", "b"}}},
		{"三個輪換", []located{{"p1", "local", "a"}, {"p2", "local", "b"}, {"p3", "local", "c"}}, []located{{"p1", "local", "b"}, {"p2", "local", "c"}, {"p3", "local", "a"}}},
		{"只換 host", []located{{"p1", "h1", "a"}, {"p2", "h2", "a"}}, []located{{"p1", "h2", "a"}, {"p2", "h1", "a"}}},
		{"host 與路徑一起輪換", []located{{"p1", "local", "a"}, {"p2", "h1", "b"}, {"p3", "h2", "a"}}, []located{{"p1", "h1", "b"}, {"p2", "h2", "a"}, {"p3", "local", "a"}}},
		{"接手被移除專案的位置並換 host", []located{{"p1", "h1", "a"}, {"p2", "h2", "b"}}, []located{{"p1", "h2", "b"}}},
	}
	for _, c := range cases {
		for _, startup := range []bool{true, false} {
			p := newPlacement(t, c.before...)
			if err := p.move(c.after, startup); err != nil {
				t.Fatalf("%s（startup=%v）：%v", c.what, startup, err)
			}
			if got, want := p.live(), p.expected(c.after); got != want {
				t.Fatalf("%s（startup=%v）：got %s want %s", c.what, startup, got, want)
			}
			for _, row := range p.rows("SELECT id, host, path FROM projects WHERE deleted_at IS NOT NULL") {
				for _, old := range c.before {
					if old.id == row[0] && (row[1] != old.host || row[2] != p.sub(old.sub)) {
						t.Fatalf("%s：軟刪的專案保留原本的位置：%v", c.what, row)
					}
				}
			}
			if !startup {
				for _, keep := range []string{"# 手寫備註 p1", "label = 'label-p1'  # 行尾備註", "future_key = 'keep-p1'"} {
					if !strings.Contains(p.text(), keep) {
						t.Fatalf("%s：%q 不見了：\n%s", c.what, keep, p.text())
					}
				}
			}
		}
	}
}

func TestBotsCanTradeNamesWithinAProject(t *testing.T) {
	type named struct{ id, name string }
	text := func(bots []named) string {
		out := "[server]\nlisten = '127.0.0.1:7788'\n[[projects]]\nid = 'p1'\npath = '/tmp'\nlabel = 'demo'\nhost = 'remote'\n"
		for _, b := range bots {
			out += fmt.Sprintf("[[projects.bots]]\nid = '%s'\nname = '%s'\nkind = 'claude'\n", b.id, b.name)
		}
		return out
	}
	cases := []struct {
		what          string
		before, after []named
	}{
		{"互換", []named{{"b1", "x"}, {"b2", "y"}}, []named{{"b1", "y"}, {"b2", "x"}}},
		{"三個輪換", []named{{"b1", "x"}, {"b2", "y"}, {"b3", "z"}}, []named{{"b1", "y"}, {"b2", "z"}, {"b3", "x"}}},
		{"改名並讓出", []named{{"b1", "x"}, {"b2", "y"}}, []named{{"b1", "z"}, {"b2", "x"}}},
	}
	for _, c := range cases {
		for _, startup := range []bool{true, false} {
			e := newEnv(t)
			if err := e.projectText(text(c.before)); err != nil {
				t.Fatal(err)
			}
			var err error
			if startup {
				err = e.projectText(text(c.after))
			} else {
				next, perr := config.Parse([]byte(text(c.after)))
				if perr != nil {
					t.Fatal(perr)
				}
				err = e.svc(e.load()).UpdateAndProject(bg, func(cfg *config.Config) error { cfg.Projects = next.Projects; return nil })
			}
			if err != nil {
				t.Fatalf("%s（startup=%v）：%v", c.what, startup, err)
			}
			var want []string
			for _, b := range c.after {
				want = append(want, b.id+"|"+b.name)
			}
			if got := flat(e.rows("SELECT id, name FROM bots WHERE deleted_at IS NULL ORDER BY id")); got != strings.Join(want, ",") {
				t.Fatalf("%s（startup=%v）：%s", c.what, startup, got)
			}
			if got := flat(e.rows("SELECT COUNT(*) FROM bots WHERE name LIKE 'vacated:%'")); got != "0" {
				t.Fatalf("%s：暫名不落地", c.what)
			}
		}
	}
}

func TestARealDuplicateNamesBothProjectsAndChangesNothing(t *testing.T) {
	before := []located{{"p1", "local", "a"}, {"p2", "local", "b"}, {"p3", "local", "c"}}
	after := []located{{"p1", "local", "d"}, {"p2", "local", "d"}}
	for _, startup := range []bool{true, false} {
		p := newPlacement(t, before...)
		rows, written := p.all(), p.text()
		err := p.move(after, startup)
		wantErr(t, err, "label-p1", "p1", "label-p2", "p2", p.sub("d"), "config.toml 未變更")
		if p.all() != rows {
			t.Fatalf("startup=%v: rows moved", startup)
		}
		if startup && p.text() != p.textOf(after) {
			t.Fatal("開機拒絕時手編檔不變")
		}
		if !startup && p.text() != written {
			t.Fatal("判重在第一次落盤之前：逐位元組不變")
		}
		if lc := Err(err); lc.HTTPStatus() != 400 || lc.Body["error"] != "config_invalid" || lc.Body["config_written"] != false {
			t.Fatalf("%+v", lc.Body)
		}
	}
}

func TestAFailureAfterVacatingRollsEverythingBack(t *testing.T) {
	p := newPlacement(t, located{"p1", "h1", "a"}, located{"p2", "h2", "b"}, located{"p3", "h1", "c"})
	rows := p.all()
	p.ddl(`CREATE TRIGGER last_write_fails BEFORE UPDATE OF deleted_at ON projects
             WHEN NEW.id='p3' AND EXISTS (SELECT 1 FROM projects WHERE id='p1' AND host='h2')
             BEGIN SELECT RAISE(ABORT, 'injected after vacating'); END`)
	wantErr(t, p.move([]located{{"p1", "h2", "b"}, {"p2", "h1", "a"}}, true), "injected after vacating")
	if p.all() != rows {
		t.Fatalf("rows moved: %s", p.all())
	}
}

func TestTheTemporaryPathIsInvisibleToTriggersAndHostMovesAreRecordedOnce(t *testing.T) {
	p := newPlacement(t, located{"p1", "h1", "a"}, located{"p2", "h2", "a"})
	if triggers := p.rows("SELECT sql FROM sqlite_master WHERE type='trigger' AND tbl_name='projects'"); len(triggers) != 0 {
		t.Fatalf("projects 上沒有 trigger，就不會有東西看到讓出路徑的暫時值：%v", triggers)
	}
	p.insertDeletedBot("gone1", "p1")
	p.insertDeletedBot("gone2", "p2")
	if err := p.move([]located{{"p1", "h2", "a"}, {"p2", "h1", "a"}}, true); err != nil {
		t.Fatal(err)
	}
	if got := flat(p.rows("SELECT bot_id, host FROM remote_bot_dir_purges ORDER BY bot_id")); got != "gone1|h1,gone2|h2" {
		t.Fatal(got)
	}
}

func TestADatabaseFailureRestoresTheOriginalText(t *testing.T) {
	three := []located{{"p1", "local", "a"}, {"p2", "local", "b"}, {"p3", "local", "c"}}
	p := newPlacement(t, three...)
	if err := p.projectText(p.textOf(three) + botBack); err != nil {
		t.Fatal(err)
	}
	text, rows := p.text(), p.all()
	p.failProjectUpdates()
	wantErr(t, p.move([]located{{"p1", "local", "a"}, {"p2", "local", "d"}}, false), "injected")
	if p.text() != text {
		t.Fatal("一般更新")
	}
	held := map[string]bool{"back": true}
	for _, target := range []DeleteTarget{DeleteBot("back"), DeleteProject("p3", held)} {
		store := p.load()
		_, err := p.svc(store).DeleteFromConfig(bg, target)
		wantErr(t, err, "injected")
		if p.text() != text {
			t.Fatal("明確刪除")
		}
		if !sameConfig(mustGet(t, store), mustGet(t, p.load())) {
			t.Fatal("記憶體那份也要退回")
		}
		if p.all() != rows || len(p.liveBots()) != 1 {
			t.Fatal("rows moved")
		}
	}
	p.ddl("DROP TRIGGER db_fails")
	if _, err := p.svc(p.load()).DeleteFromConfig(bg, DeleteProject("p3", held)); err != nil {
		t.Fatalf("修好之後刪得掉：%v", err)
	}
}

func TestDeletingIsRefusedBeforeWritingWhenOtherProjectsCollide(t *testing.T) {
	p := newPlacement(t, located{"p1", "local", "a"}, located{"p2", "local", "b"}, located{"p3", "local", "c"})
	p.write(p.textOf([]located{{"p1", "local", "a"}, {"p2", "local", "a"}, {"p3", "local", "c"}}))
	file, rows := p.text(), p.all()
	_, err := p.svc(p.load()).DeleteFromConfig(bg, DeleteProject("p3", nil))
	wantErr(t, err, "label-p1", "label-p2")
	if p.text() != file || p.all() != rows {
		t.Fatal("nothing may move")
	}
	if _, err := p.svc(p.load()).DeleteFromConfig(bg, DeleteProject("p2", nil)); err != nil {
		t.Fatalf("刪掉重複的那個：%v", err)
	}
}

func TestAFailedDeleteKeepsAConcurrentEdit(t *testing.T) {
	p := newPlacement(t, located{"p1", "local", "a"}, located{"p2", "local", "b"}, located{"p3", "local", "c"})
	p.failProjectUpdates()
	hooked := &hookedStore{Store: p.load(), afterChange: func() {
		p.write(strings.Replace(p.text(), "label-p1", "renamed-p1", 1))
	}}
	_, err := p.svc(hooked).DeleteFromConfig(bg, DeleteProject("p3", nil))
	wantErr(t, err, "injected")
	var labels []string
	for _, proj := range mustGet(t, p.load()).Projects {
		labels = append(labels, proj.Label)
	}
	if strings.Join(labels, ",") != "renamed-p1,label-p2,label-p3" {
		t.Fatalf("labels=%v\n%s", labels, p.text())
	}
	for _, kept := range []string{"手寫備註 p1", "# 手寫備註 p3", "label = 'label-p3'  # 行尾備註", "future_key = 'keep-p3'"} {
		if !strings.Contains(p.text(), kept) {
			t.Fatalf("%s 不見了：%s", kept, p.text())
		}
	}
}

func TestFreeingLocationsDoesNotChangeCleanupRecords(t *testing.T) {
	p1, p2 := located{"p1", "h2", "a"}, located{"p2", "h3", "b"}
	cases := []struct {
		what, start string
		after       []withBots
		want        string
	}{
		{"搬主機", "h1", []withBots{{p1, []string{"live"}}, {p2, nil}}, "marks=back@h1,gone@h1 h1=back,gone h2= h3="},
		{"搬主機並移除 bot", "h1", []withBots{{p1, nil}, {p2, nil}}, "marks=back@h1,gone@h1,live@h1 h1=back,gone,live h2= h3="},
		{"復活在後面的專案", "h1", []withBots{{p1, []string{"live"}}, {p2, []string{"back"}}}, "marks=back@h1,gone@h1 h1=gone h2= h3="},
		{"復活在前面的專案", "h1", []withBots{{p2, []string{"back"}}, {p1, []string{"live"}}}, "marks=back@h1,gone@h1 h1=gone h2= h3="},
		{"刪專案", "h1", []withBots{{p2, []string{"live"}}}, "marks=back@h1,gone@h1 h1=back,gone h2= h3="},
		{"刪專案並復活", "h1", []withBots{{p2, []string{"back"}}}, "marks=back@h1,gone@h1,live@h1 h1=gone,live h2= h3="},
		{"從本機搬走", "local", []withBots{{p1, []string{"live"}}, {p2, nil}}, "marks=back@local done,gone@local done h1= h2= h3="},
	}
	for _, c := range cases {
		p := newPlacement(t, located{"p1", c.start, "a"}, located{"p2", "h3", "b"})
		if err := p.projectText(p.withBots(withBots{located{"p1", c.start, "a"}, []string{"live"}}, withBots{located{"p2", "h3", "b"}, nil})); err != nil {
			t.Fatal(err)
		}
		p.insertDeletedBot("back", "p1")
		p.insertDeletedBot("gone", "p1")
		if err := p.projectText(p.withBots(c.after...)); err != nil {
			t.Fatalf("%s: %v", c.what, err)
		}
		got := "marks=" + flat(p.rows("SELECT bot_id || '@' || host || iif(purged_at IS NULL, '', ' done') FROM remote_bot_dir_purges ORDER BY bot_id"))
		for _, host := range []string{"h1", "h2", "h3"} {
			got += " " + host + "=" + flat(p.rows(`SELECT r.bot_id FROM remote_bot_dir_purges r
           JOIN bots b ON b.id = r.bot_id
           JOIN projects p ON p.id = b.project_id
          WHERE r.host = ?
            AND r.purged_at IS NULL
            AND b.deleted_at IS NOT NULL
            AND p.handed_off_to IS NULL
          ORDER BY (r.next_attempt_at IS NOT NULL), r.next_attempt_at, r.bot_id`, host))
		}
		if got != c.want {
			t.Errorf("%s\n  舊: %s\n  新: %s", c.what, c.want, got)
		}
	}
}

func TestRowsWithoutAnIDNeverTakeOverAnExistingIdentity(t *testing.T) {
	for _, dropProjectID := range []bool{false, true} {
		p := newPlacement(t, located{"p1", "h1", "a"})
		oldText := p.withBots(withBots{located{"p1", "h1", "a"}, []string{"old"}})
		if err := p.projectText(oldText); err != nil {
			t.Fatal(err)
		}
		old := p.identity("p1")
		text := strings.Replace(oldText, "id = 'old'\n", "", 1)
		if dropProjectID {
			text = strings.Replace(text, "id = 'p1'\n", "", 1)
		}
		p.write(text)
		targets := []DeleteTarget{DeleteBot("old")}
		if dropProjectID {
			targets = append(targets, DeleteProject("p1", map[string]bool{"old": true}))
		}
		for _, target := range targets {
			if _, err := p.svc(p.load()).DeleteFromConfig(bg, target); !isNotInConfig(err) {
				t.Fatalf("%v", err)
			}
			if p.text() != text {
				t.Fatal("a refused delete leaves the file alone")
			}
		}
		if err := p.project(p.load()); err != nil {
			t.Fatal(err)
		}
		project := *mustGet(t, p.load()).Projects[0].ID
		if (project != "p1") != dropProjectID {
			t.Fatalf("project id %s", project)
		}
		fresh := p.identity(project)
		if len(fresh) != 1 || fresh[0][0] == old[0][0] || fresh[0][1] == old[0][1] || fresh[0][2] == old[0][2] {
			t.Fatalf("%v → %v", old, fresh)
		}
		if p.deletedAt("old") == "<nil>" {
			t.Fatal("the old bot is retired")
		}
	}
}

func TestStartupKeepsOrRestoresTheHandEditedFileAndRecoversFromACrash(t *testing.T) {
	p := newPlacement(t, located{"p1", "local", "a"})
	text := fmt.Sprintf("%s\n# 新加的\n[[projects]]\nlabel = 'fresh'\npath = '%s/../fresh'\n\n[[projects.bots]]\nname = 'worker'\nkind = 'claude'\n", p.textOf([]located{{"p1", "local", "a"}}), p.sub("fresh"))
	p.write(fmt.Sprintf("%s\n[[projects]]\nlabel = 'again'\npath = '%s/../a'\n", text, p.sub("a")))
	file := p.text()
	wantErr(t, p.project(p.load()), "label-p1", "again")
	if p.text() != file {
		t.Fatal("真重複")
	}
	p.write(text)
	p.failProjectUpdates()
	wantErr(t, p.project(p.load()), "injected")
	if p.text() != text {
		t.Fatalf("DB 失敗：\n%s", p.text())
	}
	p.ddl("DROP TRIGGER db_fails")
	svc := p.svc(p.load())
	if err := p.load().Update(bg, func(c *config.Config) error { svc.normalize(c); return nil }); err != nil {
		t.Fatal(err)
	}
	written := p.text()
	if err := p.project(p.load()); err != nil {
		t.Fatal(err)
	}
	if p.text() != written {
		t.Fatal("當機前已落盤的 id 直接沿用")
	}
	cfg := mustGet(t, p.load())
	live := p.liveProjects()
	if live[1].ID != *cfg.Projects[1].ID || live[1].Host != "local" || live[1].Path != p.sub("fresh") {
		t.Fatalf("%+v", live[1])
	}
	if got := p.identity(live[1].ID); got[0][0] != *cfg.Projects[1].Bots[0].ID {
		t.Fatalf("%v", got)
	}
}

func TestARollbackThatWouldPutTwoProjectsOnOnePathIsRefusedAndTheFileStaysProjectable(t *testing.T) {
	e, store := seeded(t, "alfa")
	alpha, moved := filepath.Join(e.dir, "alpha"), filepath.Join(e.dir, "moved")
	for _, d := range []string{alpha, moved} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.svc(store).UpdateAndProject(bg, func(c *config.Config) error {
		c.Projects[0].Host, c.Projects[0].Path = sp("local"), alpha
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	e.ddl("CREATE TRIGGER projection_fails BEFORE UPDATE ON projects BEGIN SELECT RAISE(ABORT, 'injected'); END")
	hooked := &hookedStore{Store: store, afterChange: func() {
		e.write(fmt.Sprintf("%s\n[[projects]]\nid = 'p2'\npath = '%s/../alpha'\nlabel = 'B'\n", e.text(), alpha))
	}}
	err := e.svc(hooked).UpdateAndProject(bg, func(c *config.Config) error { c.Projects[0].Path = moved; return nil })
	wantErr(t, err, "injected", "config rollback would duplicate a project path")
	e.ddl("DROP TRIGGER projection_fails")
	if err := e.project(e.load()); err != nil {
		t.Fatalf("the file must stay projectable: %v\n%s", err, e.text())
	}
	if got := flat(e.rows("SELECT id, path FROM projects WHERE deleted_at IS NULL ORDER BY id")); got != "p1|"+moved+",p2|"+alpha {
		t.Fatal(got)
	}
}
