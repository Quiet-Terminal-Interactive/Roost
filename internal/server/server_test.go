package server

import (
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/kohanmathers/roost/internal/app"
	"github.com/kohanmathers/roost/internal/config"
	"github.com/kohanmathers/roost/internal/secret"
	"github.com/kohanmathers/roost/internal/store"
	"github.com/kohanmathers/roost/web"
)

type client struct {
	*http.Client
	t    *testing.T
	base string
	csrf string
}

func (c *client) do(method, path string, form url.Values, h map[string]string) (int, string) {
	c.t.Helper()
	req, _ := http.NewRequest(method, c.base+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range h {
		req.Header.Set(k, v)
	}
	res, err := c.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	if m := regexp.MustCompile(`name="csrf" content="([^"]+)"`).FindSubmatch(b); m != nil {
		c.csrf = string(m[1])
	}
	return res.StatusCode, string(b)
}
func (c *client) get(path string) (int, string) { return c.do("GET", path, nil, nil) }
func (c *client) post(path string, kv ...string) (int, string) {
	f := url.Values{}
	for i := 0; i < len(kv); i += 2 {
		f.Set(kv[i], kv[i+1])
	}
	return c.do("POST", path, f, map[string]string{"X-CSRF-Token": c.csrf, "Accept": "application/json"})
}

func TestMain(m *testing.M) {
	secret.Cost = 4
	os.Exit(m.Run())
}

func boot(t *testing.T) (*app.App, func(name string) *client) {
	t.Parallel()
	cfg, err := config.Load(filepath.Join(t.TempDir(), "none.yml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Data = t.TempDir()
	a, err := app.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(a, web.FS, false, "test")
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s)
	t.Cleanup(func() { ts.Close(); a.DB.Close() })
	return a, func(name string) *client {
		jar, _ := cookiejar.New(nil)
		c := &client{Client: &http.Client{Jar: jar}, t: t, base: ts.URL}
		if name != "" {
			if code, b := c.post("/register", "name", name, "email", name+"@x.test", "password", "long enough pw"); code != 200 {
				t.Fatalf("register: %d %s", code, b)
			}
			c.get("/account")
			if code, b := c.post("/orgs/new", "name", name+" org", "timezone", "UTC"); code != 200 {
				t.Fatalf("new org: %d %s", code, b)
			}
		}
		return c
	}
}

func TestTenantIsolation(t *testing.T) {
	a, as := boot(t)
	ctx := context.Background()
	ann, bob := as("ann"), as("bob")
	org := func(slug string) store.Org {
		o, err := store.One[store.Org](ctx, a.DB, "WHERE slug = ?", slug)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	o := org("ann-org")
	org("bob-org")
	acc := &store.Account{OrgID: o.ID, Platform: "bluesky", RemoteID: "1", Name: "Secret channel", Creds: a.Box.Seal("{}"), Enabled: true}
	hook := &store.Webhook{OrgID: o.ID, Kind: "json", URL: a.Box.Seal("https://h.test"), Secret: a.Box.Seal("k"), Events: "post.published", Enabled: true}
	med := &store.Media{OrgID: o.ID, Key: "x.jpg", Mime: "image/jpeg"}
	feed := &store.Feed{OrgID: o.ID, URL: "https://f.test", Accounts: "[]", Enabled: true}
	for _, err := range []error{store.Insert(ctx, a.DB, acc), store.Insert(ctx, a.DB, hook), store.Insert(ctx, a.DB, med), store.Insert(ctx, a.DB, feed)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if code, b := ann.do("POST", "/o/ann-org/posts", nil, map[string]string{"X-CSRF-Token": ann.csrf}); code == 200 && !strings.Contains(b, "JSON") {
		t.Errorf("empty post: %d", code)
	}
	u, _ := store.One[store.User](ctx, a.DB, "WHERE name = 'ann'")
	p, err := a.SavePost(ctx, &o, &u, 0, app.PostInput{Text: "private draft"})
	if err != nil || p.ID != 1 {
		t.Fatal(p, err)
	}
	for _, path := range []string{"/", "/calendar", "/posts", "/posts/1", "/media", "/media.json", "/channels", "/brand", "/queue", "/feeds", "/webhooks", "/analytics", "/settings", "/billing", "/compose"} {
		if code, _ := ann.get("/o/ann-org" + path); code != 200 {
			t.Errorf("owner got %d for %s", code, path)
		}
		if code, _ := bob.get("/o/ann-org" + path); code != 404 {
			t.Errorf("outsider got %d for %s", code, path)
		}
	}
	for _, path := range []string{"/posts/1/delete", "/posts/1/retry", "/posts/1/move", "/media/1/delete", "/media/1", "/channels/1/toggle", "/channels/1/delete", "/brand/1/sync", "/brand/1/override", "/brand/1/done",
		"/feeds/1/toggle", "/feeds/1/delete", "/webhooks/1/test", "/webhooks/1/toggle", "/webhooks/1/delete", "/members/1/role", "/members/1/remove"} {
		if code, b := bob.post("/o/bob-org"+path, "at", "2030-01-01T10:00", "role", "viewer", "parts", "name"); code < 400 || code >= 500 || strings.Contains(b, "private") {
			t.Errorf("%s answered %d %s", path, code, b)
		}
	}
	for _, q := range []string{"SELECT count(*) FROM posts", "SELECT count(*) FROM media", "SELECT count(*) FROM accounts WHERE enabled = 1", "SELECT count(*) FROM feeds WHERE enabled = 1", "SELECT count(*) FROM webhooks WHERE enabled = 1"} {
		if n, _ := store.Int(ctx, a.DB, q); n != 1 {
			t.Errorf("%s = %d after an outsider's requests", q, n)
		}
	}
	for _, path := range []string{"/posts/1", "/compose?id=1", "/compose?copy=1", "/brand/1/avatar", "/channels/1/choices/board"} {
		if code, b := bob.get("/o/bob-org" + path); code != 404 || strings.Contains(b, "private draft") {
			t.Errorf("%s answered %d", path, code)
		}
	}
	if code, _ := bob.get("/admin"); code != 404 {
		t.Errorf("/admin answered %d to a normal user", code)
	}
	if code, b := ann.get("/admin"); code != 200 {
		t.Errorf("/admin answered %d to the first user: %.200s", code, b)
	}
}

func TestAccess(t *testing.T) {
	a, as := boot(t)
	ann, bob, anon := as("ann"), as("bob"), as("")
	for _, p := range []string{"/", "/login", "/register", "/forgot", "/healthz"} {
		if code, _ := anon.get(p); code != 200 {
			t.Errorf("%s: %d", p, code)
		}
	}
	good := ann.csrf
	ann.csrf = "wrong"
	if code, _ := ann.post("/o/ann-org/queue", "day", "1", "time", "10:10"); code != 403 {
		t.Errorf("bad CSRF token: %d", code)
	}
	ann.csrf = good
	if code, _ := anon.do("POST", "/login", url.Values{"email": {"ann@x.test"}, "password": {"long enough pw"}}, map[string]string{"Origin": "https://evil.test"}); code != 403 {
		t.Errorf("cross-site login: %d", code)
	}
	if code, _ := anon.post("/o/ann-org/queue"); code != 401 {
		t.Errorf("anonymous write: %d", code)
	}

	ctx := context.Background()
	a.DB.ExecContext(ctx, "INSERT INTO members (org_id, user_id, role, created_at) SELECT o.id, u.id, 'viewer', 0 FROM orgs o, users u WHERE o.slug = 'ann-org' AND u.name = 'bob'")
	if code, _ := bob.get("/o/ann-org/posts"); code != 200 {
		t.Errorf("viewer can't read: %d", code)
	}
	for _, p := range []string{"/posts", "/media", "/tokens", "/queue", "/webhooks", "/settings", "/invites", "/members/2/role", "/members/1/remove", "/delete", "/billing/checkout", "/brand"} {
		if code, _ := bob.post("/o/ann-org"+p, "role", "owner", "confirm", "ann-org"); code != 403 {
			t.Errorf("viewer got %d for %s", code, p)
		}
	}
	a.DB.ExecContext(ctx, "UPDATE members SET role = 'admin' WHERE user_id = 2")
	for _, p := range []string{"/members/1/remove", "/members/1/role", "/members/2/role"} {
		if code, _ := bob.post("/o/ann-org"+p, "role", "owner"); code != 400 && code != 403 {
			t.Errorf("admin got %d for %s", code, p)
		}
	}
	if code, b := ann.post("/o/ann-org/members/1/remove"); code != 400 {
		t.Errorf("the last owner left: %d %s", code, b)
	}
	if got := func() string { c := &Ctx{R: httptest.NewRequest("GET", "/?next=//evil.test", nil)}; return next(c) }(); got != "/" {
		t.Errorf("open redirect to %s", got)
	}
}

func TestOldConfirmationLinkDoesNotConfirmNewEmail(t *testing.T) {
	a, as := boot(t)
	as("admin")
	ann := as("ann")
	ctx := context.Background()
	a.Cfg.SMTP.Host, a.Cfg.SMTP.From = "127.0.0.1", "roost@x.test"
	a.Cfg.SMTP.Port = 1
	a.DB.Exec("UPDATE users SET verified = 0 WHERE name = 'ann'")
	if err := store.Insert(ctx, a.DB, &store.Link{Hash: secret.Hash("verify" + "old"), Kind: "verify", UserID: 2, ExpiresAt: store.Now() + 1000}); err != nil {
		t.Fatal(err)
	}
	if code, b := ann.post("/account", "name", "ann", "email", "victim@x.test", "password", "long enough pw"); code != 200 {
		t.Fatal(code, b)
	}
	if code, _ := ann.get("/verify/old"); code != 404 {
		t.Errorf("the old link answered %d", code)
	}
	if n, _ := store.Int(ctx, a.DB, "SELECT count(*) FROM users WHERE email = 'victim@x.test' AND verified = 0"); n != 1 {
		t.Error("an address was confirmed by a link sent to another one")
	}
	if n, _ := store.Int(ctx, a.DB, "SELECT count(*) FROM links WHERE kind = 'verify' AND user_id = 2"); n != 1 {
		t.Errorf("%d links for the new address, want 1", n)
	}
}

func TestProxyAddress(t *testing.T) {
	s := &Server{app: &app.App{Cfg: &config.Config{TrustProxy: true}}}
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Add("X-Forwarded-For", "1.1.1.1")
	r.Header.Add("X-Forwarded-For", "2.2.2.2")
	if got := s.ip(r); got != "2.2.2.2" {
		t.Errorf("trusted the visitor's own header: %s", got)
	}
}

func TestSmallThings(t *testing.T) {
	a, as := boot(t)
	ann := as("ann")
	ctx := context.Background()
	o, _ := store.One[store.Org](ctx, a.DB, "WHERE id = 1")
	u, _ := store.One[store.User](ctx, a.DB, "WHERE id = 1")
	for range perPage + 1 {
		if _, err := a.SavePost(ctx, &o, &u, 0, app.PostInput{Text: "needle & thread"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, b := ann.get("/o/ann-org/posts?tab=drafts&q=needle+%26"); !strings.Contains(b, "page=2&q=needle%20%26") {
		t.Error("the next page forgot the search")
	}
	req, _ := http.NewRequest("POST", ann.base+"/o/ann-org/posts/abc", strings.NewReader(`{"text":"x"}`))
	req.Header.Set("X-CSRF-Token", ann.csrf)
	req.Header.Set("Accept", "application/json")
	if res, err := ann.Do(req); err != nil || res.StatusCode != 404 {
		t.Error("a bad post ID was accepted", res, err)
	}

	m := &store.Media{OrgID: 1, Key: "abc.jpg", Mime: "image/jpeg"}
	store.Insert(ctx, a.DB, m)
	a.SaveBrand(ctx, store.Brand{OrgID: 1, Name: "N", AvatarID: m.ID, BannerID: m.ID})
	if code, b := ann.post("/o/ann-org/media/1/delete"); code != 200 {
		t.Fatal(code, b)
	}
	if b, _ := a.Brand(ctx, 1); b.AvatarID != 0 || b.BannerID != 0 || b.Name != "N" {
		t.Errorf("%+v", b)
	}

	bob := as("bob")
	a.DB.Exec("INSERT INTO posts (org_id, user_id, body, status, created_at, updated_at) VALUES (1, 2, 'by bob', 'draft', 0, 0)")
	a.DB.Exec("DELETE FROM orgs WHERE id = 2")
	if code, b := bob.post("/account/delete", "password", "long enough pw"); code != 200 {
		t.Fatal(code, b)
	}
	as("eve")
	if ps, err := a.Posts(ctx, "WHERE body = 'by bob'"); err != nil || len(ps) != 1 || ps[0].Author != "" {
		t.Error("a new user took over old posts", ps, err)
	}

	a.Cfg.URL = "https://social.example.com"
	for origin, want := range map[string]int{"https://social.example.com": 200, "https://evil.test": 403} {
		if code, b := as("").do("POST", "/login", url.Values{"email": {"ann@x.test"}, "password": {"long enough pw"}}, map[string]string{"Origin": origin, "Accept": "application/json"}); code != want {
			t.Errorf("%s: %d %s", origin, code, b)
		}
	}
}
