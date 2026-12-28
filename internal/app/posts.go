package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kohanmathers/roost/internal/platform"
	"github.com/kohanmathers/roost/internal/store"
)

type PostInput struct {
	Text     string        `json:"text"`
	Targets  []TargetInput `json:"targets"`
	Channels []int64       `json:"channels"`
	Media    []int64       `json:"media"`
	Action   string        `json:"action"`
	At       string        `json:"at"`
	Repeat   string        `json:"repeat"`
	Source   string        `json:"-"`
}

type TargetInput struct {
	Channel int64             `json:"channel"`
	Text    string            `json:"text"`
	Options map[string]string `json:"options"`
}

var repeats = []string{"", "daily", "weekdays", "weekly", "monthly"}

type Full struct {
	store.Post
	Targets []FullTarget
	Media   []store.Media
	Author  string
}

type FullTarget struct {
	store.Target
	Account store.Account
}

func (t FullTarget) Opts() map[string]string {
	m := map[string]string{}
	json.Unmarshal([]byte(t.Options), &m)
	return m
}

func ParseTime(o *store.Org, s string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	for _, f := range []string{"2006-01-02T15:04", "2006-01-02T15:04:05", "2006-01-02 15:04"} {
		if t, err := time.ParseInLocation(f, s, Location(o)); err == nil {
			return t, nil
		}
	}
	return time.Time{}, Fail("%q is not a valid date and time", s)
}

func (a *App) platformMedia(m store.Media) *platform.Media {
	pm := &platform.Media{Path: a.Media.Path(m.Key), Name: m.Name, Mime: m.Mime, Alt: m.Alt, Size: m.Size, Width: m.Width, Height: m.Height, Duration: m.Duration, URL: a.FileURL(m.Key), JPEGURL: a.FileURL(m.Key)}
	if m.JPEG != "" {
		pm.JPEGURL = a.FileURL(m.JPEG)
	}
	if m.Thumb != "" {
		pm.ThumbURL = a.FileURL(m.Thumb)
	}
	pm.Shrink = func(max int) ([]byte, int, int, error) { return a.Media.Shrink(m.Key, max) }
	return pm
}

func (a *App) FileURL(name string) string { return a.Cfg.URL + "/media/" + name }

