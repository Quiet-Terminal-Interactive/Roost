package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kohanmathers/roost/internal/app"
	"github.com/kohanmathers/roost/internal/media"
	"github.com/kohanmathers/roost/internal/platform"
	"github.com/kohanmathers/roost/internal/store"
)

func (s *Server) dashboard(c *Ctx) error {
	http.SetCookie(c.W, &http.Cookie{Name: "roost_org", Value: c.Org.Slug, Path: "/", MaxAge: 31536000, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	id := c.Org.ID
	up, err := s.app.Posts(c, "WHERE org_id = ? AND status IN ('scheduled', 'publishing') ORDER BY scheduled_at LIMIT 8", id)
	if err != nil {
		return err
	}
	recent, err := s.app.Posts(c, "WHERE org_id = ? AND status IN ('published', 'partial') ORDER BY published_at DESC LIMIT 6", id)
	if err != nil {
		return err
	}
	failed, err := s.app.Posts(c, "WHERE org_id = ? AND status IN ('failed', 'partial') AND updated_at > ? ORDER BY updated_at DESC LIMIT 5", id, store.Now()-14*86400)
	if err != nil {
		return err
	}
	broken, err := store.All[store.Account](c, s.app.DB, "WHERE org_id = ? AND error <> ''", id)
	if err != nil {
		return err
	}
	n := map[string]int64{}
	for k, q := range map[string]string{
		"channels": "SELECT count(*) FROM accounts WHERE org_id = ?", "scheduled": "SELECT count(*) FROM posts WHERE org_id = ? AND status = 'scheduled'",
		"drafts": "SELECT count(*) FROM posts WHERE org_id = ? AND status = 'draft'", "published": "SELECT count(*) FROM posts WHERE org_id = ? AND status IN ('published', 'partial') AND published_at > unixepoch() - 30*86400",
		"posts": "SELECT count(*) FROM posts WHERE org_id = ?", "hooks": "SELECT count(*) FROM webhooks WHERE org_id = ?",
	} {
		if n[k], err = store.Int(c, s.app.DB, q, id); err != nil {
			return err
		}
	}
	return s.render(c, "dashboard", "Dashboard", map[string]any{"Up": up, "Recent": recent, "Failed": failed, "Broken": broken, "N": n})
}

/* ---------- calendar ---------- */

type day struct {
	Date         string
	Num          int
	Label        string
	Today, Other bool
	Past         bool
	Posts        []app.Full
	Hours        [][]app.Full
}

func (s *Server) calendar(c *Ctx) error {
	loc := app.Location(c.Org)
	now := time.Now().In(loc)
	at, err := time.ParseInLocation("2006-01-02", c.R.FormValue("date"), loc)
	if err != nil {
		at = now
	}
	week := c.R.FormValue("view") == "week"
	monday := func(t time.Time) time.Time {
		return time.Date(t.Year(), t.Month(), t.Day()-(int(t.Weekday())+6)%7, 0, 0, 0, 0, loc)
	}
	var from, to, prev, next time.Time
	title := at.Format("January 2006")
	if week {
		from = monday(at)
		to = from.AddDate(0, 0, 7)
		prev, next = from.AddDate(0, 0, -7), to
		title = from.Format("2 Jan") + " – " + to.AddDate(0, 0, -1).Format("2 Jan 2006")
	} else {
		first := time.Date(at.Year(), at.Month(), 1, 0, 0, 0, 0, loc)
		from = monday(first)
		to = monday(first.AddDate(0, 1, -1)).AddDate(0, 0, 7)
		prev, next = first.AddDate(0, -1, 0), first.AddDate(0, 1, 0)
	}
	posts, err := s.app.Posts(c, "WHERE org_id = ? AND scheduled_at >= ? AND scheduled_at < ? ORDER BY scheduled_at", c.Org.ID, from.Unix(), to.Unix())
	if err != nil {
		return err
	}
	channel, _ := strconv.ParseInt(c.R.FormValue("channel"), 10, 64)
	byDay := map[string][]app.Full{}
	for _, p := range posts {
		if channel != 0 && !slices.ContainsFunc(p.Targets, func(t app.FullTarget) bool { return t.AccountID == channel }) {
			continue
		}
		k := time.Unix(p.ScheduledAt, 0).In(loc).Format("2006-01-02")
		byDay[k] = append(byDay[k], p)
	}
	var days []day
	today := now.Format("2006-01-02")
	for d := from; d.Before(to); d = d.AddDate(0, 0, 1) {
		k := d.Format("2006-01-02")
		x := day{Date: k, Num: d.Day(), Label: d.Format("Mon"), Today: k == today, Past: k < today, Other: !week && d.Month() != at.Month(), Posts: byDay[k]}
		if week {
			x.Hours = make([][]app.Full, 24)
			for _, p := range x.Posts {
				h := time.Unix(p.ScheduledAt, 0).In(loc).Hour()
				x.Hours[h] = append(x.Hours[h], p)
			}
		}
		days = append(days, x)
	}
	hours := make([]int, 24)
	for i := range hours {
		hours[i] = i
	}
	accs, err := s.accounts(c)
	if err != nil {
		return err
	}
	return s.render(c, "calendar", "Calendar", map[string]any{"Week": week, "Days": days, "Heading": title, "Prev": prev.Format("2006-01-02"), "Next": next.Format("2006-01-02"),
		"Today": today, "Date": at.Format("2006-01-02"), "Hours": hours, "Accounts": accs, "Channel": channel})
}

func (s *Server) accounts(c *Ctx) ([]store.Account, error) {
	return store.All[store.Account](c, s.app.DB, "WHERE org_id = ? ORDER BY platform, name COLLATE NOCASE", c.Org.ID)
}

/* ---------- posts ---------- */

var tabs = [][3]string{
	{"scheduled", "Scheduled", "status IN ('scheduled', 'publishing') ORDER BY scheduled_at"},
	{"drafts", "Drafts", "status = 'draft' ORDER BY updated_at DESC"},
	{"published", "Published", "status IN ('published', 'partial') ORDER BY published_at DESC"},
	{"failed", "Failed", "status IN ('failed', 'partial') ORDER BY updated_at DESC"},
}

const perPage = 30

func paging(c *Ctx) (page, offset int) {
	page, _ = strconv.Atoi(c.R.FormValue("page"))
	page = min(max(page, 1), 100000)
	return page, (page - 1) * perPage
}

func (s *Server) postsPage(c *Ctx) error {
	tab := tabs[0]
	for _, t := range tabs {
		if t[0] == c.R.FormValue("tab") {
			tab = t
		}
	}
	page, off := paging(c)
	q := strings.TrimSpace(c.R.FormValue("q"))
	posts, err := s.app.Posts(c, "WHERE org_id = ? AND instr(lower(body), lower(?)) > 0 AND "+tab[2]+" LIMIT ? OFFSET ?", c.Org.ID, q, perPage+1, off)
	if err != nil {
		return err
	}
	if q == "" {
		posts, err = s.app.Posts(c, "WHERE org_id = ? AND "+tab[2]+" LIMIT ? OFFSET ?", c.Org.ID, perPage+1, off)
		if err != nil {
			return err
		}
	}
	more := len(posts) > perPage
	if more {
		posts = posts[:perPage]
	}
	return s.render(c, "posts", "Posts", map[string]any{"Tabs": tabs, "Tab": tab[0], "Posts": posts, "Page": page, "More": more, "Q": q})
}

func (s *Server) postPage(c *Ctx) error {
	p, err := s.app.Post(c, c.Org.ID, c.id("id"))
	if err != nil {
		return err
	}
	return s.render(c, "post", "Post", p)
}

func (s *Server) compose(c *Ctx) error {
	accs, err := s.accounts(c)
	if err != nil {
		return err
	}
	in := map[string]any{"id": 0, "text": "", "targets": []any{}, "media": []any{}, "at": c.R.FormValue("at"), "repeat": ""}
	from, copying := c.R.FormValue("id"), false
	if from == "" {
		from, copying = c.R.FormValue("copy"), true
	}
	if id, _ := strconv.ParseInt(from, 10, 64); id > 0 {
		p, err := s.app.Post(c, c.Org.ID, id)
		if err != nil {
			return err
		}
		if !copying {
			if p.Status != "draft" && p.Status != "scheduled" {
				http.Redirect(c.W, c.R, c.url("/posts/"+from), http.StatusSeeOther)
				return nil
			}
			in["id"], in["repeat"] = p.ID, p.Recur
			if p.ScheduledAt > 0 {
				in["at"] = time.Unix(p.ScheduledAt, 0).In(app.Location(c.Org)).Format("2006-01-02T15:04")
			}
		}
		in["text"] = p.Body
		var ts, ms []any
		for _, t := range p.Targets {
			ts = append(ts, map[string]any{"channel": t.AccountID, "text": t.Body, "options": t.Opts()})
		}
		for _, m := range p.Media {
			ms = append(ms, s.app.MediaJSON(m))
		}
		in["targets"], in["media"] = ts, ms
	}
	if mid, _ := strconv.ParseInt(c.R.FormValue("media"), 10, 64); mid > 0 {
		if m, err := store.One[store.Media](c, s.app.DB, "WHERE id = ? AND org_id = ?", mid, c.Org.ID); err == nil {
			in["media"] = []any{s.app.MediaJSON(m)}
		}
	}
	var chans []any
	infos := map[string]platform.Info{}
	for _, a := range accs {
		p, ok := platform.Get(a.Platform)
		if !ok {
			continue
		}
		infos[a.Platform] = p.Info()
		chans = append(chans, map[string]any{"id": a.ID, "platform": a.Platform, "name": a.Name, "handle": a.Handle, "avatar": a.Avatar, "max": a.MaxChars, "enabled": a.Enabled, "error": a.Error})
	}
	editing, _ := in["id"].(int64)
	quota, err := s.app.XQuota(c, c.Org, accs, editing)
	if err != nil {
		return err
	}
	nextSlot := ""
	if n, err := s.app.NextSlot(c, c.Org); err == nil {
		nextSlot = s2(n, c.Org, "Mon 2 Jan, 15:04")
	}
	return s.render(c, "compose", "Create post", map[string]any{"Accounts": accs, "Next": nextSlot, "Editing": in["id"] != 0,
		"State": map[string]any{"base": "/o/" + c.Org.Slug, "post": in, "channels": chans, "platforms": infos, "tz": c.Org.Timezone, "org": c.Org.Name,
			"x": quota, "today": time.Now().In(app.Location(c.Org)).Format("2006-01-02"), "pro": c.Org.Plan == "pro", "admin": app.RoleAtLeast(c.Role, "admin")}})
}

func (s *Server) savePost(c *Ctx) error {
	if c.R.PathValue("id") != "" && c.id("id") <= 0 {
		return app.ErrNotFound
	}
	var in app.PostInput
	if err := c.decode(&in); err != nil {
		return err
	}
	if c.API {
		in.Source = "api"
	}
	if !s.allow("post:"+strconv.FormatInt(c.Org.ID, 10), 120, time.Minute) {
		return tooMany
	}
	p, err := s.app.SavePost(c, c.Org, c.User, c.id("id"), in)
	if err != nil {
		return err
	}
	if c.API {
		return c.json(map[bool]int{true: 201, false: 200}[c.R.Method == "POST"], s.app.JSON(p))
	}
	msg, to := "Draft saved.", "/posts?tab=drafts"
	switch in.Action {
	case "now":
		msg, to = "Publishing now.", "/posts/"+strconv.FormatInt(p.ID, 10)
	case "schedule", "queue":
		msg, to = "Scheduled for "+s2(p.ScheduledAt, c.Org, "Mon 2 Jan, 15:04")+".", "/calendar?date="+s2(p.ScheduledAt, c.Org, "2006-01-02")
	}
	c.flash("ok", msg)
	return c.json(200, map[string]any{"id": p.ID, "url": c.url(to)})
}

func (s *Server) deletePost(c *Ctx) error {
	if err := s.app.DeletePost(c, c.Org, c.id("id")); err != nil {
		return err
	}
	return c.done(c.url("/posts"), "Post deleted.")
}

func (s *Server) movePost(c *Ctx) error {
	at, err := app.ParseTime(c.Org, c.form("at"))
	if err != nil {
		return err
	}
	if err := s.app.Move(c, c.Org, c.id("id"), at); err != nil {
		return err
	}
	return c.done(c.url("/calendar"), "Moved to "+s2(at.Unix(), c.Org, "Mon 2 Jan, 15:04"))
}

func (s *Server) retryPost(c *Ctx) error {
	if err := s.app.Retry(c, c.Org, c.id("id")); err != nil {
		return err
	}
	return c.done(c.url("/posts/"+c.R.PathValue("id")), "Trying the failed channels again.")
}

/* ---------- media ---------- */

func (s *Server) mediaPage(c *Ctx) error {
	page, off := paging(c)
	ms, err := store.All[store.Media](c, s.app.DB, "WHERE org_id = ? ORDER BY id DESC LIMIT ? OFFSET ?", c.Org.ID, perPage+1, off)
	if err != nil {
		return err
	}
	more := len(ms) > perPage
	if more {
		ms = ms[:perPage]
	}
	use, err := s.app.Usage(c, c.Org)
	if err != nil {
		return err
	}
	return s.render(c, "media", "Media", map[string]any{"Media": ms, "Page": page, "More": more, "Storage": use[2]})
}

func (s *Server) listMedia(c *Ctx) error {
	_, off := paging(c)
	ms, err := store.All[store.Media](c, s.app.DB, "WHERE org_id = ? ORDER BY id DESC LIMIT ? OFFSET ?", c.Org.ID, perPage, off)
	if err != nil {
		return err
	}
	out := []app.MediaJSON{}
	for _, m := range ms {
		out = append(out, s.app.MediaJSON(m))
	}
	return c.json(200, map[string]any{"media": out})
}

func (s *Server) upload(c *Ctx) error {
	max := s.app.Cfg.MaxUploadMB << 20
	use, err := s.app.Usage(c, c.Org)
	if err != nil {
		return err
	}
	if st := use[2]; st.Max >= 0 {
		if st.Used >= st.Max {
			return s.app.CheckLimit(c, c.Org, "Storage", 1)
		}
		max = min(max, st.Max-st.Used)
	}
	c.R.Body = http.MaxBytesReader(c.W, c.R.Body, max+(1<<20))
	mr, err := c.R.MultipartReader()
	if err != nil {
		return app.Fail("Send the file as multipart/form-data in a field called \"file\"")
	}
	alt := ""
	for {
		p, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			return app.Fail("No file was sent. Use a field called \"file\".")
		} else if err != nil {
			return err
		}
		if p.FormName() == "alt" {
			b, _ := io.ReadAll(io.LimitReader(p, 4000))
			alt = string(b)
		}
		if p.FormName() != "file" {
			continue
		}
		in, err := s.app.Media.Save(c, p, max)
		if err != nil {
			var big *http.MaxBytesError
			switch {
			case errors.As(err, &big), errors.Is(err, media.ErrSize):
				return &app.Error{Msg: "The file is too large (the most you can upload is " + media.Human(max) + ")", Status: 413}
			case errors.Is(err, media.ErrType):
				return app.Fail("%v", err)
			case strings.HasPrefix(err.Error(), "the "):
				return app.Fail("%v", err)
			}
			return err
		}
		m := store.Media{OrgID: c.Org.ID, UserID: c.User.ID, Key: in.Key, Name: platform.Clip(orDefault(p.FileName(), "upload"), 200), Mime: in.Mime, Size: in.Size, Width: in.Width, Height: in.Height,
			Duration: in.Duration, Alt: alt, Thumb: in.Thumb, JPEG: in.JPEG, CreatedAt: store.Now()}
		if err := store.Insert(c, s.app.DB, &m); err != nil {
			s.app.Media.Delete(in.Key, in.Thumb, in.JPEG)
			return err
		}
		return c.json(201, s.app.MediaJSON(m))
	}
}

func orDefault(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (s *Server) saveMedia(c *Ctx) error {
	n, err := store.Exec(c, s.app.DB, "UPDATE media SET alt = ? WHERE id = ? AND org_id = ?", platform.Clip(c.form("alt"), 2000), c.id("id"), c.Org.ID)
	if err != nil {
		return err
	}
	if n == 0 {
		return app.ErrNotFound
	}
	return c.done(c.url("/media"), "Description saved.")
}

func (s *Server) deleteMedia(c *Ctx) error {
	m, err := store.One[store.Media](c, s.app.DB, "WHERE id = ? AND org_id = ?", c.id("id"), c.Org.ID)
	if err != nil {
		return missing(err)
	}
	n, err := store.Int(c, s.app.DB, "SELECT count(*) FROM post_media JOIN posts ON posts.id = post_id WHERE media_id = ? AND status IN ('draft', 'scheduled', 'publishing')", m.ID)
	if err != nil {
		return err
	}
	if n > 0 {
		return &app.Error{Msg: "That file is used by a draft or scheduled post", Status: 409}
	}
	err = s.app.DB.Tx(c, func(tx *sql.Tx) error {
		for _, q := range []string{"UPDATE brands SET avatar_id = 0 WHERE avatar_id = ?", "UPDATE brands SET banner_id = 0 WHERE banner_id = ?", "DELETE FROM media WHERE id = ?"} {
			if _, err := tx.ExecContext(c, q, m.ID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.app.Media.Delete(m.Key, m.Thumb, m.JPEG)
	return c.done(c.url("/media"), "File deleted.")
}

/* ---------- queue ---------- */

func (s *Server) queuePage(c *Ctx) error {
	slots, err := store.All[store.Slot](c, s.app.DB, "WHERE org_id = ? ORDER BY minute", c.Org.ID)
	if err != nil {
		return err
	}
	type col struct {
		Name  string
		WD    int
		Slots []store.Slot
	}
	var cols []col
	for i := range 7 {
		wd := (i + 1) % 7
		x := col{Name: time.Weekday(wd).String(), WD: wd}
		for _, sl := range slots {
			if sl.Weekday == wd {
				x.Slots = append(x.Slots, sl)
			}
		}
		cols = append(cols, x)
	}
	next := ""
	if n, err := s.app.NextSlot(c, c.Org); err == nil {
		next = s2(n, c.Org, "Monday 2 January, 15:04")
	}
	return s.render(c, "queue", "Queue", map[string]any{"Cols": cols, "Next": next})
}

func (s *Server) addSlots(c *Ctx) error {
	t, err := time.Parse("15:04", c.form("time"))
	if err != nil {
		return app.Fail("Enter a time")
	}
	days := c.R.PostForm["day"]
	if len(days) == 0 {
		return app.Fail("Pick at least one day")
	}
	for _, d := range days {
		wd, err := strconv.Atoi(d)
		if err != nil || wd < 0 || wd > 6 {
			continue
		}
		if _, err := s.app.DB.ExecContext(c, "INSERT OR IGNORE INTO slots (org_id, weekday, minute) VALUES (?, ?, ?)", c.Org.ID, wd, t.Hour()*60+t.Minute()); err != nil {
			return err
		}
	}
	return c.done(c.url("/queue"), "Posting time added.")
}

func (s *Server) deleteSlot(c *Ctx) error {
	_, err := s.app.DB.ExecContext(c, "DELETE FROM slots WHERE id = ? AND org_id = ?", c.id("id"), c.Org.ID)
	if err != nil {
		return err
	}
	return c.done(c.url("/queue"), "Posting time removed.")
}

/* ---------- analytics ---------- */

type bar struct {
	Label, Tip string
	N          int64
	X, Y, H, W float64
	Tick       bool
}

type chart struct {
	Bars  []bar
	Max   int64
	Lines []struct {
		Y float64
		N int64
	}
}

const chartW, chartH = 720.0, 160.0

func newChart(labels []string, vals []int64, unit string) chart {
	ch := chart{Max: 1}
	for _, v := range vals {
		ch.Max = max(ch.Max, v)
	}
	top := int64(1)
	for p := int64(1); top < ch.Max; p *= 10 {
		for _, k := range []int64{2, 4, 10} {
			if top = k * p; top >= ch.Max {
				break
			}
		}
	}
	step := chartW / float64(len(vals))
	w := min(24, step-2)
	every := max(1, len(vals)/7)
	for i, v := range vals {
		h := float64(v) / float64(top) * chartH
		if v > 0 {
			h = max(h, 3)
		}
		u := unit
		if v != 1 {
			u += "s"
		}
		ch.Bars = append(ch.Bars, bar{Label: labels[i], N: v, Tip: labels[i] + ": " + num(v) + " " + u, X: float64(i)*step + (step-w)/2, Y: chartH - h, H: h, W: w, Tick: (len(vals)-1-i)%every == 0})
	}
	for _, n := range []int64{0, top / 2, top} {
		ch.Lines = append(ch.Lines, struct {
			Y float64
			N int64
		}{chartH - float64(n)/float64(top)*chartH, n})
	}
	return ch
}

func (s *Server) analytics(c *Ctx) error {
	days, _ := strconv.Atoi(c.R.FormValue("days"))
	if days != 7 && days != 90 {
		days = 30
	}
	loc := app.Location(c.Org)
	now := time.Now().In(loc)
	from := time.Date(now.Year(), now.Month(), now.Day()-days+1, 0, 0, 0, 0, loc)
	ts, err := store.All[store.Target](c, s.app.DB, "WHERE status = 'published' AND published_at >= ? AND account_id IN (SELECT id FROM accounts WHERE org_id = ?) ORDER BY likes + comments + shares DESC, views DESC", from.Unix(), c.Org.ID)
	if err != nil {
		return err
	}
	accs, err := s.accounts(c)
	if err != nil {
		return err
	}
	type row struct {
		Account                              store.Account
		Posts, Likes, Comments, Shares, View int64
		Engagement, Pct                      int64
	}
	rows := map[int64]*row{}
	for _, a := range accs {
		rows[a.ID] = &row{Account: a}
	}
	labels, posts, eng, at := []string{}, make([]int64, days), make([]int64, days), map[string]int{}
	for i := range days {
		d := from.AddDate(0, 0, i)
		at[d.Format("2006-01-02")] = i
		labels = append(labels, d.Format("2 Jan"))
	}
	var tot row
	for _, t := range ts {
		r := rows[t.AccountID]
		for _, x := range []*row{r, &tot} {
			x.Posts++
			x.Likes += t.Likes
			x.Comments += t.Comments
			x.Shares += t.Shares
			x.View += t.Views
			x.Engagement += t.Likes + t.Comments + t.Shares
		}
		if i, ok := at[time.Unix(t.PublishedAt, 0).In(loc).Format("2006-01-02")]; ok {
			posts[i]++
			eng[i] += t.Likes + t.Comments + t.Shares
		}
	}
	var list []*row
	for _, r := range rows {
		if r.Posts > 0 {
			list = append(list, r)
		}
	}
	slices.SortFunc(list, func(a, b *row) int {
		if a.Engagement != b.Engagement {
			return int(b.Engagement - a.Engagement)
		}
		return int(b.Posts - a.Posts)
	})
	for _, r := range list {
		if list[0].Engagement > 0 {
			r.Pct = r.Engagement * 100 / list[0].Engagement
		}
	}
	type top struct {
		store.Target
		Account store.Account
		Text    string
	}
	var best []top
	for _, t := range ts[:min(10, len(ts))] {
		x := top{Target: t, Account: rows[t.AccountID].Account, Text: t.Body}
		if x.Text == "" {
			if p, err := store.One[store.Post](c, s.app.DB, "WHERE id = ?", t.PostID); err == nil {
				x.Text = p.Body
			}
		}
		best = append(best, x)
	}
	return s.render(c, "analytics", "Analytics", map[string]any{"Days": days, "Total": tot, "Rows": list, "Top": best, "Posts": newChart(labels, posts, "post"), "Eng": newChart(labels, eng, "interaction")})
}

/* ---------- REST API ---------- */

func (s *Server) apiMe(c *Ctx) error {
	return c.json(200, map[string]any{"user": c.User.Name, "organisation": c.Org.Name, "slug": c.Org.Slug, "timezone": c.Org.Timezone, "role": c.Role})
}

func (s *Server) apiChannels(c *Ctx) error {
	accs, err := s.accounts(c)
	if err != nil {
		return err
	}
	out := []any{}
	for _, a := range accs {
		p, ok := platform.Get(a.Platform)
		if !ok {
			continue
		}
		i := p.Info()
		if a.MaxChars > 0 {
			i.MaxChars = a.MaxChars
		}
		out = append(out, map[string]any{"id": a.ID, "platform": a.Platform, "name": a.Name, "handle": a.Handle, "url": a.URL, "enabled": a.Enabled, "error": a.Error, "rules": i})
	}
	return c.json(200, map[string]any{"channels": out})
}

func (s *Server) apiPosts(c *Ctx) error {
	_, off := paging(c)
	st := c.R.FormValue("status")
	posts, err := s.app.Posts(c, "WHERE org_id = ? AND (? = '' OR status = ?) ORDER BY id DESC LIMIT ? OFFSET ?", c.Org.ID, st, st, perPage, off)
	if err != nil {
		return err
	}
	out := []app.PostJSON{}
	for i := range posts {
		out = append(out, s.app.JSON(&posts[i]))
	}
	return c.json(200, map[string]any{"posts": out})
}

func (s *Server) apiPost(c *Ctx) error {
	p, err := s.app.Post(c, c.Org.ID, c.id("id"))
	if err != nil {
		return err
	}
	return c.json(200, s.app.JSON(p))
}

func (s *Server) apiNext(c *Ctx) error {
	n, err := s.app.NextSlot(c, c.Org)
	if err != nil {
		return err
	}
	return c.json(200, map[string]any{"at": time.Unix(n, 0).UTC()})
}

func decodeIDs(s string) []int64 {
	var ids []int64
	json.Unmarshal([]byte(s), &ids)
	return ids
}
