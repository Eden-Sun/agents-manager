package projection

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/config"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/configcheck"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const defaultRollbackTimeout = 30 * time.Second

var rollbackTimeout = defaultRollbackTimeout

type ConfigStore interface {
	ChangeGuarded(ctx context.Context, edit func(*config.Config) error, guard func(config.Config) error) (config.Change, error)
	Undo(ctx context.Context, c config.Change) error
}

type OwnedSource interface {
	LoadOwned(ctx context.Context) (Owned, error)
	OpsAlert(ctx context.Context, reason, subject, detail string)
}

type Service struct {
	Config   ConfigStore
	Store    *db.CoreStore
	Owned    OwnedSource
	Log      *slog.Logger
	NewID    func() string
	NewToken func() string
}

type DeleteTarget struct {
	ProjectID string
	Held      map[string]bool
	BotID     string
}

func DeleteProject(id string, held map[string]bool) DeleteTarget {
	return DeleteTarget{ProjectID: id, Held: held}
}

func DeleteBot(id string) DeleteTarget {
	return DeleteTarget{BotID: id}
}

var critical = make(chan struct{}, 1)

func enter(ctx context.Context) (func(), error) {
	select {
	case critical <- struct{}{}:
		return func() { <-critical }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func NewToken() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(raw[:])
}

func BulkDeleteAllowedByEnv() bool {
	return bulkDeleteAllowed(os.LookupEnv(AllowBulkEnv))
}

func (s *Service) logger() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

func (s *Service) newID() string {
	if s.NewID != nil {
		return s.NewID()
	}
	return db.NewULID()
}

func (s *Service) newToken() string {
	if s.NewToken != nil {
		return s.NewToken()
	}
	return NewToken()
}

type snapshot struct {
	bots     []db.Bot
	projects []db.Project
}

func (s *Service) liveRows(ctx context.Context) (snapshot, error) {
	var out snapshot
	err := s.Store.Read(func(q db.CoreConn) error {
		bots, err := db.LiveBots(ctx, q)
		if err != nil {
			return err
		}
		for _, b := range bots {
			if b.ManagedBy == "user" {
				out.bots = append(out.bots, b)
			}
		}
		out.projects, err = db.LiveProjects(ctx, q)
		return err
	})
	return out, err
}

func (s *Service) recentlyRemovedBots(ctx context.Context) (int, error) {
	var n int
	err := s.Store.Read(func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlRecentlyRemovedBots, db.IsoIn(-RemovalWindowSecs))
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(&n); err != nil {
				return err
			}
		}
		return rows.Err()
	})
	return n, err
}

func (s *Service) implicitInputs(ctx context.Context) (snapshot, Owned, int, error) {
	rows, err := s.liveRows(ctx)
	if err != nil {
		return snapshot{}, nil, 0, err
	}
	owned, err := s.Owned.LoadOwned(ctx)
	if err != nil {
		return snapshot{}, nil, 0, err
	}
	recent, err := s.recentlyRemovedBots(ctx)
	return rows, owned, recent, err
}

func (s *Service) ProjectAtStartup(ctx context.Context, allowBulk bool) error {
	leave, err := enter(ctx)
	if err != nil {
		return err
	}
	defer leave()
	rows, owned, recent, err := s.implicitInputs(ctx)
	if err != nil {
		return err
	}
	return s.writeThenProject(ctx,
		func(*config.Config) error { return nil },
		func(next config.Config) error {
			liveProjects, liveBots := liveIDs(next)
			return s.implicitGate(ctx, bulkRemovalCheck(rows.bots, rows.projects, liveProjects, liveBots, owned, recent), allowBulk)
		},
		func() *Deleting { return nil },
		allowBulk)
}

func (s *Service) UpdateAndProject(ctx context.Context, f func(cfg *config.Config) error) error {
	_, err := s.updateAndProjectCapture(ctx, f, nil)
	return err
}

