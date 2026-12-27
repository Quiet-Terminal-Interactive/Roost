package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/kohanmathers/roost/internal/platform"
	"github.com/kohanmathers/roost/internal/store"
)

const maxAttempts = 5

func (a *App) recover(ctx context.Context) {
	if _, err := a.DB.ExecContext(ctx, `UPDATE targets SET status = 'failed', error = 'The server restarted while this was being sent. Check the channel before retrying, because it may already be live.' WHERE status = 'publishing'`); err != nil {
		slog.Error("recovery failed", "err", err)
	}
}

func (a *App) publishDue(ctx context.Context) error {
	now := store.Now()
	if _, err := a.DB.ExecContext(ctx, "UPDATE posts SET status = 'publishing' WHERE status = 'scheduled' AND scheduled_at <= ?", now); err != nil {
		return err
	}
	due, err := store.All[store.Target](ctx, a.DB, "WHERE status = 'pending' AND next_at <= ? AND post_id IN (SELECT id FROM posts WHERE status = 'publishing') ORDER BY id LIMIT 50", now)
	if err != nil {
		return err
	}
	for _, t := range due {
		select {
		case a.slots <- struct{}{}:
		default:
			return a.settle(ctx)
		}
		n, err := store.Exec(ctx, a.DB, "UPDATE targets SET status = 'publishing', attempts = attempts + 1 WHERE id = ? AND status = 'pending'", t.ID)
		if err != nil || n == 0 {
			<-a.slots
			if err != nil {
				return err
			}
			continue
		}
		t.Attempts++
		a.running.Add(1)
		go func() {
			defer func() { <-a.slots; a.running.Done(); a.Wake() }()
			tctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Minute)
			defer cancel()
			a.publishTarget(tctx, t)
		}()
	}
	return a.settle(ctx)
}

func (a *App) publishTarget(ctx context.Context, t store.Target) {
	res, err := func() (res platform.Result, err error) {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("publisher panicked", "target", t.ID, "panic", r)
				err = errors.New("internal error while publishing")
			}
		}()
		return a.send(ctx, t)
	}()
	ctx = context.WithoutCancel(ctx)
	now := store.Now()
	if err == nil {
		if _, err := a.DB.ExecContext(ctx, "UPDATE targets SET status = 'published', remote_id = ?, url = ?, error = ?, published_at = ? WHERE id = ?", res.ID, res.URL, res.Warning, now, t.ID); err != nil {
			slog.Error("could not record a published post", "target", t.ID, "err", err)
		}
		return
	}
	var pe *platform.Error
	if errors.As(err, &pe) && pe.Retryable && t.Attempts < maxAttempts {
		wait := max(time.Duration(1<<t.Attempts)*30*time.Second, min(pe.After, time.Hour))
		a.DB.ExecContext(ctx, "UPDATE targets SET status = 'pending', next_at = ?, error = ? WHERE id = ?", now+int64(wait.Seconds()), "Trying again soon: "+err.Error(), t.ID)
		return
	}
	if errors.As(err, &pe) && pe.Auth {
		a.DB.ExecContext(ctx, "UPDATE accounts SET error = ? WHERE id = ?", "Reconnect this channel: "+pe.Message, t.AccountID)
	}
	slog.Warn("post failed", "target", t.ID, "attempt", t.Attempts, "err", err)
	a.DB.ExecContext(ctx, "UPDATE targets SET status = 'failed', error = ? WHERE id = ?", err.Error(), t.ID)
}

