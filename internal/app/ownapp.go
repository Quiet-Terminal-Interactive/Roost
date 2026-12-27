package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/kohanmathers/roost/internal/config"
	"github.com/kohanmathers/roost/internal/platform"
	"github.com/kohanmathers/roost/internal/store"
)

const ownAppKey = "own_app"

func CanBringApp(id string) bool { return id == "x" }

func (a *App) OrgApp(ctx context.Context, org int64, id string) (config.App, error) {
	var c config.App
	var data string
	err := a.DB.QueryRowContext(ctx, "SELECT data FROM org_apps WHERE org_id = ? AND platform = ?", org, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	plain, err := a.Box.Open(data)
	if err != nil {
		return c, err
	}
	return c, json.Unmarshal([]byte(plain), &c)
}

func (a *App) SetOrgApp(ctx context.Context, org int64, id string, c config.App) error {
	if c.ClientID == "" {
		_, err := a.DB.ExecContext(ctx, "DELETE FROM org_apps WHERE org_id = ? AND platform = ?", org, id)
		return err
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	_, err = a.DB.ExecContext(ctx, "INSERT INTO org_apps (org_id, platform, data) VALUES (?, ?, ?) ON CONFLICT (org_id, platform) DO UPDATE SET data = excluded.data", org, id, a.Box.Seal(string(b)))
	return err
}

func (a *App) withApp(id string, c config.App) *platform.Env {
	e := *a.Env
	e.App = func(p string) config.App {
		if p == id {
			return c
		}
		return a.PlatformApp(p)
	}
	return &e
}

func (a *App) ConnectEnv(ctx context.Context, org int64, id string) (*platform.Env, string, error) {
	c, err := a.OrgApp(ctx, org, id)
	if err != nil || c.ClientID == "" {
		return a.Env, "", err
	}
	return a.withApp(id, c), c.ClientID, nil
}

func MarkOwnApp(list []platform.Account, client string) {
	if client == "" {
		return
	}
	for i := range list {
		list[i].Creds.Set(ownAppKey, client)
	}
}

func (a *App) channelEnv(ctx context.Context, acc *store.Account, c *platform.Creds) (*platform.Env, error) {
	client := c.Get(ownAppKey)
	if client == "" {
		return a.Env, nil
	}
	own, err := a.OrgApp(ctx, acc.OrgID, acc.Platform)
	if err != nil {
		return nil, err
	}
	if own.ClientID != client {
		return nil, &platform.Error{Auth: true, Message: "the developer app it was connected with was changed or removed"}
	}
	return a.withApp(acc.Platform, own), nil
}

func (a *App) reserve(ctx context.Context, org int64, month, kind string, n int, max int64) (bool, error) {
	if max < 0 {
		max = 1 << 60
	}
	k, err := store.Exec(ctx, a.DB, `INSERT INTO usage (org_id, month, kind, n) SELECT ?1, ?2, ?3, ?4 WHERE ?4 <= ?5
		ON CONFLICT (org_id, month, kind) DO UPDATE SET n = usage.n + excluded.n WHERE usage.n + excluded.n <= ?5`, org, month, kind, n, max)
	return k > 0, err
}

type XQuota struct {
	Limit    int64            `json:"limit"`
	Now      string           `json:"now"`
	Next     string           `json:"next"`
	Taken    map[string]int64 `json:"taken"`
	Channels []int64          `json:"channels"`
}

func (a *App) XQuota(ctx context.Context, o *store.Org, accs []store.Account, editing int64) (*XQuota, error) {
	q := &XQuota{Limit: a.Cfg.PlanFor(o.Plan).X, Taken: map[string]int64{}}
	if q.Limit < 0 {
		return nil, nil
	}
	shared := map[int64]bool{}
	for _, acc := range accs {
		if acc.Platform != "x" {
			continue
		}
		plain, err := a.Box.Open(acc.Creds)
		if err != nil {
			return nil, err
		}
		var c platform.Creds
		if err := json.Unmarshal([]byte(plain), &c); err != nil {
			return nil, err
		}
		if c.Get(ownAppKey) == "" {
			shared[acc.ID] = true
			q.Channels = append(q.Channels, acc.ID)
		}
	}
	if len(shared) == 0 {
		return nil, nil
	}
	loc := Location(o)
	now := time.Now().In(loc)
	const layout = "2006-01"
	q.Now, q.Next = now.Format(layout), now.Format(layout)
	if at, err := a.NextSlot(ctx, o); err == nil {
		q.Next = time.Unix(at, 0).In(loc).Format(layout)
	}
	used, err := store.Int(ctx, a.DB, "SELECT coalesce(sum(n), 0) FROM usage WHERE org_id = ? AND kind = 'x' AND month = ?", o.ID, month(o))
	if err != nil {
		return nil, err
	}
	q.Taken[q.Now] = used
	posts, err := a.Posts(ctx, "WHERE org_id = ? AND id <> ? AND status IN ('scheduled', 'publishing') AND id IN (SELECT post_id FROM targets JOIN accounts ON accounts.id = account_id WHERE platform = 'x')", o.ID, editing)
	if err != nil {
		return nil, err
	}
	x, _ := platform.Get("x")
	for _, p := range posts {
		var n int64
		for _, t := range p.Targets {
			if shared[t.AccountID] && t.Status == "pending" {
				n += int64(len(platform.Parts(x.Info(), orText(t.Body, p.Body))))
			}
		}
		at := time.Unix(p.ScheduledAt, 0).In(loc)
		if at.Before(now) {
			at = now
		}
		q.Taken[at.Format(layout)] += n
		for end := now.AddDate(1, 0, 0); p.Recur != "" && at.Before(end); {
			if at = nextRepeat(p.Recur, at, p.RecurDay, at); at.IsZero() {
				break
			}
			q.Taken[at.Format(layout)] += n
		}
	}
	return q, nil
}