func (s *Service) updateAndProjectCapture(ctx context.Context, f func(cfg *config.Config) error, expected []byte) (config.Change, error) {
	leave, err := enter(ctx)
	if err != nil {
		return config.Change{}, err
	}
	defer leave()
	rows, owned, recent, err := s.implicitInputs(ctx)
	if err != nil {
		return config.Change{}, err
	}
	return s.writeThenProjectCapture(ctx,
		func(cfg *config.Config) error {
			if err := f(cfg); err != nil {
				return err
			}
			for i := range cfg.Projects {
				cfg.Projects[i].ClearInvalidDeputy()
			}
			return nil
		},
		func(next config.Config) error {
			liveProjects, liveBots := liveIDs(next)
			refused := bulkRemovalCheck(rows.bots, rows.projects, liveProjects, liveBots, owned, recent)
			if refused == nil {
				return nil
			}
			s.logger().Warn("拒絕投影 config.toml；本次不執行軟刪："+refused.Detail, "http", configcheck.HTTPCaller(ctx))
			return refused
		},
		func() *Deleting { return nil },
		false, expected)
}

func (s *Service) DeleteFromConfig(ctx context.Context, target DeleteTarget) (Deleting, error) {
	leave, err := enter(ctx)
	if err != nil {
		return Deleting{}, err
	}
	defer leave()
	rows, err := s.liveRows(ctx)
	if err != nil {
		return Deleting{}, err
	}
	var allow *Deleting
	err = s.writeThenProject(ctx,
		func(cfg *config.Config) error {
			picked, err := authorize(*cfg, target)
			if err != nil {
				return err
			}
			next := withoutDeleted(*cfg, picked)
			liveProjects, liveBots := liveIDs(next)
			goneBots, goneProjects := removals(rows.bots, rows.projects, liveProjects, liveBots, &picked)
			if len(goneBots) > 0 || len(goneProjects) > 0 {
				return &DeleteRefused{Detail: fmt.Sprintf("這次只該拿掉 %d 顆 bot／%d 個專案，但 config.toml 還少了 %d 顆 bot（%s）與 %d 個專案（%s）；先確認設定檔沒被外部改寫",
					len(picked.Bots), len(picked.Projects), len(goneBots), someNames(goneBots), len(goneProjects), someNames(goneProjects))}
			}
			*cfg = next
			allow = &picked
			return nil
		},
		func(config.Config) error { return nil },
		func() *Deleting { return allow },
		false)
	if err != nil {
		return Deleting{}, err
	}
	return *allow, nil
}

func authorize(cfg config.Config, target DeleteTarget) (Deleting, error) {
	if target.BotID != "" {
		for _, p := range cfg.Projects {
			for _, b := range p.Bots {
				if b.ID != nil && *b.ID == target.BotID {
					return Deleting{Projects: map[string]bool{}, Bots: map[string]bool{target.BotID: true}}, nil
				}
			}
		}
		return Deleting{}, &NotInConfig{What: fmt.Sprintf("bot `%s`", target.BotID)}
	}
	for _, p := range cfg.Projects {
		if p.ID == nil || *p.ID != target.ProjectID {
			continue
		}
		bots := map[string]bool{}
		var unheld []string
		for _, b := range p.Bots {
			if b.ID == nil {
				continue
			}
			bots[*b.ID] = true
			if !target.Held[*b.ID] {
				unheld = append(unheld, *b.ID)
			}
		}
		if len(unheld) > 0 {
			sort.Strings(unheld)
			return Deleting{}, &DeleteRefused{Detail: fmt.Sprintf("專案 `%s` 在刪除途中多了沒鎖住的 bot（%s），可能正要啟動；請重試", target.ProjectID, someNames(unheld))}
		}
		return Deleting{Projects: map[string]bool{target.ProjectID: true}, Bots: bots}, nil
	}
	return Deleting{}, &NotInConfig{What: fmt.Sprintf("專案 `%s`", target.ProjectID)}
}