func (a *App) send(ctx context.Context, t store.Target) (platform.Result, error) {
	var none platform.Result
	posts, err := a.Posts(ctx, "WHERE id = ?", t.PostID)
	if err != nil {
		return none, err
	}
	if len(posts) == 0 {
		return none, errors.New("the post was deleted")
	}
	post := posts[0]
	acc, err := store.One[store.Account](ctx, a.DB, "WHERE id = ?", t.AccountID)
	if err != nil {
		return none, errors.New("the channel was removed")
	}
	if !acc.Enabled {
		return none, errors.New("the channel is paused")
	}
	p, ok := platform.Get(acc.Platform)
	if !ok {
		return none, errors.New("this platform is not supported any more")
	}
	org, err := store.One[store.Org](ctx, a.DB, "WHERE id = ?", acc.OrgID)
	if err != nil {
		return none, err
	}
	creds, err := a.Creds(ctx, acc.ID)
	if err != nil {
		return none, err
	}
	pp := &platform.Post{Text: orText(t.Body, post.Body), Options: FullTarget{Target: t}.Opts(), Key: fmt.Sprintf("roost-%d-%d", t.ID, post.CreatedAt)}
	for _, m := range post.Media {
		pp.Media = append(pp.Media, a.platformMedia(m))
	}
	if bad := platform.Check(p.Info(), acc.MaxChars, pp); len(bad) > 0 {
		return none, errors.New(bad[0])
	}
	env, err := a.channelEnv(ctx, &acc, creds)
	if err != nil {
		return none, err
	}
	parts, mon := 0, month(&org)
	if acc.Platform == "x" && creds.Get(ownAppKey) == "" {
		parts = len(platform.Parts(p.Info(), pp.Text))
		limit := a.Cfg.PlanFor(org.Plan).X
		ok, err := a.reserve(ctx, org.ID, mon, "x", parts, limit)
		if err != nil {
			return none, err
		}
		if !ok {
			hint := "Upgrade to Pro, or connect"
			if org.Plan == "pro" {
				hint = "Connect"
			}
			return none, &Error{fmt.Sprintf("Your plan includes %d X posts a month and this would go over. %s X with your own developer app for no limit.", limit, hint), 402}
		}
	}
	res, err := p.Publish(ctx, env, creds, pp)
	if err != nil && parts > 0 {
		if _, e := a.DB.ExecContext(context.WithoutCancel(ctx), "UPDATE usage SET n = max(0, n - ?) WHERE org_id = ? AND month = ? AND kind = 'x'", parts, org.ID, mon); e != nil {
			slog.Error("could not give back X posts", "org", org.ID, "err", e)
		}
	}
	if err == nil && acc.Error != "" {
		a.DB.ExecContext(ctx, "UPDATE accounts SET error = '' WHERE id = ?", acc.ID)
	}
	return res, err
}

func (a *App) settle(ctx context.Context) error {
	posts, err := store.All[store.Post](ctx, a.DB, "WHERE status = 'publishing' AND NOT EXISTS (SELECT 1 FROM targets WHERE post_id = posts.id AND status IN ('pending', 'publishing'))")
	if err != nil {
		return err
	}
	for _, p := range posts {
		ok, err := store.Int(ctx, a.DB, "SELECT count(*) FROM targets WHERE post_id = ? AND status = 'published'", p.ID)
		if err != nil {
			return err
		}
		bad, err := store.Int(ctx, a.DB, "SELECT count(*) FROM targets WHERE post_id = ? AND status = 'failed'", p.ID)
		if err != nil {
			return err
		}
		status, event := "published", "post.published"
		if ok == 0 {
			status, event = "failed", "post.failed"
		} else if bad > 0 {
			status, event = "partial", "post.partial"
		}
		org, err := store.One[store.Org](ctx, a.DB, "WHERE id = ?", p.OrgID)
		if err != nil {
			return err
		}
		err = a.DB.Tx(ctx, func(tx *sql.Tx) error {
			n, err := store.Exec(ctx, tx, "UPDATE posts SET status = ?, published_at = ?, recur = '', updated_at = ? WHERE id = ? AND status = 'publishing'", status, store.Now(), store.Now(), p.ID)
			if err != nil || n == 0 || p.Recur == "" {
				return err
			}
			return a.repeat(ctx, tx, &org, p)
		})
		if err != nil {
			return err
		}
		a.Fire(ctx, &org, event, p.ID)
	}
	return nil
}

