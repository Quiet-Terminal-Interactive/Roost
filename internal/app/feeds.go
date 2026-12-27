package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/kohanmathers/roost/internal/platform"
	"github.com/kohanmathers/roost/internal/secret"
	"github.com/kohanmathers/roost/internal/store"
)

func Signature(key, timestamp string, body []byte) string {
	return secret.Sign(key, append([]byte(timestamp+"."), body...))
}

func unwrapURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

type feedItem struct{ GUID, Title, Link, Summary string }

type feedDoc struct {
	Title   string `xml:"title"`
	Channel struct {
		Title string `xml:"title"`
		Items []struct {
			Title string   `xml:"title"`
			Links []string `xml:"link"`
			GUID  string   `xml:"guid"`
			Desc  string   `xml:"description"`
		} `xml:"item"`
	} `xml:"channel"`
	Items []struct {
		Title string `xml:"title"`
		Link  string `xml:"link"`
		Desc  string `xml:"description"`
	} `xml:"item"`
	Entries []struct {
		Title string `xml:"title"`
		ID    string `xml:"id"`
		Sum   string `xml:"summary"`
		Links []struct {
			Href string `xml:"href,attr"`
			Rel  string `xml:"rel,attr"`
		} `xml:"link"`
	} `xml:"entry"`
}

var tagRe = regexp.MustCompile(`(?s)<[^>]*>`)

func plain(s string) string {
	return strings.Join(strings.Fields(html.UnescapeString(tagRe.ReplaceAllString(html.UnescapeString(s), " "))), " ")
}

func (a *App) fetchFeed(ctx context.Context, u string) (string, []feedItem, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("User-Agent", "Roost feed reader")
	req.Header.Set("Accept", "application/rss+xml, application/atom+xml, application/xml, text/xml, */*;q=0.5")
	res, err := a.HTTP.Do(req)
	if err != nil {
		return "", nil, fmt.Errorf("could not fetch the feed: %w", unwrapURL(err))
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return "", nil, fmt.Errorf("the feed answered HTTP %d", res.StatusCode)
	}
	return parseFeed(io.LimitReader(res.Body, 10<<20))
}

func latin1(b []byte) string {
	high := []rune("€\u0081‚ƒ„…†‡ˆ‰Š‹Œ\u008dŽ\u008f\u0090‘’“”•–—˜™š›œ\u009džŸ")
	var s strings.Builder
	for _, c := range b {
		if c >= 0x80 && c < 0xa0 {
			s.WriteRune(high[c-0x80])
		} else {
			s.WriteRune(rune(c))
		}
	}
	return s.String()
}

func parseFeed(r io.Reader) (string, []feedItem, error) {
	d := xml.NewDecoder(r)
	d.Strict = false
	d.Entity = xml.HTMLEntity
	d.CharsetReader = func(name string, in io.Reader) (io.Reader, error) {
		switch strings.ToLower(name) {
		case "iso-8859-1", "latin1", "windows-1252", "us-ascii":
			b, err := io.ReadAll(in)
			return strings.NewReader(latin1(b)), err
		}
		return in, nil
	}
	var doc feedDoc
	if err := d.Decode(&doc); err != nil {
		return "", nil, errors.New("that address is not an RSS or Atom feed")
	}
	var out []feedItem
	add := func(id, title, link, sum string) {
		link = strings.TrimSpace(link)
		if id = strings.TrimSpace(orText(id, orText(link, title))); id != "" {
			out = append(out, feedItem{id, plain(title), link, platform.Clip(plain(sum), 500)})
		}
	}
	for _, i := range doc.Channel.Items {
		link := ""
		for _, l := range i.Links {
			if link = strings.TrimSpace(l); link != "" {
				break
			}
		}
		add(i.GUID, i.Title, link, i.Desc)
	}
	for _, i := range doc.Items {
		add("", i.Title, i.Link, i.Desc)
	}
	for _, i := range doc.Entries {
		link := ""
		for _, l := range i.Links {
			if link == "" || l.Rel == "alternate" || l.Rel == "" {
				link = l.Href
			}
		}
		add(i.ID, i.Title, link, i.Sum)
	}
	title := orText(plain(doc.Channel.Title), plain(doc.Title))
	if title == "" && len(out) == 0 {
		return "", nil, errors.New("that address is not an RSS or Atom feed")
	}
	return title, out, nil
}

func (a *App) AddFeed(ctx context.Context, f *store.Feed) error {
	title, items, err := a.fetchFeed(ctx, f.URL)
	if err != nil {
		return Fail("%v", err)
	}
	f.Title, f.CheckedAt, f.CreatedAt, f.Enabled = orText(title, f.URL), store.Now(), store.Now(), true
	return a.DB.Tx(ctx, func(tx *sql.Tx) error {
		if err := store.Insert(ctx, tx, f); err != nil {
			return err
		}
		for _, i := range items {
			if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO feed_items (feed_id, guid, seen_at) VALUES (?, ?, ?)", f.ID, i.GUID, store.Now()); err != nil {
				return err
			}
		}
		return nil
	})
}

func (a *App) checkFeeds(ctx context.Context) error {
	fs, err := store.All[store.Feed](ctx, a.DB, "WHERE enabled = 1 AND checked_at < ? ORDER BY checked_at LIMIT 40", store.Now()-900)
	if err != nil {
		return err
	}
	for _, f := range fs {
		if ctx.Err() != nil {
			return nil
		}
		msg := ""
		if err := a.checkFeed(ctx, f); err != nil {
			msg = err.Error()
			slog.Debug("feed failed", "feed", f.ID, "err", err)
		}
		if _, err := a.DB.ExecContext(ctx, "UPDATE feeds SET checked_at = ?, error = ? WHERE id = ?", store.Now(), msg, f.ID); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) checkFeed(ctx context.Context, f store.Feed) error {
	_, items, err := a.fetchFeed(ctx, f.URL)
	if err != nil {
		return err
	}
	org, err := store.One[store.Org](ctx, a.DB, "WHERE id = ?", f.OrgID)
	if err != nil {
		return err
	}
	var user *store.User
	if u, err := store.One[store.User](ctx, a.DB, "WHERE id = ?", f.UserID); err == nil {
		user = &u
	}
	var saved, ids []int64
	json.Unmarshal([]byte(f.Accounts), &saved)
	for _, id := range saved {
		n, err := store.Int(ctx, a.DB, "SELECT count(*) FROM accounts WHERE id = ? AND org_id = ?", id, f.OrgID)
		if err != nil {
			return err
		}
		if n > 0 {
			ids = append(ids, id)
		}
	}
	posted := 0
	var last error
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		n, err := store.Exec(ctx, a.DB, "INSERT OR IGNORE INTO feed_items (feed_id, guid, seen_at) VALUES (?, ?, ?)", f.ID, it.GUID, store.Now())
		if err != nil {
			return err
		}
		if n == 0 || posted >= 5 {
			continue
		}
		posted++
		text := strings.NewReplacer("{title}", it.Title, "{link}", it.Link, "{summary}", it.Summary).Replace(f.Template)
		in := PostInput{Text: text, Channels: ids, Action: f.Mode, Source: "feed"}
		if _, err := a.SavePost(ctx, &org, user, 0, in); err != nil {
			last = err
			in.Action = "draft"
			if _, err := a.SavePost(ctx, &org, user, 0, in); err != nil {
				last = err
			}
		}
	}
	if last != nil {
		return fmt.Errorf("saved as a draft instead: %w", last)
	}
	return nil
}
