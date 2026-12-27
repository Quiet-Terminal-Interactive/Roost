package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kohanmathers/roost/internal/config"
	"github.com/kohanmathers/roost/internal/platform"
	"github.com/kohanmathers/roost/internal/secret"
	"github.com/kohanmathers/roost/internal/store"
)

type rt func(*http.Request) (int, string)

func (f rt) RoundTrip(r *http.Request) (*http.Response, error) {
	c, b := f(r)
	return &http.Response{StatusCode: c, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(b)), Request: r}, nil
}

func setup(t *testing.T, f rt) (*App, *store.Org, *store.User) {
	t.Parallel()
	cfg, err := config.Load(filepath.Join(t.TempDir(), "none.yml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Data = t.TempDir()
	a, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.running.Wait(); a.DB.Close() })
	a.HTTP.Transport = f
	ctx := context.Background()
	u := &store.User{Email: "a@b.test", Name: "A", Verified: true}
	o := &store.Org{Slug: "o", Name: "O", Timezone: "Europe/London", Plan: "free"}
	if err := store.Insert(ctx, a.DB, u); err != nil {
		t.Fatal(err)
	}
	if err := store.Insert(ctx, a.DB, o); err != nil {
		t.Fatal(err)
	}
	return a, o, u
}

func channel(t *testing.T, a *App, o *store.Org) int64 {
	t.Helper()
	if _, err := a.SaveAccounts(context.Background(), o, "mastodon", []platform.Account{{RemoteID: "1", Name: "M", Creds: platform.Creds{Access: "t", Extra: map[string]string{"host": "https://m.test"}}}}); err != nil {
		t.Fatal(err)
	}
	acc, err := store.One[store.Account](context.Background(), a.DB, "WHERE org_id = ?", o.ID)
	if err != nil {
		t.Fatal(err)
	}
	return acc.ID
}

func run(t *testing.T, a *App) {
	t.Helper()
	for range 3 {
		if err := a.publishDue(context.Background()); err != nil {
			t.Fatal(err)
		}
		a.running.Wait()
	}
}

