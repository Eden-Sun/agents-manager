package lateproof

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/composer"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/poller"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

var (
	ErrMissingHostDeps = errors.New("lateproof: missing host deps")
	ErrNothingToRead   = errors.New("lateproof: the run's pane has nothing to read")
)

const (
	HookActivityEventsSQL   = "SELECT COUNT(*) FROM hook_events WHERE bot_id = ? AND received_at >= ? AND lower(body_json) NOT LIKE '%sessionstart%' AND CASE WHEN json_valid(body_json) THEN COALESCE(json_extract(body_json, '$.payload.hook_event_name'), '') ELSE '' END NOT IN ('UserPromptSubmit', 'Notification')"
	HookActivityMessagesSQL = "SELECT COUNT(*) FROM messages WHERE turn_id = ? AND source = 'hook'"
)

type Watchdogs interface {
	ArmStall(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID)
	ArmProgress(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID)
}

type HostDeps struct {
	Store     *db.CoreStore
	Plain     ports.RunPaneReader
	Styled    ports.StyledRunPaneReader
	Files     ports.LocalFS
	Parser    ports.CaptureParser
	Turns     ports.TurnEvents
	Watchdogs Watchdogs
}

type AppHost struct{ d HostDeps }

func NewHost(d HostDeps) (*AppHost, error) {
	for _, p := range []any{d.Store, d.Plain, d.Styled, d.Files, d.Parser, d.Turns, d.Watchdogs} {
		if isNil(p) {
			return nil, ErrMissingHostDeps
		}
	}
	return &AppHost{d: d}, nil
}

func isNil(p any) bool {
	if p == nil {
		return true
	}
	v := reflect.ValueOf(p)
	k := v.Kind()
	return (k == reflect.Ptr || k == reflect.Interface || k == reflect.Map || k == reflect.Func || k == reflect.Chan || k == reflect.Slice) && v.IsNil()
}

type runClient struct {
	bot     ports.BotID
	session *ports.SessionID
	plain   ports.RunPaneReader
	styled  ports.StyledRunPaneReader
}

func (h *AppHost) ClientFor(_ context.Context, run db.Run) (Client, error) {
	c := runClient{bot: ports.BotID(run.BotID), plain: h.d.Plain, styled: h.d.Styled}
	if run.HerdrSession != nil {
		s := ports.SessionID(*run.HerdrSession)
		c.session = &s
	}
	return c, nil
}

func got(text *string, err error) (string, error) {
	if err != nil {
		return "", err
	}
	if text == nil {
		return "", ErrNothingToRead
	}
	return *text, nil
}

func (c runClient) ReadComposer(ctx context.Context, pane string) (string, error) {
	return got(c.styled.ReadStyledRunPane(ctx, c.bot, c.session, pane, ports.PaneReadSource(delivery.ScanSource), delivery.DeliverScanLines))
}

func (c runClient) ReadVisible(ctx context.Context, pane string, lines uint32) (string, error) {
	return got(c.plain.ReadRunPane(ctx, c.bot, c.session, pane, ports.PaneReadVisible, lines))
}

func rustLines(s string) []string {
	if s == "" {
		return nil
	}
	lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}
	return lines
}

func (h *AppHost) Evidence(ctx context.Context, kind string, proof delivery.Proof, offset uint64, screen, text string) (int, error) {
	switch proof.Kind {
	case delivery.ProofEchoRow:
		lines := rustLines(screen)
		for i, l := range lines {
			lines[i] = composer.StripANSI(l)
		}
		return delivery.EchoRowHits(kind, strings.Join(lines, "\n"), text), nil
	case delivery.ProofTranscript:
		return delivery.LogHitsSince(ctx, h.d.Files, proof.Format, proof.Path, offset, text)
	case delivery.ProofUnverified:
		return 0, nil
	}
	return 0, fmt.Errorf("lateproof: unknown proof kind %d", proof.Kind)
}

func (h *AppHost) BoxEmpty(kind, screen, text string) bool {
	return composer.BoxStateWithin(kind, screen, composer.TypedTail(text)) == composer.BoxEmpty
}

func count(ctx context.Context, q db.CoreConn, query string, args ...any) (int64, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var n int64
	if rows.Next() {
		err = rows.Scan(db.StrictDests(&n)...)
		return n, err
	}
	return 0, rows.Err()
}

func HasHookActivity(ctx context.Context, store *db.CoreStore, bot ports.BotID, since string, turn ports.TurnID) bool {
	var active bool
	err := store.Read(func(q db.CoreConn) error {
		events, err := count(ctx, q, HookActivityEventsSQL, bot, since)
		if err != nil || events > 0 {
			active = events > 0
			return err
		}
		msgs, err := count(ctx, q, HookActivityMessagesSQL, turn)
		active = msgs > 0
		return err
	})
	if err != nil {
		slog.Warn("late proof: could not read hook activity; treating it as none", "bot", bot, "turn", turn, "error", err)
	}
	return active
}

func (h *AppHost) HasHookActivity(ctx context.Context, bot ports.BotID, since string, turn ports.TurnID) bool {
	return HasHookActivity(ctx, h.d.Store, bot, since, turn)
}

func (h *AppHost) IsScreenBusy(text string) bool {
	return poller.IsScreenBusy(h.d.Parser, text)
}

func (h *AppHost) EmitTurn(ctx context.Context, turn ports.TurnID) {
	if err := h.d.Turns.TurnChanged(ctx, turn); err != nil {
		slog.Warn("late proof: could not publish the promoted turn", "turn", turn, "error", err)
	}
}

func (h *AppHost) ArmStall(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID) {
	h.d.Watchdogs.ArmStall(ctx, run, bot, turn)
}

func (h *AppHost) ArmProgress(ctx context.Context, run ports.RunID, bot ports.BotID, turn ports.TurnID) {
	h.d.Watchdogs.ArmProgress(ctx, run, bot, turn)
}
