package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kohanmathers/roost/internal/media"
	"github.com/kohanmathers/roost/internal/platform"
	"github.com/kohanmathers/roost/internal/store"
)

var Events = [][2]string{
	{"post.published", "Published everywhere"}, {"post.partial", "Published on some channels"}, {"post.failed", "Failed on every channel"}, {"post.scheduled", "Scheduled or queued"},
}

type PostJSON struct {
	ID          int64         `json:"id"`
	Status      string        `json:"status"`
	Text        string        `json:"text"`
	ScheduledAt *time.Time    `json:"scheduled_at"`
	PublishedAt *time.Time    `json:"published_at"`
	Repeat      string        `json:"repeat,omitempty"`
	Author      string        `json:"author,omitempty"`
	Channels    []ChannelJSON `json:"channels"`
	Media       []MediaJSON   `json:"media"`
}

type ChannelJSON struct {
	ID       int64  `json:"id"`
	Platform string `json:"platform"`
	Name     string `json:"name"`
	Handle   string `json:"handle,omitempty"`
	Text     string `json:"text,omitempty"`
	Status   string `json:"status,omitempty"`
	URL      string `json:"url,omitempty"`
	Error    string `json:"error,omitempty"`
	Likes    int64  `json:"likes"`
	Comments int64  `json:"comments"`
	Shares   int64  `json:"shares"`
	Views    int64  `json:"views"`
}

type MediaJSON struct {
	ID    int64  `json:"id"`
	URL   string `json:"url"`
	Thumb string `json:"thumb,omitempty"`
	Type  string `json:"type"`
	Name  string `json:"name"`
	Size  string `json:"size,omitempty"`
	Alt   string `json:"alt"`

	Duration float64 `json:"duration,omitempty"`
}

func (a *App) MediaJSON(m store.Media) MediaJSON {
	j := MediaJSON{ID: m.ID, URL: a.FileURL(m.Key), Type: m.Mime, Name: m.Name, Alt: m.Alt, Size: media.Human(m.Size), Duration: m.Duration}
	if m.Thumb != "" {
		j.Thumb = a.FileURL(m.Thumb)
	}
	return j
}

func (a *App) JSON(p *Full) PostJSON {
	at := func(n int64) *time.Time {
		if n == 0 {
			return nil
		}
		t := time.Unix(n, 0).UTC()
		return &t
	}
	j := PostJSON{ID: p.ID, Status: p.Status, Text: p.Body, ScheduledAt: at(p.ScheduledAt), PublishedAt: at(p.PublishedAt), Repeat: p.Recur, Author: p.Author, Channels: []ChannelJSON{}, Media: []MediaJSON{}}
	for _, t := range p.Targets {
		j.Channels = append(j.Channels, ChannelJSON{t.AccountID, t.Account.Platform, t.Account.Name, t.Account.Handle, t.Body, t.Status, t.URL, t.Error, t.Likes, t.Comments, t.Shares, t.Views})
	}
	for _, m := range p.Media {
		j.Media = append(j.Media, a.MediaJSON(m))
	}
	return j
}

func (a *App) Fire(ctx context.Context, o *store.Org, event string, post int64) {
	ctx = context.WithoutCancel(ctx)
	err := func() error {
		hooks, err := store.All[store.Webhook](ctx, a.DB, "WHERE org_id = ? AND enabled = 1", o.ID)
		if err != nil || len(hooks) == 0 {
			return err
		}
		p, err := a.Post(ctx, o.ID, post)
		if err != nil {
			return err
		}
		for _, h := range hooks {
			if !slices.Contains(strings.Split(h.Events, ","), event) {
				continue
			}
			if h.AccountID != 0 && !slices.ContainsFunc(p.Targets, func(t FullTarget) bool { return t.AccountID == h.AccountID }) {
				continue
			}
			if _, err := a.enqueue(ctx, o, h, event, p, 0); err != nil {
				return err
			}
		}
		a.wakeHooks()
		return nil
	}()
	if err != nil {
		slog.Error("queueing webhooks failed", "event", event, "post", post, "err", err)
	}
}