func TestPublishRepeatAndWebhooks(t *testing.T) {
	var mu sync.Mutex
	posts, hooks := 0, []string{}
	a, o, u := setup(t, func(r *http.Request) (int, string) {
		mu.Lock()
		defer mu.Unlock()
		b, _ := io.ReadAll(r.Body)
		if r.URL.Host == "hook.test" {
			want := "sha256=" + secret.Sign("key", append([]byte(r.Header.Get("X-Roost-Timestamp")+"."), b...))
			if r.Header.Get("X-Roost-Signature") != want {
				t.Error("bad webhook signature")
			}
			hooks = append(hooks, r.Header.Get("X-Roost-Event"))
			return 200, ""
		}
		posts++
		return 200, fmt.Sprintf(`{"id":"%d","url":"https://m.test/%d"}`, posts, posts)
	})
	ctx := context.Background()
	ch := channel(t, a, o)
	if err := store.Insert(ctx, a.DB, &store.Webhook{OrgID: o.ID, Kind: "json", URL: a.Box.Seal("https://hook.test/x"), Secret: a.Box.Seal("key"), Events: "post.scheduled,post.published", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	p, err := a.SavePost(ctx, o, u, 0, PostInput{Text: "hi", Channels: []int64{ch}, Action: "now", Repeat: "daily"})
	if err != nil {
		t.Fatal(err)
	}
	run(t, a)
	run(t, a)
	if posts != 1 {
		t.Fatalf("posted %d times", posts)
	}
	got, err := a.Post(ctx, o.ID, p.ID)
	if err != nil || got.Status != "published" || got.Targets[0].URL != "https://m.test/1" {
		t.Fatalf("%+v %v", got, err)
	}
	if n, _ := store.Int(ctx, a.DB, "SELECT count(*) FROM posts WHERE status = 'scheduled' AND scheduled_at > unixepoch()"); n != 1 {
		t.Errorf("%d repeats scheduled, want 1", n)
	}
	if err := a.deliverDue(ctx); err != nil {
		t.Fatal(err)
	}
	a.running.Wait()
	if len(hooks) == 0 || hooks[len(hooks)-1] != "post.published" {
		t.Errorf("webhooks: %v", hooks)
	}
}

func TestFailuresAreNotRetriedUnlessSafe(t *testing.T) {
	code, calls := 500, 0
	a, o, u := setup(t, func(*http.Request) (int, string) { calls++; return code, `{"error":"no"}` })
	ch := channel(t, a, o)
	for _, c := range []struct {
		code   int
		status string
	}{{500, "failed"}, {422, "failed"}, {429, "publishing"}} {
		code, calls = c.code, 0
		p, err := a.SavePost(context.Background(), o, u, 0, PostInput{Text: "hi", Channels: []int64{ch}, Action: "now"})
		if err != nil {
			t.Fatal(err)
		}
		run(t, a)
		got, _ := a.Post(context.Background(), o.ID, p.ID)
		if got.Status != c.status || calls != 1 {
			t.Errorf("HTTP %d: status %s after %d calls, want %s after 1", c.code, got.Status, calls, c.status)
		}
	}
	a.DB.Exec("UPDATE targets SET status = 'publishing'")
	a.recover(context.Background())
	calls = 0
	run(t, a)
	if calls != 0 {
		t.Error("a post interrupted by a restart was sent again")
	}
}

func TestOtherOrgsChannelsAreRefused(t *testing.T) {
	a, o, u := setup(t, nil)
	other := &store.Org{Slug: "p", Name: "P", Timezone: "UTC", Plan: "free"}
	store.Insert(context.Background(), a.DB, other)
	ch := channel(t, a, o)
	if _, err := a.SavePost(context.Background(), other, u, 0, PostInput{Text: "hi", Channels: []int64{ch}, Action: "draft"}); err == nil {
		t.Error("posted to another organisation's channel")
	}
}

func TestNextRepeat(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/London")
	at := func(s string) time.Time { v, _ := time.ParseInLocation("2006-01-02 15:04", s, loc); return v }
	for _, c := range [][4]string{
		{"daily", "2027-03-27 09:00", "2027-03-27 09:01", "2027-03-28 09:00"},
		{"weekdays", "2027-01-01 09:00", "2027-01-01 09:01", "2027-01-04 09:00"},
		{"weekly", "2027-01-01 09:00", "2027-01-20 00:00", "2027-01-22 09:00"},
		{"monthly", "2027-01-31 09:00", "2027-01-31 09:01", "2027-02-28 09:00"},
		{"monthly", "2027-02-28 09:00", "2027-02-28 09:01", "2027-03-31 09:00"},
	} {
		if got := nextRepeat(c[0], at(c[1]), 31, at(c[2])); !got.Equal(at(c[3])) {
			t.Errorf("%s after %s = %s, want %s", c[0], c[1], got, c[3])
		}
	}
}

func TestLimits(t *testing.T) {
	a, o, _ := setup(t, nil)
	ctx := context.Background()
	if err := a.CheckLimit(ctx, o, "Channels", 1000); err != nil {
		t.Errorf("self-hosted servers have no limits, got %v", err)
	}
	a.Cfg.Billing.Enabled = true
	if err := a.CheckLimit(ctx, o, "Channels", 31); err == nil {
		t.Error("free plan allowed 31 channels")
	}
	if err := a.CheckLimit(ctx, o, "Channels", 30); err != nil {
		t.Error(err)
	}
}

func TestXQuota(t *testing.T) {
	a, o, _ := setup(t, nil)
	ctx := context.Background()
	add := func(remote, creds string) store.Account {
		acc := store.Account{OrgID: o.ID, Platform: "x", RemoteID: remote, Name: remote, Creds: a.Box.Seal(creds), Enabled: true}
		if err := store.Insert(ctx, a.DB, &acc); err != nil {
			t.Fatal(err)
		}
		return acc
	}
	accs := []store.Account{add("shared", `{}`), add("own", `{"extra":{"own_app":"mine"}}`)}
	if q, err := a.XQuota(ctx, o, accs, 0); q != nil || err != nil {
		t.Error("no plans, so no limit", q, err)
	}
	a.Cfg.Billing.Enabled = true
	if q, err := a.XQuota(ctx, o, accs[1:], 0); q != nil || err != nil {
		t.Error("own app has no limit", q, err)
	}
	plan := func(at time.Time, recur, body string) int64 {
		p := &store.Post{OrgID: o.ID, Body: body, Status: "scheduled", ScheduledAt: at.Unix(), Recur: recur, RecurDay: at.Day()}
		if err := store.Insert(ctx, a.DB, p); err != nil {
			t.Fatal(err)
		}
		for _, acc := range accs {
			if _, err := a.DB.Exec("INSERT INTO targets (post_id, account_id) VALUES (?, ?)", p.ID, acc.ID); err != nil {
				t.Fatal(err)
			}
		}
		return p.ID
	}
	now := time.Now().In(Location(o))
	first := time.Date(now.Year(), now.Month()+2, 1, 12, 0, 0, 0, Location(o))
	plan(first, "", "a\n---\nb")
	daily := plan(first.AddDate(0, 0, 1), "daily", "every day")
	a.DB.Exec("INSERT INTO usage (org_id, month, kind, n) VALUES (?, ?, 'x', 4)", o.ID, month(o))
	q, err := a.XQuota(ctx, o, accs, 0)
	if err != nil || q == nil {
		t.Fatal(q, err)
	}
	days := int64(first.AddDate(0, 1, -1).Day())
	if m := first.Format("2006-01"); q.Limit != 10 || q.Taken[m] != 2+days-1 || q.Taken[now.Format("2006-01")] != 4 || len(q.Channels) != 1 || q.Channels[0] != accs[0].ID {
		t.Errorf("%+v, want %d in %s", q, 2+days-1, m)
	}
	if q, _ = a.XQuota(ctx, o, accs, daily); q.Taken[first.Format("2006-01")] != 2 {
		t.Error("the edited post counted against itself", q.Taken)
	}
}

func TestFeedSurvivesDisconnectedChannel(t *testing.T) {
	items := "<item><title>Old</title><guid>1</guid></item>"
	a, o, u := setup(t, func(*http.Request) (int, string) {
		return 200, "<rss><channel><title>F</title>" + items + "</channel></rss>"
	})
	ctx := context.Background()
	ch := channel(t, a, o)
	f := &store.Feed{OrgID: o.ID, UserID: u.ID, URL: "https://f.test", Template: "{title}", Mode: "now", Accounts: fmt.Sprintf("[%d]", ch)}
	if err := a.AddFeed(ctx, f); err != nil {
		t.Fatal(err)
	}
	stale := *f
	hook := &store.Webhook{OrgID: o.ID, Kind: "json", Events: "post.published", AccountID: ch, Enabled: true}
	if err := store.Insert(ctx, a.DB, hook); err != nil {
		t.Fatal(err)
	}
	if err := a.DeleteAccount(ctx, o.ID, ch); err != nil {
		t.Fatal(err)
	}
	items += "<item><title>New</title><guid>2</guid></item>"
	if err := a.checkFeed(ctx, stale); err == nil {
		t.Error("nobody was told that the feed has no channels left")
	}
	if n, _ := store.Int(ctx, a.DB, "SELECT count(*) FROM posts WHERE status = 'draft' AND body = 'New'"); n != 1 {
		t.Errorf("%d drafts, want the new item kept as 1", n)
	}
	if again := channel(t, a, o); again != ch {
		t.Skip("the ID was not reused")
	}
	if n, _ := store.Int(ctx, a.DB, "SELECT (SELECT count(*) FROM feeds WHERE accounts <> '[]') + (SELECT count(*) FROM webhooks WHERE account_id = ?)", ch); n != 0 {
		t.Error("a new channel took over the old one's feed or webhook")
	}
}

func TestFeedInLatin1(t *testing.T) {
	title, items, err := parseFeed(strings.NewReader("<?xml version=\"1.0\" encoding=\"ISO-8859-1\"?><rss><channel><title>Caf\xe9 \x93x\x94</title><item><title>n\xe9</title></item></channel></rss>"))
	if err != nil || title != "Café “x”" || len(items) != 1 || items[0].Title != "né" {
		t.Error(title, items, err)
	}
}

func TestSlackGetsNoWebP(t *testing.T) {
	a, o, _ := setup(t, nil)
	p := &Full{Media: []store.Media{{Key: "a.webp", JPEG: "a_full.jpg", Mime: "image/webp"}}}
	if s := fmt.Sprint(a.payload(o, store.Webhook{Kind: "slack"}, "post.published", p)); !strings.Contains(s, "a_full.jpg") {
		t.Error(s)
	}
}