func (a *App) repeat(ctx context.Context, tx *sql.Tx, o *store.Org, p store.Post) error {
	next := nextRepeat(p.Recur, time.Unix(p.ScheduledAt, 0).In(Location(o)), p.RecurDay, time.Now())
	if next.IsZero() {
		return nil
	}
	c := p
	c.Status, c.ScheduledAt, c.PublishedAt, c.CreatedAt, c.UpdatedAt = "scheduled", next.Unix(), 0, store.Now(), store.Now()
	if err := store.Insert(ctx, tx, &c); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO targets (post_id, account_id, body, options) SELECT ?, account_id, body, options FROM targets WHERE post_id = ?", c.ID, p.ID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "INSERT INTO post_media (post_id, media_id, pos) SELECT ?, media_id, pos FROM post_media WHERE post_id = ?", c.ID, p.ID)
	return err
}

func (a *App) Creds(ctx context.Context, id int64) (*platform.Creds, error) {
	l, _ := a.locks.LoadOrStore(id, &sync.Mutex{})
	l.(*sync.Mutex).Lock()
	defer l.(*sync.Mutex).Unlock()
	acc, err := store.One[store.Account](ctx, a.DB, "WHERE id = ?", id)
	if err != nil {
		return nil, notFound(err)
	}
	plain, err := a.Box.Open(acc.Creds)
	if err != nil {
		return nil, err
	}
	c := &platform.Creds{}
	if err := json.Unmarshal([]byte(plain), c); err != nil {
		return nil, err
	}
	p, ok := platform.Get(acc.Platform)
	if !ok {
		return nil, errors.New("this platform is not supported any more")
	}
	r, can := p.(platform.Refresher)
	early := max(p.Info().RefreshBefore, 10*time.Minute)
	left := time.Until(time.Unix(c.Expires, 0))
	if !can || c.Expires == 0 || left > early {
		return c, nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	old := *c
	env, err := a.channelEnv(ctx, &acc, c)
	if err == nil {
		err = r.RefreshToken(ctx, env, c)
	}
	if err != nil {
		var pe *platform.Error
		if left > time.Minute && !(errors.As(err, &pe) && pe.Auth) {
			return &old, nil
		}
		if errors.As(err, &pe) && (pe.Auth || (pe.Status >= 400 && pe.Status < 500 && !pe.Retryable)) {
			a.DB.ExecContext(ctx, "UPDATE accounts SET error = ? WHERE id = ?", "Reconnect this channel: "+pe.Message, id)
		}
		return nil, fmt.Errorf("renewing access: %w", err)
	}
	b, _ := json.Marshal(c)
	if _, err := a.DB.ExecContext(ctx, "UPDATE accounts SET creds = ?, expires_at = ? WHERE id = ?", a.Box.Seal(string(b)), c.Expires, id); err != nil {
		return nil, err
	}
	return c, nil
}

func (a *App) refreshTokens(ctx context.Context) error {
	accs, err := store.All[store.Account](ctx, a.DB, "WHERE enabled = 1 AND error = '' AND expires_at > 0 AND expires_at < ?", store.Now()+30*86400)
	if err != nil {
		return err
	}
	for _, acc := range accs {
		if p, ok := platform.Get(acc.Platform); ok && (p.Info().RefreshBefore > 0 || acc.ExpiresAt < store.Now()-7*86400) {
			if _, err := a.Creds(ctx, acc.ID); err != nil {
				slog.Warn("token refresh failed", "account", acc.ID, "platform", acc.Platform, "err", err)
			}
		}
	}
	return nil
}

func (a *App) SaveAccounts(ctx context.Context, o *store.Org, pid string, list []platform.Account) (int, error) {
	n := 0
	for _, x := range list {
		b, _ := json.Marshal(x.Creds)
		acc := store.Account{OrgID: o.ID, Platform: pid, RemoteID: x.RemoteID, Name: orText(x.Name, orText(x.Handle, pid)), Handle: x.Handle, Avatar: x.Avatar, URL: x.URL,
			Creds: a.Box.Seal(string(b)), MaxChars: x.MaxChars, ExpiresAt: x.Creds.Expires, Enabled: true, CreatedAt: store.Now()}
		k, err := store.Exec(ctx, a.DB, "UPDATE accounts SET name = ?, handle = ?, avatar = ?, url = ?, creds = ?, max_chars = ?, expires_at = ?, enabled = 1, error = '' WHERE org_id = ? AND platform = ? AND remote_id = ?",
			acc.Name, acc.Handle, acc.Avatar, acc.URL, acc.Creds, acc.MaxChars, acc.ExpiresAt, o.ID, pid, acc.RemoteID)
		if err != nil {
			return n, err
		}
		if k == 0 {
			if err := a.CheckLimit(ctx, o, "Channels", 1); err != nil {
				return n, err
			}
			if err := store.Insert(ctx, a.DB, &acc); err != nil {
				return n, err
			}
		}
		n++
	}
	return n, nil
}

func (a *App) DeleteAccount(ctx context.Context, org, id int64) error {
	return a.DB.Tx(ctx, func(tx *sql.Tx) error {
		n, err := store.Exec(ctx, tx, "DELETE FROM accounts WHERE id = ? AND org_id = ?", id, org)
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrNotFound
		}
		feeds, err := store.All[store.Feed](ctx, tx, "WHERE org_id = ?", org)
		if err != nil {
			return err
		}
		for _, f := range feeds {
			ids := []int64{}
			json.Unmarshal([]byte(f.Accounts), &ids)
			if !slices.Contains(ids, id) {
				continue
			}
			b, _ := json.Marshal(slices.DeleteFunc(ids, func(x int64) bool { return x == id }))
			if _, err := tx.ExecContext(ctx, "UPDATE feeds SET accounts = ? WHERE id = ?", string(b), f.ID); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, "UPDATE webhooks SET account_id = -1, enabled = 0 WHERE org_id = ? AND account_id = ?", org, id)
		return err
	})
}

