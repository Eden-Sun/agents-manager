package runtime

import (
	"context"
	"errors"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const (
	proofHistoryTurn    = "INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES(?,?,'r2-run','web','failed','ok','2026-01-01T00:00:00.000Z')"
	proofHistoryReceipt = "INSERT INTO api_bot_join_receipts(session_id,bot_id,run_id,turn_id,generation,revision,outcome,state,created_at,processed_at) VALUES('r2-session',?,?,?,1,?,'failed',?,'2026-01-01T00:00:00.000Z',?)"
)

func (nr *nativeRig) history(turn, conversation, bot, run, state string, revision int64) {
	nr.t.Helper()
	var processed any = "2026-01-01T00:00:00.000Z"
	if state == "pending" {
		processed = nil
	}
	if _, err := nr.raw.Exec(proofHistoryTurn, turn, conversation); err != nil {
		nr.t.Fatal(err)
	}
	if _, err := nr.raw.Exec(proofHistoryReceipt, bot, run, turn, revision, state, processed); err != nil {
		nr.t.Fatal(err)
	}
}

func (nr *nativeRig) sql(stmts ...string) {
	nr.t.Helper()
	for _, s := range stmts {
		if _, err := nr.raw.Exec(s); err != nil {
			nr.t.Fatalf("%s: %v", s, err)
		}
	}
}

func (nr *nativeRig) proveReason() string {
	nr.t.Helper()
	ctx := context.Background()
	var reason string
	if err := nr.store.Read(func(q db.CoreConn) error {
		var c db.SessionRow
		ok, err := scanRow(ctx, q, "SELECT s.bot_id,s.id,s.owner_run_id,s.owner_turn_id,s.generation,s.revision,s.expires_at,s.retired_at,b.deleted_at FROM api_bot_sessions s JOIN bots b ON b.id=s.bot_id WHERE s.id='r2-session'",
			nil, &c.BotID, &c.ID, &c.OwnerRunID, &c.OwnerTurnID, &c.Generation, &c.Revision, &c.ExpiresAt, &c.RetiredAt, &c.DeletedAt)
		if err != nil || !ok {
			nr.t.Fatalf("candidate: ok=%v err=%v", ok, err)
		}
		reason = RetentionProve(ctx, q, c)
		return nil
	}); err != nil {
		nr.t.Fatal(err)
	}
	return reason
}

type proofCase struct {
	name   string
	setup  func(nr *nativeRig)
	reason string
	retire bool
}

func runProofCases(t *testing.T, cases []proofCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			nr := newNativeRig(t)
			tc.setup(nr)
			receipts := nr.count("SELECT count(*) FROM api_bot_join_receipts WHERE session_id='r2-session'")
			if got := nr.proveReason(); got != tc.reason {
				t.Fatalf("reason = %q, want %q", got, tc.reason)
			}
			if !tc.retire {
				return
			}
			err := nr.native.ExplicitRetire(context.Background(), "r2-bot", r2Target)
			if tc.reason == "" {
				if err != nil || nr.sessions("r2-session") != 0 {
					t.Fatalf("a proven session is retired: err=%v sessions=%d", err, nr.sessions("r2-session"))
				}
				return
			}
			if !errors.Is(err, RetireUnresolved) {
				t.Fatalf("unproven evidence is unresolved, got %v", err)
			}
			if nr.sessions("r2-session") != 1 || nr.count("SELECT count(*) FROM api_bot_join_receipts WHERE session_id='r2-session'") != receipts {
				t.Fatal("unproven evidence never prunes the session or its receipts")
			}
			if nr.rt.ExplicitRetireQuarantined("r2-bot") {
				t.Fatal("an unresolved proof clears the quarantine")
			}
		})
	}
}

func TestRetireProofAppliedHistoryIsValidatedAndOrdered(t *testing.T) {
	t.Parallel()
	hist := func(rev int64) func(*nativeRig) {
		return func(nr *nativeRig) { nr.history("r2-old-turn", "r2-conv", "r2-bot", "r2-run", "applied", rev) }
	}
	runProofCases(t, []proofCase{
		{"older revision is history", hist(2), "", true},
		{"same revision as the owner", hist(5000), "api_retention_inconsistent", true},
		{"newer revision than the owner", hist(5001), "api_retention_inconsistent", true},
		{"two history receipts share a revision", func(nr *nativeRig) {
			nr.history("r2-old-a", "r2-conv", "r2-bot", "r2-run", "applied", 2)
			nr.history("r2-old-b", "r2-conv", "r2-bot", "r2-run", "applied", 2)
		}, "api_retention_inconsistent", true},
		{"distinct older revisions", func(nr *nativeRig) {
			nr.history("r2-old-a", "r2-conv", "r2-bot", "r2-run", "applied", 2)
			nr.history("r2-old-b", "r2-conv", "r2-bot", "r2-run", "applied", 3)
		}, "", true},
		{"history without the owner receipt", func(nr *nativeRig) {
			nr.sql("DELETE FROM api_bot_join_receipts WHERE turn_id='r2-turn'")
			nr.history("r2-old-turn", "r2-conv", "r2-bot", "r2-run", "applied", 2)
		}, "api_retention_inconsistent", true},
	})
}

