package core

import (
	"context"
	"strings"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const storeSeed = `
INSERT INTO projects (id, path, label, created_at) VALUES ('p1','/tmp/p1','p1','t');
INSERT INTO projects (id, path, label, created_at) VALUES ('p2','/tmp/p2','p2','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('r1','p1','restricted','claude','tok','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('t1','p1','trusted','claude','tok','t');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('x1','p2','other','claude','tok','t');
INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES ('r1','restricted','/tmp/shared/r1','t');
INSERT INTO shared_bots (bot_id, profile, workspace, created_at) VALUES ('t1','trusted','/tmp/shared/t1','t');
`

func TestTokenShapeHashAndHint(t *testing.T) {
	tok, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(tok) != TokenLen || !TokenShapeOK(tok) {
		t.Fatalf("token %q is not the 43-char base64url shape", tok)
	}
	if TokenShapeOK(tok[:42]) || TokenShapeOK(tok+"=") || TokenShapeOK(strings.Repeat("a", 42)+"/") {
		t.Fatal("wrong-shape tokens must be refused without a lookup")
	}
	if got := TokenHash("abc"); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("sha256 hex: %s", got)
	}
	if got := tokenHint("0123456789abcdefghijklmnopqrstuvwxyzABCDE"); got != "…BCDE" {
		t.Fatalf("hint %q", got)
	}
}

func TestEnableIsIdempotentAndRotateReplacesTheLink(t *testing.T) {
	ctx := context.Background()
	s, _ := testdb.ShadowStore(t, storeSeed)
	first, err := EnableShare(ctx, s, "r1")
	if err != nil || first == nil {
		t.Fatalf("enable: %v %v", first, err)
	}
	again, err := EnableShare(ctx, s, "r1")
	if err != nil || again != nil {
		t.Fatalf("re-enable must not reissue: %v %v", again, err)
	}
	if got, err := ResolveShare(ctx, s, *first); err != nil || got == nil || *got != "r1" {
		t.Fatalf("resolve original: %v %v", got, err)
	}
	rotated, err := RotateShare(ctx, s, "r1")
	if err != nil || rotated == nil || *rotated == *first {
		t.Fatalf("rotate: %v %v", rotated, err)
	}
	if got, _ := ResolveShare(ctx, s, *first); got != nil {
		t.Fatal("the old link must stop resolving after rotate")
	}
	if got, _ := ResolveShare(ctx, s, *rotated); got == nil || *got != "r1" {
		t.Fatal("the rotated link must resolve")
	}
	row, err := Share(ctx, s, "r1")
	if err != nil || row == nil || row.Token == nil || *row.Token != *rotated {
		t.Fatalf("share row keeps the full token: %+v %v", row, err)
	}
	ok, err := DisableShare(ctx, s, "r1")
	if err != nil || !ok {
		t.Fatalf("disable: %v %v", ok, err)
	}
	if got, _ := ResolveShare(ctx, s, *rotated); got != nil {
		t.Fatal("a disabled link must not resolve")
	}
	if rot, err := RotateShare(ctx, s, "r1"); err != nil || rot != nil {
		t.Fatalf("rotate on a closed share is nil: %v %v", rot, err)
	}
}

func TestAllowEmbedNeedsATrustedShareAndAnOpenLink(t *testing.T) {
	ctx := context.Background()
	s, _ := testdb.ShadowStore(t, storeSeed)
	yes := true
	out, err := SetShareEnabled(ctx, s, "t1", &yes)
	if err != nil || out.Token == nil || !out.Changed || !out.AllowEmbed {
		t.Fatalf("trusted enable with embed: %+v %v", out, err)
	}
	ok, err := EmbedAllowed(ctx, s, *out.Token)
	if err != nil || !ok {
		t.Fatalf("embed must be allowed: %v %v", ok, err)
	}
	same, err := SetShareEnabled(ctx, s, "t1", &yes)
	if err != nil || same.Changed || same.Token != nil {
		t.Fatalf("unchanged embed setting must not report a change: %+v %v", same, err)
	}
	if set, err := SetAllowEmbed(ctx, s, "t1", false); err != nil || !set {
		t.Fatalf("set embed off: %v %v", set, err)
	}
	if ok, _ := EmbedAllowed(ctx, s, *out.Token); ok {
		t.Fatal("embed off must refuse")
	}
	restricted, err := EnableShare(ctx, s, "r1")
	if err != nil || restricted == nil {
		t.Fatal(err)
	}
	if ok, _ := EmbedAllowed(ctx, s, *restricted); ok {
		t.Fatal("a restricted bot is never embeddable")
	}
	if set, _ := SetAllowEmbed(ctx, s, "x1", true); set {
		t.Fatal("setting embed on a bot without a share changes nothing")
	}
}