func (a *App) SavePost(ctx context.Context, o *store.Org, user *store.User, id int64, in PostInput) (*Full, error) {
	in.Text = strings.TrimSpace(strings.ReplaceAll(in.Text, "\r\n", "\n"))
	if utf8.RuneCountInString(in.Text) > 200000 {
		return nil, Fail("The text is too long")
	}
	if in.Action == "" {
		in.Action = "draft"
	}
	if !slices.Contains([]string{"draft", "schedule", "queue", "now"}, in.Action) {
		return nil, Fail("Unknown action %q", in.Action)
	}
	if !slices.Contains(repeats, in.Repeat) {
		return nil, Fail("Unknown repeat %q", in.Repeat)
	}
	for _, c := range in.Channels {
		if !slices.ContainsFunc(in.Targets, func(t TargetInput) bool { return t.Channel == c }) {
			in.Targets = append(in.Targets, TargetInput{Channel: c})
		}
	}
	if in.Action != "draft" && user != nil && !user.Verified {
		return nil, &Error{"Confirm your email address before publishing. You can resend the link from Account settings.", 403}
	}

	var files []store.Media
	var pm []*platform.Media
	if len(in.Media) > 50 {
		return nil, Fail("Too many attachments")
	}
	for _, mid := range in.Media {
		m, err := store.One[store.Media](ctx, a.DB, "WHERE id = ? AND org_id = ?", mid, o.ID)
		if err != nil {
			return nil, Fail("Attachment %d was not found", mid)
		}
		files, pm = append(files, m), append(pm, a.platformMedia(m))
	}

	var targets []store.Target
	var problems []string
	seen := map[int64]bool{}
	for _, t := range in.Targets {
		if seen[t.Channel] {
			continue
		}
		seen[t.Channel] = true
		acc, err := store.One[store.Account](ctx, a.DB, "WHERE id = ? AND org_id = ?", t.Channel, o.ID)
		if err != nil {
			return nil, Fail("Channel %d was not found", t.Channel)
		}
		p, ok := platform.Get(acc.Platform)
		if !ok {
			return nil, Fail("%s is not supported any more", acc.Platform)
		}
		t.Text = strings.TrimSpace(strings.ReplaceAll(t.Text, "\r\n", "\n"))
		if t.Text == in.Text {
			t.Text = ""
		}
		opts := map[string]string{}
		for _, f := range p.Info().Options {
			if v := strings.TrimSpace(t.Options[f.Name]); v != "" {
				opts[f.Name] = v
			}
		}
		if in.Action != "draft" {
			if !acc.Enabled {
				problems = append(problems, acc.Name+": the channel is paused")
			}
			for _, e := range platform.Check(p.Info(), acc.MaxChars, &platform.Post{Text: orText(t.Text, in.Text), Media: pm, Options: opts}) {
				problems = append(problems, fmt.Sprintf("%s (%s): %s", acc.Name, p.Info().Name, e))
			}
		}
		b, _ := json.Marshal(opts)
		targets = append(targets, store.Target{AccountID: acc.ID, Body: t.Text, Options: string(b), Status: "pending"})
	}
	if in.Action != "draft" && len(targets) == 0 {
		return nil, Fail("Pick at least one channel")
	}
	if len(problems) > 0 {
		return nil, Fail("%s", strings.Join(problems, "\n"))
	}
	if in.Action == "draft" && in.Text == "" && len(files) == 0 {
		return nil, Fail("The post is empty")
	}

	now := store.Now()
	p := store.Post{OrgID: o.ID, Body: in.Text, Status: "scheduled", Recur: in.Repeat, Source: orText(in.Source, "web"), CreatedAt: now, UpdatedAt: now}
	if user != nil {
		p.UserID = user.ID
	}
	switch in.Action {
	case "draft":
		p.Status = "draft"
		if in.At != "" {
			if t, err := ParseTime(o, in.At); err == nil {
				p.ScheduledAt = t.Unix()
			}
		}
	case "now":
		p.ScheduledAt = now
	case "schedule":
		t, err := ParseTime(o, in.At)
		if err != nil {
			return nil, err
		}
		if t.Unix() < now-120 {
			return nil, Fail("That time has already passed")
		}
		if t.After(time.Now().AddDate(3, 0, 0)) {
			return nil, Fail("Posts can be scheduled up to 3 years ahead")
		}
		p.ScheduledAt = t.Unix()
	}
	err := a.DB.Tx(ctx, func(tx *sql.Tx) error {
		if in.Action == "queue" {
			at, err := a.nextSlot(ctx, tx, o, id)
			if err != nil {
				return err
			}
			p.ScheduledAt = at
		}
		if p.ScheduledAt > 0 {
			p.RecurDay = time.Unix(p.ScheduledAt, 0).In(Location(o)).Day()
		}
		if id == 0 {
			if err := store.Insert(ctx, tx, &p); err != nil {
				return err
			}
		} else {
			p.ID = id
			n, err := store.Exec(ctx, tx, `UPDATE posts SET body = ?, status = ?, scheduled_at = ?, recur = ?, recur_day = ?, updated_at = ?
				WHERE id = ? AND org_id = ? AND status IN ('draft', 'scheduled')`, p.Body, p.Status, p.ScheduledAt, p.Recur, p.RecurDay, now, id, o.ID)
			if err != nil {
				return err
			}
			if n == 0 {
				return &Error{"That post can't be edited any more", 409}
			}
			for _, q := range []string{"DELETE FROM targets WHERE post_id = ?", "DELETE FROM post_media WHERE post_id = ?"} {
				if _, err := tx.ExecContext(ctx, q, id); err != nil {
					return err
				}
			}
		}
		for i := range targets {
			targets[i].PostID = p.ID
			if err := store.Insert(ctx, tx, &targets[i]); err != nil {
				return err
			}
		}
		for i, m := range files {
			if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO post_media (post_id, media_id, pos) VALUES (?, ?, ?)", p.ID, m.ID, i); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	a.Wake()
	if p.Status == "scheduled" && in.Action != "now" {
		a.Fire(ctx, o, "post.scheduled", p.ID)
	}
	return a.Post(ctx, o.ID, p.ID)
}

func orText(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (a *App) Post(ctx context.Context, org, id int64) (*Full, error) {
	all, err := a.Posts(ctx, "WHERE id = ? AND org_id = ?", id, org)
	if err != nil {
		return nil, err
	}
	if len(all) == 0 {
		return nil, ErrNotFound
	}
	return &all[0], nil
}

func (a *App) Posts(ctx context.Context, tail string, args ...any) ([]Full, error) {
	posts, err := store.All[store.Post](ctx, a.DB, tail, args...)
	if err != nil || len(posts) == 0 {
		return nil, err
	}
	out, idx := make([]Full, len(posts)), map[int64]int{}
	var ids, users []int64
	for i, p := range posts {
		out[i].Post, idx[p.ID] = p, i
		ids, users = append(ids, p.ID), append(users, p.UserID)
	}
	in, ia := store.In(ids)
	ts, err := store.All[store.Target](ctx, a.DB, "WHERE post_id IN "+in+" ORDER BY id", ia...)
	if err != nil {
		return nil, err
	}
	accs, err := store.All[store.Account](ctx, a.DB, "WHERE id IN (SELECT account_id FROM targets WHERE post_id IN "+in+")", ia...)
	if err != nil {
		return nil, err
	}
	am := map[int64]store.Account{}
	for _, x := range accs {
		am[x.ID] = x
	}
	for _, t := range ts {
		p := &out[idx[t.PostID]]
		p.Targets = append(p.Targets, FullTarget{t, am[t.AccountID]})
	}
	pms, err := store.All[store.PostMedia](ctx, a.DB, "WHERE post_id IN "+in+" ORDER BY pos", ia...)
	if err != nil {
		return nil, err
	}
	files, err := store.All[store.Media](ctx, a.DB, "WHERE id IN (SELECT media_id FROM post_media WHERE post_id IN "+in+")", ia...)
	if err != nil {
		return nil, err
	}
	fm := map[int64]store.Media{}
	for _, x := range files {
		fm[x.ID] = x
	}
	for _, x := range pms {
		out[idx[x.PostID]].Media = append(out[idx[x.PostID]].Media, fm[x.MediaID])
	}
	un, ua := store.In(users)
	us, err := store.All[store.User](ctx, a.DB, "WHERE id IN "+un, ua...)
	if err != nil {
		return nil, err
	}
	for i := range out {
		for _, u := range us {
			if u.ID == out[i].UserID {
				out[i].Author = u.Name
			}
		}
	}
	return out, nil
}

func (a *App) DeletePost(ctx context.Context, o *store.Org, id int64) error {
	n, err := store.Exec(ctx, a.DB, "DELETE FROM posts WHERE id = ? AND org_id = ? AND status <> 'publishing'", id, o.ID)
	if err == nil && n == 0 {
		return &Error{"The post was not found, or is being published right now", 409}
	}
	return err
}

func (a *App) Move(ctx context.Context, o *store.Org, id int64, at time.Time) error {
	if at.Before(time.Now()) {
		return Fail("That time has already passed")
	}
	n, err := store.Exec(ctx, a.DB, "UPDATE posts SET scheduled_at = ?, recur_day = ?, updated_at = ? WHERE id = ? AND org_id = ? AND status IN ('draft', 'scheduled')",
		at.Unix(), at.In(Location(o)).Day(), store.Now(), id, o.ID)
	if err == nil && n == 0 {
		return &Error{"That post can't be moved any more", 409}
	}
	return err
}

func (a *App) Retry(ctx context.Context, o *store.Org, id int64) error {
	return a.DB.Tx(ctx, func(tx *sql.Tx) error {
		n, err := store.Exec(ctx, tx, "UPDATE posts SET status = 'publishing', updated_at = ? WHERE id = ? AND org_id = ? AND status IN ('failed', 'partial')", store.Now(), id, o.ID)
		if err != nil {
			return err
		}
		if n == 0 {
			return &Error{"There is nothing to retry", 409}
		}
		_, err = tx.ExecContext(ctx, "UPDATE targets SET status = 'pending', attempts = 0, next_at = 0, error = '' WHERE post_id = ? AND status = 'failed'", id)
		a.Wake()
		return err
	})
}

func (a *App) NextSlot(ctx context.Context, o *store.Org) (int64, error) {
	return a.nextSlot(ctx, a.DB, o, 0)
}

func (a *App) nextSlot(ctx context.Context, q store.Q, o *store.Org, ignore int64) (int64, error) {
	slots, err := store.All[store.Slot](ctx, q, "WHERE org_id = ? ORDER BY weekday, minute", o.ID)
	if err != nil {
		return 0, err
	}
	if len(slots) == 0 {
		return 0, Fail("Add some posting times on the Queue page first")
	}
	taken := map[int64]bool{}
	posts, err := store.All[store.Post](ctx, q, "WHERE org_id = ? AND status = 'scheduled' AND id <> ?", o.ID, ignore)
	if err != nil {
		return 0, err
	}
	for _, p := range posts {
		taken[p.ScheduledAt/60] = true
	}
	loc := Location(o)
	now := time.Now().In(loc)
	for d := range 730 {
		day := time.Date(now.Year(), now.Month(), now.Day()+d, 0, 0, 0, 0, loc)
		for _, s := range slots {
			if s.Weekday != int(day.Weekday()) {
				continue
			}
			t := time.Date(day.Year(), day.Month(), day.Day(), s.Minute/60, s.Minute%60, 0, 0, loc)
			if t.After(now.Add(time.Minute)) && !taken[t.Unix()/60] {
				return t.Unix(), nil
			}
		}
	}
	return 0, Fail("The queue is full for the next two years")
}

func nextRepeat(kind string, from time.Time, day int, now time.Time) time.Time {
	t := from
	for i := 1; i < 5000; i++ {
		switch kind {
		case "daily":
			t = from.AddDate(0, 0, i)
		case "weekdays":
			t = from.AddDate(0, 0, i)
			if wd := t.Weekday(); wd == time.Saturday || wd == time.Sunday {
				continue
			}
		case "weekly":
			t = from.AddDate(0, 0, 7*i)
		case "monthly":
			first := time.Date(from.Year(), from.Month()+time.Month(i), 1, from.Hour(), from.Minute(), 0, 0, from.Location())
			t = first.AddDate(0, 0, min(day, first.AddDate(0, 1, -1).Day())-1)
		default:
			return time.Time{}
		}
		if t.After(now) {
			return t
		}
	}
	return time.Time{}
}