func (a *App) enqueue(ctx context.Context, o *store.Org, h store.Webhook, event string, p *Full, sendAt int64) (store.Delivery, error) {
	b, err := json.Marshal(a.payload(o, h, event, p))
	if err != nil {
		return store.Delivery{}, err
	}
	d := store.Delivery{WebhookID: h.ID, Event: event, Payload: string(b), Status: "pending", CreatedAt: store.Now(), NextAt: sendAt}
	return d, store.Insert(ctx, a.DB, &d)
}

const defaultTemplate = "{text}\n\n{links}"

var roleMention = regexp.MustCompile(`<@&(\d+)>`)

func templateRoles(tpl string) []string {
	roles := []string{}
	for _, m := range roleMention.FindAllStringSubmatch(tpl, -1) {
		if !slices.Contains(roles, m[1]) {
			roles = append(roles, m[1])
		}
	}
	return roles
}

func (a *App) payload(o *store.Org, h store.Webhook, event string, p *Full) any {
	j := a.JSON(p)
	if h.Kind == "json" {
		return map[string]any{"event": event, "sent_at": time.Now().UTC(), "organisation": map[string]string{"slug": o.Slug, "name": o.Name}, "post": j}
	}
	esc := func(s string) string { return s }
	link := func(name, u string) string { return "[" + name + "](" + u + ")" }
	limit := 1900
	if h.Kind == "slack" {
		esc = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace
		link = func(name, u string) string { return "<" + u + "|" + name + ">" }
		limit = 3500
	}
	var links, errs []string
	first := ""
	for _, t := range p.Targets {
		name := t.Account.Platform
		if pr, ok := platform.Get(name); ok {
			name = pr.Info().Name
		}
		if t.URL != "" {
			links = append(links, link(name, t.URL))
			if first == "" {
				first = t.URL
			}
		}
		if t.Status == "failed" {
			errs = append(errs, name+": "+t.Error)
		}
	}
	tpl := orText(h.Template, defaultTemplate)
	switch event {
	case "post.failed", "post.partial":
		tpl += "\n{errors}"
	case "post.scheduled":
		if h.Template == "" {
			tpl = "Scheduled for {time}\n\n{text}"
		}
	}
	when := time.Unix(p.ScheduledAt, 0).In(Location(o)).Format("Mon 2 Jan 2006 15:04 MST")
	fill := func(text string) string {
		return strings.TrimSpace(strings.NewReplacer("{text}", text, "{links}", strings.Join(links, " · "), "{url}", first, "{errors}", esc(strings.Join(errs, "\n")), "{status}", p.Status, "{time}", when, "{author}", esc(p.Author)).Replace(tpl))
	}
	body := fill(esc(p.Body))
	if over := len([]rune(body)) - limit; over > 0 {
		body = platform.Clip(fill(esc(platform.Clip(p.Body, max(1, len([]rune(p.Body))-over-1)))), limit)
	}
	var img string
	for _, m := range p.Media {
		if strings.HasPrefix(m.Mime, "image/") {
			img = a.FileURL(m.Key)
			if h.Kind == "slack" && m.Mime == "image/webp" && m.JPEG != "" {
				img = a.FileURL(m.JPEG)
			}
			break
		}
	}
	if h.Kind == "slack" {
		blocks := []any{map[string]any{"type": "section", "text": map[string]string{"type": "mrkdwn", "text": platform.Clip(orText(body, "New post"), 2900)}}}
		if img != "" {
			blocks = append(blocks, map[string]string{"type": "image", "image_url": img, "alt_text": "Attached image"})
		}
		return map[string]any{"text": platform.Clip(orText(body, "New post"), 300), "blocks": blocks}
	}
	out := map[string]any{"content": orText(body, "New post"), "username": o.Name, "allowed_mentions": map[string]any{"parse": []string{}, "roles": templateRoles(h.Template)}}
	if strings.Contains(strings.ToLower(o.Name), "discord") || strings.Contains(strings.ToLower(o.Name), "clyde") {
		delete(out, "username")
	}
	if img != "" {
		out["embeds"] = []any{map[string]any{"image": map[string]string{"url": img}}}
	}
	return out
}

