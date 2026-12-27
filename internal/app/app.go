// Package app holds the rules: who can do what, scheduling, publishing, webhooks, feeds, brand sync and billing.
package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/kohanmathers/roost/internal/config"
	"github.com/kohanmathers/roost/internal/media"
	"github.com/kohanmathers/roost/internal/netsafe"
	"github.com/kohanmathers/roost/internal/platform"
	"github.com/kohanmathers/roost/internal/secret"
	"github.com/kohanmathers/roost/internal/store"
)

type App struct {
	Cfg   *config.Config
	DB    *store.DB
	Box   *secret.Box
	Media *media.Store
	HTTP  *http.Client
	Env   *platform.Env

	apps      sync.Map
	locks     sync.Map
	running   sync.WaitGroup
	slots     chan struct{}
	wake      chan struct{}
	hookSlots chan struct{}
	hookWake  chan struct{}
	hooksBusy sync.Map
	billing   chan struct{}
}

type Error struct {
	Msg    string
	Status int
}

func (e *Error) Error() string { return e.Msg }

func Fail(format string, a ...any) error { return &Error{fmt.Sprintf(format, a...), 400} }

var ErrNotFound = &Error{"Not found", 404}

func New(cfg *config.Config) (*App, error) {
	if err := os.MkdirAll(cfg.Data, 0o700); err != nil {
		return nil, err
	}
	box, err := secret.Open(cfg.SecretKey, cfg.Data)
	if err != nil {
		return nil, err
	}
	db, err := store.Open(filepath.Join(cfg.Data, "roost.db"))
	if err != nil {
		return nil, err
	}
	a := &App{Cfg: cfg, DB: db, Box: box, Media: &media.Store{Dir: filepath.Join(cfg.Data, "media")}, HTTP: netsafe.Client(cfg.AllowPrivateNetworks), slots: make(chan struct{}, 32), wake: make(chan struct{}, 1),
		hookSlots: make(chan struct{}, 64), hookWake: make(chan struct{}, 1), billing: make(chan struct{}, 1)}
	a.Env = &platform.Env{HTTP: a.HTTP, App: a.PlatformApp, Site: cfg.URL, Poll: 4 * time.Second}
	return a, a.loadApps()
}

func (a *App) loadApps() error {
	rows, err := a.DB.Query("SELECT key, value FROM settings WHERE key LIKE 'app:%'")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return err
		}
		plain, err := a.Box.Open(v)
		if err != nil {
			return err
		}
		var c config.App
		if err := json.Unmarshal([]byte(plain), &c); err != nil {
			return err
		}
		a.apps.Store(k[4:], c)
	}
	return rows.Err()
}

func (a *App) PlatformApp(id string) config.App {
	if c := a.Cfg.Platforms[id]; c.ClientID != "" {
		return c
	}
	if c, ok := a.apps.Load(id); ok {
		return c.(config.App)
	}
	return a.Cfg.Platforms[id]
}

func (a *App) SetPlatformApp(ctx context.Context, id string, c config.App) error {
	b, _ := json.Marshal(c)
	if _, err := a.DB.ExecContext(ctx, "INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value", "app:"+id, a.Box.Seal(string(b))); err != nil {
		return err
	}
	a.apps.Store(id, c)
	return nil
}

func (a *App) Available(i platform.Info) bool {
	return !i.NeedsApp || a.PlatformApp(i.ID).ClientID != ""
}

/* ---------- roles and limits ---------- */

var rank = map[string]int{"viewer": 1, "editor": 2, "admin": 3, "owner": 4}

func RoleAtLeast(role, want string) bool { return rank[role] >= rank[want] && rank[role] > 0 }

func ValidRole(r string) bool { return rank[r] > 0 }

type Limit struct {
	Name, Unit string
	Used, Max  int64
}

func (l Limit) Pct() int64 {
	if l.Max <= 0 {
		return 0
	}
	return min(100, l.Used*100/l.Max)
}

func month(o *store.Org) string { return time.Now().In(Location(o)).Format("2006-01") }