func TestRetireProofRejectsDuplicateAssistantAndWrongOwner(t *testing.T) {
	t.Parallel()
	runProofCases(t, []proofCase{
		{"duplicate assistant", func(nr *nativeRig) {
			nr.sql("INSERT INTO messages(id,conversation_id,turn_id,role,content,source,created_at) VALUES('r2-extra','r2-conv','r2-turn','assistant','fixture','transcript','2026-01-01T00:00:00.000Z')")
		}, "api_retention_inconsistent", true},
		{"no owner turn", func(nr *nativeRig) {
			nr.sql("UPDATE api_bot_sessions SET owner_turn_id=NULL WHERE id='r2-session'")
		}, "api_retention_inconsistent", true},
		{"owner turn without a receipt", func(nr *nativeRig) {
			nr.sql("INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES('r2-zz','r2-conv','r2-run','web','completed','ok','2026-01-01T00:00:00.000Z')",
				"UPDATE api_bot_sessions SET owner_turn_id='r2-zz' WHERE id='r2-session'")
		}, "api_retention_inconsistent", true},
		{"owner receipt from another run", func(nr *nativeRig) {
			nr.sql("INSERT INTO runs(id,bot_id,state,started_at) VALUES('r2-run-b','r2-bot','exited','2026-01-01T00:00:00.000Z')",
				"UPDATE api_bot_sessions SET owner_run_id='r2-run-b' WHERE id='r2-session'")
		}, "api_retention_inconsistent", true},
	})
}

func TestRetireProofInconsistentAndUnresolvedEvidenceNeverPrunes(t *testing.T) {
	t.Parallel()
	mutate := func(stmt string) func(*nativeRig) { return func(nr *nativeRig) { nr.sql(stmt) } }
	runProofCases(t, []proofCase{
		{"pending", mutate("UPDATE api_bot_join_receipts SET state='pending',processed_at=NULL"), "api_retention_pending", true},
		{"fenced", mutate("UPDATE api_bot_join_receipts SET state='fenced'"), "api_retention_fenced", true},
		{"no receipt", mutate("DELETE FROM api_bot_join_receipts"), "api_retention_no_receipt", true},
		{"revision", mutate("UPDATE api_bot_join_receipts SET revision=4999"), "api_retention_inconsistent", true},
		{"generation", mutate("UPDATE api_bot_join_receipts SET generation=2"), "api_retention_inconsistent", true},
		{"content", mutate("UPDATE messages SET content='wrong'"), "api_retention_inconsistent", true},
		{"source", mutate("UPDATE messages SET source='hook'"), "api_retention_inconsistent", true},
		{"incomplete", mutate("UPDATE messages SET incomplete=1"), "api_retention_inconsistent", true},
		{"rewound", mutate("UPDATE messages SET rewound_at='2020-01-01T00:00:00Z'"), "api_retention_inconsistent", true},
		{"failed outcome with an assistant", mutate("UPDATE api_bot_join_receipts SET outcome='failed',final_text=NULL"), "api_retention_inconsistent", true},
		{"delivery", mutate("UPDATE turns SET delivery='unknown'"), "api_retention_inconsistent", true},
		{"run still running", mutate("UPDATE runs SET state='running'"), "api_retention_inconsistent", false},
	})
}

func TestRetireProofHistoryIdentityAndMixedPendingPreserveSession(t *testing.T) {
	t.Parallel()
	others := func(nr *nativeRig) {
		nr.sql("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES('r2-other','p','other','claude-api','fake','2026-01-01T00:00:00.000Z')",
			"INSERT INTO runs(id,bot_id,state,started_at) VALUES('r2-other-run','r2-bot','exited','2026-01-01T00:00:00.000Z')",
			"INSERT INTO conversations(id,bot_id,created_at) VALUES('r2-other-conv','r2-other','2026-01-01T00:00:00.000Z')")
	}
	with := func(conv, bot, run, state string) func(*nativeRig) {
		return func(nr *nativeRig) {
			others(nr)
			nr.history("r2-history", conv, bot, run, state, 2)
		}
	}
	runProofCases(t, []proofCase{
		{"bot", with("r2-conv", "r2-other", "r2-run", "applied"), "api_retention_inconsistent", true},
		{"run", with("r2-conv", "r2-bot", "r2-other-run", "applied"), "api_retention_inconsistent", true},
		{"conversation", with("r2-other-conv", "r2-bot", "r2-run", "applied"), "api_retention_inconsistent", true},
		{"pending", with("r2-conv", "r2-bot", "r2-run", "pending"), "api_retention_pending", true},
		{"fenced", with("r2-conv", "r2-bot", "r2-run", "fenced"), "api_retention_fenced", true},
		{"control", with("r2-conv", "r2-bot", "r2-run", "applied"), "", true},
		{"a consistent history of another bot", func(nr *nativeRig) {
			others(nr)
			nr.sql("INSERT INTO runs(id,bot_id,state,started_at) VALUES('r2-foreign-run','r2-other','exited','2026-01-01T00:00:00.000Z')",
				"INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES('r2-foreign','r2-other-conv','r2-foreign-run','web','failed','ok','2026-01-01T00:00:00.000Z')",
				"INSERT INTO api_bot_join_receipts(session_id,bot_id,run_id,turn_id,generation,revision,outcome,state,created_at,processed_at) VALUES('r2-session','r2-other','r2-foreign-run','r2-foreign',1,2,'failed','applied','2026-01-01T00:00:00.000Z','2026-01-01T00:00:00.000Z')")
		}, "api_retention_inconsistent", true},
	})
}