func (a *App) TestWebhook(ctx context.Context, o *store.Org, h store.Webhook) error {
	now := store.Now()
	p := &Full{Post: store.Post{Body: "This is a test from " + a.Cfg.Name + ".", Status: "published", ScheduledAt: now, PublishedAt: now},
		Targets: []FullTarget{{Target: store.Target{Status: "published", URL: a.Cfg.URL}, Account: store.Account{Platform: "bluesky", Name: "Example channel"}}}}
	d, err := a.enqueue(ctx, o, h, "post.published", p, now+120)
	if err != nil {
		return err
	}
	d.Attempts = 5
	a.deliver(ctx, d)
	return nil
}

func (a *App) deliverDue(ctx context.Context) error {
	rows, err := a.DB.QueryContext(ctx, "SELECT DISTINCT webhook_id FROM deliveries WHERE status = 'pending' AND next_at <= ?", store.Now())
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		if _, busy := a.hooksBusy.LoadOrStore(id, true); busy {
			continue
		}
		a.running.Go(func() {
			defer a.hooksBusy.Delete(id)
			a.hookSlots <- struct{}{}
			defer func() { <-a.hookSlots }()
			if err := a.deliverTo(ctx, id); err != nil && ctx.Err() == nil {
				slog.Error("delivering webhooks failed", "webhook", id, "err", err)
			}
		})
	}
	return rows.Err()
}

func (a *App) deliverTo(ctx context.Context, webhook int64) error {
	ds, err := store.All[store.Delivery](ctx, a.DB, "WHERE webhook_id = ? AND status = 'pending' AND next_at <= ? ORDER BY id LIMIT 20", webhook, store.Now())
	if err != nil {
		return err
	}
	for _, d := range ds {
		if ctx.Err() != nil {
			return nil
		}
		now := store.Now()
		n, err := store.Exec(ctx, a.DB, "UPDATE deliveries SET next_at = ?, attempts = attempts + 1 WHERE id = ? AND status = 'pending' AND next_at <= ?", now+120, d.ID, now)
		if err != nil {
			return err
		}
		if n == 1 {
			a.deliver(ctx, d)
		}
	}
	return nil
}

func (a *App) deliver(ctx context.Context, d store.Delivery) {
	h, err := store.One[store.Webhook](ctx, a.DB, "WHERE id = ?", d.WebhookID)
	if err != nil {
		return
	}
	d.Attempts++
	code, after, err := a.sendHook(ctx, h, d)
	status, msg, next := "delivered", "", int64(0)
	if err != nil {
		status, msg = "failed", err.Error()
		if d.Attempts < 6 {
			status, next = "pending", store.Now()+max(int64(30)<<(2*(d.Attempts-1)), after)
		}
	}
	if _, err := a.DB.ExecContext(ctx, "UPDATE deliveries SET status = ?, code = ?, error = ?, next_at = ? WHERE id = ?", status, code, msg, next, d.ID); err != nil {
		slog.Error("could not record a webhook delivery", "delivery", d.ID, "err", err)
	}
}

func (a *App) sendHook(ctx context.Context, h store.Webhook, d store.Delivery) (int, int64, error) {
	u, err := a.Box.Open(h.URL)
	if err != nil {
		return 0, 0, err
	}
	key, err := a.Box.Open(h.Secret)
	if err != nil {
		return 0, 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	body := []byte(d.Payload)
	req, err := http.NewRequestWithContext(ctx, "POST", u, bytes.NewReader(body))
	if err != nil {
		return 0, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Roost-Webhook/1")
	if h.Kind == "json" {
		ts := strconv.FormatInt(store.Now(), 10)
		req.Header.Set("X-Roost-Event", d.Event)
		req.Header.Set("X-Roost-Delivery", strconv.FormatInt(d.ID, 10))
		req.Header.Set("X-Roost-Timestamp", ts)
		req.Header.Set("X-Roost-Signature", "sha256="+Signature(key, ts, body))
	}
	res, err := a.HTTP.Do(req)
	if err != nil {
		return 0, 0, fmt.Errorf("could not connect: %w", unwrapURL(err))
	}
	defer res.Body.Close()
	io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	if res.StatusCode >= 300 {
		after, _ := strconv.ParseInt(res.Header.Get("Retry-After"), 10, 64)
		return res.StatusCode, min(after, 3600), fmt.Errorf("the endpoint answered %d", res.StatusCode)
	}
	return res.StatusCode, 0, nil
}