func withoutDeleted(cfg config.Config, allow Deleting) config.Config {
	var projects []config.ProjectCfg
	for _, p := range cfg.Projects {
		if p.ID != nil && allow.Projects[*p.ID] {
			continue
		}
		var bots []config.BotCfg
		for _, b := range p.Bots {
			if b.ID != nil && allow.Bots[*b.ID] {
				continue
			}
			bots = append(bots, b)
		}
		p.Bots = bots
		p.ClearInvalidDeputy()
		projects = append(projects, p)
	}
	cfg.Projects = projects
	return cfg
}

type rollbackFailure struct {
	original, restore error
	recorded          bool
}

func (e rollbackFailure) Error() string {
	if e.recorded {
		return fmt.Sprintf("%v；還原也失敗，設定與資料庫可能不一致（%v）；這次寫入已記下，下次寫設定或重啟 daemon 時會先把它退回", e.original, e.restore)
	}
	return fmt.Sprintf("%v；還原也失敗，設定與資料庫可能不一致（%v）", e.original, e.restore)
}

func (e rollbackFailure) Is(target error) bool {
	return errors.Is(e.original, target)
}

func (s *Service) writeThenProject(ctx context.Context, f func(*config.Config) error, guard func(config.Config) error, allow func() *Deleting, allowBulk bool) error {
	_, err := s.writeThenProjectCapture(ctx, f, guard, allow, allowBulk, nil)
	return err
}

func (s *Service) writeThenProjectCapture(ctx context.Context, f func(*config.Config) error, guard func(config.Config) error, allow func() *Deleting, allowBulk bool, expected []byte) (config.Change, error) {
	changeFn := s.Config.ChangeGuarded
	if expected != nil {
		strict, ok := s.Config.(interface {
			ChangeGuardedIfWritten(context.Context, []byte, func(*config.Config) error, func(config.Config) error) (config.Change, error)
		})
		if !ok {
			return config.Change{}, errors.New("config guarded rollback is not wired")
		}
		changeFn = func(ctx context.Context, edit func(*config.Config) error, guard func(config.Config) error) (config.Change, error) {
			return strict.ChangeGuardedIfWritten(ctx, expected, edit, guard)
		}
	}
	if err := s.settlePendingWrite(ctx); err != nil {
		return config.Change{}, err
	}
	change, err := changeFn(ctx,
		func(cfg *config.Config) error {
			if err := f(cfg); err != nil {
				return err
			}
			s.normalize(cfg)
			return nil
		},
		func(next config.Config) error {
			if err := ensureDistinctLocations(next); err != nil {
				return err
			}
			return guard(next)
		})
	if err != nil {
		s.alertOnRefusal(ctx, err)
		return config.Change{}, err
	}
	pending, err := s.beginPendingWrite(ctx, change)
	if err != nil {
		return config.Change{}, s.undoWrite(ctx, change, "", err)
	}
	if err := s.projectRows(ctx, change.Next, allow(), allowBulk, pending); err != nil {
		return config.Change{}, s.undoWrite(ctx, change, pending, err)
	}
	return change, nil
}

func (s *Service) undoWrite(ctx context.Context, change config.Change, pending string, err error) error {
	restoreCtx, cancelRestore := context.WithTimeout(context.WithoutCancel(ctx), rollbackTimeout)
	defer cancelRestore()
	if restore := s.Config.Undo(restoreCtx, change); restore != nil {
		s.logger().Error("投影失敗，而且 config.toml 退不回去", "error", restore, "intent", pending)
		return rollbackFailure{original: err, restore: restore, recorded: pending != ""}
	}
	if cerr := s.closePendingWrite(restoreCtx, pending, "abandoned", "projection failed; config.toml was restored"); cerr != nil {
		s.logger().Warn("config.toml 已退回，但寫入紀錄沒能關掉；下次寫設定時會再確認一次", "intent", pending, "error", cerr)
	}
	s.logger().Warn("投影失敗，config.toml 已退回這次寫入之前")
	return err
}