func TestDeletedBotsAndProjectsDoNotResolve(t *testing.T) {
	ctx := context.Background()
	s, _ := testdb.ShadowStore(t, storeSeed)
	tok, err := EnableShare(ctx, s, "r1")
	if err != nil || tok == nil {
		t.Fatal(err)
	}
	if err := s.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE bots SET deleted_at = 't' WHERE id = 'r1'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got, _ := ResolveShare(ctx, s, *tok); got != nil {
		t.Fatal("a deleted bot's link must not resolve")
	}
	active, err := IsActiveShare(ctx, s, "r1")
	if err != nil || active {
		t.Fatalf("deleted bot is not an active share: %v %v", active, err)
	}
}

func TestRevokeProjectReturnsItsSharedBotsAndClosesTheirLinks(t *testing.T) {
	ctx := context.Background()
	s, _ := testdb.ShadowStore(t, storeSeed)
	tok, err := EnableShare(ctx, s, "r1")
	if err != nil || tok == nil {
		t.Fatal(err)
	}
	ids, err := ProjectShareIDs(ctx, s, "p1")
	if err != nil || len(ids) != 1 || ids[0] != "r1" {
		t.Fatalf("project share ids: %v %v", ids, err)
	}
	if err := RevokeProject(ctx, s, "p1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := ResolveShare(ctx, s, *tok); got != nil {
		t.Fatal("revoked project link must not resolve")
	}
}

func TestKeepQueueIncrementsSeqAndOnlySettlesTheSameVersion(t *testing.T) {
	ctx := context.Background()
	s, _ := testdb.ShadowStore(t, storeSeed)
	if err := QueueKeep(ctx, s, "m4p", "r1"); err != nil {
		t.Fatal(err)
	}
	if err := QueueKeep(ctx, s, "m4p", "r1"); err != nil {
		t.Fatal(err)
	}
	rows, err := PendingKeeps(ctx, s)
	if err != nil || len(rows) != 1 || rows[0].Seq != 2 {
		t.Fatalf("pending: %+v %v", rows, err)
	}
	if err := SettleKeep(ctx, s, "m4p", "r1", 1); err != nil {
		t.Fatal(err)
	}
	rows, _ = PendingKeeps(ctx, s)
	if len(rows) != 1 {
		t.Fatal("a newer queued version must survive settling the older one")
	}
	if err := NoteKeepFailure(ctx, s, "m4p", "r1", 2, "ssh down"); err != nil {
		t.Fatal(err)
	}
	rows, _ = PendingKeeps(ctx, s)
	if rows[0].Attempts != 1 {
		t.Fatalf("attempts: %+v", rows)
	}
	if err := ForgetKeep(ctx, s, "m4p", "r1"); err != nil {
		t.Fatal(err)
	}
	rows, _ = PendingKeeps(ctx, s)
	if len(rows) != 0 {
		t.Fatal("forget clears the host row")
	}
}

func TestHostOfBotAndProfilesAndSharedIDs(t *testing.T) {
	ctx := context.Background()
	s, _ := testdb.ShadowStore(t, storeSeed)
	host, err := HostOfBot(ctx, s, "r1")
	if err != nil || host == nil || *host != "local" {
		t.Fatalf("host: %v %v", host, err)
	}
	profiles, err := Profiles(ctx, s)
	if err != nil || profiles["r1"] != ProfileRestricted || profiles["t1"] != ProfileTrusted {
		t.Fatalf("profiles: %v %v", profiles, err)
	}
	if _, err := EnableShare(ctx, s, "t1"); err != nil {
		t.Fatal(err)
	}
	ids, err := SharedIDs(ctx, s)
	if err != nil || !ids["t1"] || ids["r1"] {
		t.Fatalf("shared ids: %v %v", ids, err)
	}
}