func (a *App) refreshMetrics(ctx context.Context) error {
	now := store.Now()
	ts, err := store.All[store.Target](ctx, a.DB, `WHERE status = 'published' AND remote_id <> '' AND (
		(published_at > ?1 - 2*86400 AND metrics_at < ?1 - 3600) OR (published_at > ?1 - 30*86400 AND metrics_at < ?1 - 43200))
		ORDER BY metrics_at LIMIT 200`, now)
	if err != nil {
		return err
	}
	for _, t := range ts {
		if ctx.Err() != nil {
			return nil
		}
		if _, err := a.DB.ExecContext(ctx, "UPDATE targets SET metrics_at = ? WHERE id = ?", now, t.ID); err != nil {
			return err
		}
		acc, err := store.One[store.Account](ctx, a.DB, "WHERE id = ?", t.AccountID)
		if err != nil || !acc.Enabled || acc.Error != "" {
			continue
		}
		p, _ := platform.Get(acc.Platform)
		mp, ok := p.(platform.Metricser)
		if !ok {
			continue
		}
		c, err := a.Creds(ctx, acc.ID)
		if err != nil {
			continue
		}
		env, err := a.channelEnv(ctx, &acc, c)
		if err != nil {
			continue
		}
		mctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		m, err := mp.Metrics(mctx, env, c, t.RemoteID)
		cancel()
		if err != nil {
			if !errors.Is(err, platform.ErrNoMetrics) {
				slog.Debug("metrics failed", "target", t.ID, "err", err)
			}
			continue
		}
		if err := a.saveMetrics(ctx, t.ID, m); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) saveMetrics(ctx context.Context, id int64, m platform.Metrics) error {
	return a.DB.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE targets SET likes = ?, comments = ?, shares = ?, views = ? WHERE id = ?", m.Likes, m.Comments, m.Shares, m.Views, id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO metrics_daily (target_id, day, likes, comments, shares, views) VALUES (?, date('now'), ?, ?, ?, ?)
			ON CONFLICT (target_id, day) DO UPDATE SET likes = excluded.likes, comments = excluded.comments, shares = excluded.shares, views = excluded.views`, id, m.Likes, m.Comments, m.Shares, m.Views)
		return err
	})
}