func (a *App) Usage(ctx context.Context, o *store.Org) ([]Limit, error) {
	p := a.Cfg.PlanFor(o.Plan)
	list := []struct {
		name, unit, q string
		max           int64
	}{
		{"Channels", "", "SELECT count(*) FROM accounts WHERE org_id = ?", p.Channels},
		{"Members", "", "SELECT (SELECT count(*) FROM members WHERE org_id = ?1) + (SELECT count(*) FROM invites WHERE org_id = ?1 AND expires_at > unixepoch())", p.Members},
		{"Storage", "bytes", "SELECT coalesce(sum(size), 0) FROM media WHERE org_id = ?", mb(p.StorageMB)},
		{"Webhooks", "", "SELECT count(*) FROM webhooks WHERE org_id = ?", p.Webhooks},
		{"Feeds", "", "SELECT count(*) FROM feeds WHERE org_id = ?", p.Feeds},
		{"X posts this month", "", "SELECT coalesce(sum(n), 0) FROM usage WHERE org_id = ? AND kind = 'x' AND month = '" + month(o) + "'", p.X},
	}
	var out []Limit
	for _, l := range list {
		n, err := store.Int(ctx, a.DB, l.q, o.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, Limit{l.name, l.unit, n, l.max})
	}
	return out, nil
}

func mb(n int64) int64 {
	if n < 0 {
		return -1
	}
	return n << 20
}

func (a *App) CheckLimit(ctx context.Context, o *store.Org, name string, n int64) error {
	all, err := a.Usage(ctx, o)
	if err != nil {
		return err
	}
	for _, l := range all {
		if l.Name == name && l.Max >= 0 && l.Used+n > l.Max {
			max := fmt.Sprint(l.Max)
			if l.Unit == "bytes" {
				max = media.Human(l.Max)
			}
			hint := " Upgrade to Pro for more."
			if o.Plan == "pro" {
				hint = ""
			}
			return &Error{fmt.Sprintf("Your plan's limit is reached: %s (%s).%s", name, max, hint), 402}
		}
	}
	return nil
}

func Location(o *store.Org) *time.Location {
	if l, err := time.LoadLocation(o.Timezone); err == nil {
		return l
	}
	return time.UTC
}

func (a *App) Run(ctx context.Context) {
	a.recover(ctx)
	every := func(d time.Duration, name string, fn func(context.Context) error, now ...chan struct{}) {
		var wake chan struct{}
		if len(now) > 0 {
			wake = now[0]
		}
		a.running.Add(1)
		go func() {
			defer a.running.Done()
			t := time.NewTicker(d)
			defer t.Stop()
			for {
				if err := fn(ctx); err != nil && ctx.Err() == nil {
					slog.Error("background job failed", "job", name, "err", err)
				}
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				case <-wake:
				}
			}
		}()
	}
	every(5*time.Second, "webhooks", a.deliverDue, a.hookWake)
	every(time.Minute, "feeds", a.checkFeeds)
	every(5*time.Minute, "metrics", a.refreshMetrics)
	every(time.Hour, "tokens", a.refreshTokens)
	every(time.Hour, "cleanup", a.cleanup)
	t := time.NewTicker(3 * time.Second)
	defer t.Stop()
	for {
		if err := a.publishDue(ctx); err != nil && ctx.Err() == nil {
			slog.Error("scheduler failed", "err", err)
		}
		select {
		case <-ctx.Done():
			a.running.Wait()
			return
		case <-t.C:
		case <-a.wake:
		}
	}
}

func (a *App) Wake()      { poke(a.wake) }
func (a *App) wakeHooks() { poke(a.hookWake) }

func poke(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (a *App) cleanup(ctx context.Context) error {
	now := store.Now()
	for _, q := range []string{
		"DELETE FROM sessions WHERE expires_at < ?1", "DELETE FROM links WHERE expires_at < ?1", "DELETE FROM oauth_states WHERE expires_at < ?1",
		"DELETE FROM deliveries WHERE created_at < ?1 - 30*86400", "DELETE FROM invites WHERE expires_at < ?1 - 7*86400",
		"DELETE FROM stripe_events WHERE created_at < ?1 - 90*86400",
	} {
		if _, err := a.DB.ExecContext(ctx, q, now); err != nil {
			return err
		}
	}
	return nil
}

func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}