func (s *Service) normalize(cfg *config.Config) {
	for i := range cfg.Hosts {
		h := &cfg.Hosts[i]
		h.SSH = strings.TrimSpace(h.SSH)
		h.HerdrSession = strings.TrimSpace(h.HerdrSession)
		if h.HerdrSession == "" {
			h.HerdrSession = config.DefaultHerdrSession
		}
	}
	for i := range cfg.Projects {
		p := &cfg.Projects[i]
		if p.ID == nil {
			id := s.newID()
			p.ID = &id
		}
		p.Path = config.ProjectedPath(p.HostOrDefault(), p.Path)
		for j := range p.Bots {
			if p.Bots[j].ID == nil {
				id := s.newID()
				p.Bots[j].ID = &id
			}
		}
	}
}

func ensureDistinctLocations(cfg config.Config) error {
	type location struct{ host, path string }
	seen := map[location]config.ProjectCfg{}
	name := func(p config.ProjectCfg) string {
		id := "沒有 id"
		if p.ID != nil {
			id = *p.ID
		}
		return fmt.Sprintf("`%s`（%s）", p.Label, id)
	}
	for _, p := range cfg.Projects {
		at := location{p.HostOrDefault(), p.Path}
		if first, dup := seen[at]; dup {
			return &configcheck.Invalid{Msg: fmt.Sprintf("專案 %s 與 %s 都在主機 `%s` 的 `%s`；把其中一個改到別的路徑或移除", name(first), name(p), at.host, at.path)}
		}
		seen[at] = p
	}
	return nil
}

func (s *Service) implicitGate(ctx context.Context, refused *ProjectionRefused, allowBulk bool) error {
	if refused == nil {
		return nil
	}
	if allowBulk && len(refused.SupervisorChildren) == 0 && !refused.BotLimitExceeded {
		s.logger().Warn(fmt.Sprintf("%s=1：照使用者確認的做大量軟刪（%s）", AllowBulkEnv, refused.Detail))
		return nil
	}
	s.logger().Warn("拒絕投影 config.toml；本次不執行軟刪："+refused.Detail, "http", configcheck.HTTPCaller(ctx))
	return refusalWithGuidance(refused)
}

func (s *Service) guardRemovals(ctx context.Context, liveProjects, liveBots map[string]bool, allow *Deleting, allowBulk bool) error {
	rows, err := s.liveRows(ctx)
	if err != nil {
		return err
	}
	if allow != nil {
		goneBots, goneProjects := removals(rows.bots, rows.projects, liveProjects, liveBots, allow)
		if len(goneBots) == 0 && len(goneProjects) == 0 {
			return nil
		}
		detail := fmt.Sprintf("投影時發現授權以外的 removals：%d 顆 bot（%s）與 %d 個專案（%s）", len(goneBots), someNames(goneBots), len(goneProjects), someNames(goneProjects))
		s.logger().Error(detail)
		return &DeleteRefused{Detail: detail}
	}
	owned, err := s.Owned.LoadOwned(ctx)
	if err != nil {
		return err
	}
	recent, err := s.recentlyRemovedBots(ctx)
	if err != nil {
		return err
	}
	return s.implicitGate(ctx, bulkRemovalCheck(rows.bots, rows.projects, liveProjects, liveBots, owned, recent), allowBulk)
}

func (s *Service) alertOnRefusal(ctx context.Context, err error) {
	var r *ProjectionRefused
	if !errors.As(err, &r) {
		return
	}
	reason, subject := "projection_removal_refused", strings.Join(r.Bots, "+")
	if len(r.SupervisorChildren) > 0 {
		reason, subject = "supervisor_bot_removal_refused", strings.Join(r.SupervisorChildren, "+")
	}
	s.Owned.OpsAlert(ctx, reason, subject, fmt.Sprintf("%s（呼叫端：%s）", r.Detail, configcheck.HTTPCaller(ctx)))
}
