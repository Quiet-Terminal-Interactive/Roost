package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kohanmathers/roost/internal/app"
	"github.com/kohanmathers/roost/internal/config"
	"github.com/kohanmathers/roost/internal/store"
)

type fakeX struct {
	mu    sync.Mutex
	users []string
	posts int
	fail  bool
}

func (f *fakeX) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	code, out := 200, `{}`
	switch r.URL.Path {
	case "/2/oauth2/token":
		b, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(r.Header.Get("Authorization"), "Basic "))
		f.users = append(f.users, string(b))
		out = `{"access_token":"t","refresh_token":"r","expires_in":7200}`
	case "/2/users/me":
		out = `{"data":{"id":"9","name":"Ann","username":"ann"}}`
	case "/2/tweets":
		if f.fail {
			code, out = 403, `{"detail":"no"}`
			break
		}
		f.posts++
		code, out = 201, fmt.Sprintf(`{"data":{"id":"%d"}}`, f.posts)
	}
	return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(out)), Request: r}, nil
}

func TestOwnXApp(t *testing.T) {
	a, as := boot(t)
	f := &fakeX{}
	a.HTTP.Transport = f
	a.Cfg.Billing.Enabled = true
	a.Cfg.Platforms["x"] = config.App{ClientID: "server", ClientSecret: "s1"}
	ann, bob := as("ann"), as("bob")
	ann.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.Run(ctx); close(done) }()
	t.Cleanup(func() { stop(); <-done })

	connect := func() string {
		t.Helper()
		req, _ := http.NewRequest("POST", ann.base+"/o/ann-org/connect/x", nil)
		req.Header.Set("X-CSRF-Token", ann.csrf)
		res, err := ann.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		to, _ := url.Parse(res.Header.Get("Location"))
		ann.get("/oauth/x/callback?code=c&state=" + url.QueryEscape(to.Query().Get("state")))
		return to.Query().Get("client_id")
	}
	used := func() int64 {
		n, _ := store.Int(context.Background(), a.DB, "SELECT coalesce(sum(n), 0) FROM usage WHERE kind = 'x'")
		return n
	}
	post := func(text string) (string, string) {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"text": text, "channels": []int{1}, "action": "now"})
		req, _ := http.NewRequest("POST", ann.base+"/o/ann-org/posts", strings.NewReader(string(b)))
		req.Header.Set("X-CSRF-Token", ann.csrf)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		res, err := ann.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode >= 300 {
			t.Fatal(res.StatusCode, string(body))
		}
		for range 200 {
			tg, err := store.One[store.Target](context.Background(), a.DB, "WHERE 1 = 1 ORDER BY id DESC")
			if err == nil && (tg.Status == "published" || tg.Status == "failed") {
				return tg.Status, tg.Error
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("never finished")
		return "", ""
	}
	parts := func(n int) string { return strings.TrimSuffix(strings.Repeat("hi\n---\n", n), "\n---\n") }

	if id := connect(); id != "server" {
		t.Fatal("connected through", id)
	}
	if s, e := post(parts(8)); s != "published" || used() != 8 {
		t.Fatal(s, e, used())
	}
	if s, e := post(parts(3)); s != "failed" || !strings.Contains(e, "10 X posts a month") || !strings.Contains(e, "own developer app") || used() != 8 {
		t.Error("over the limit:", s, e, used())
	}
	f.fail = true
	if s, _ := post("hi"); s != "failed" || used() != 8 {
		t.Error("a failed post was counted", s, used())
	}
	f.fail = false

	if c, _ := bob.post("/o/ann-org/connect/x/app", "client_id", "evil", "client_secret", "e"); c != 404 {
		t.Error("outsider set the app", c)
	}
	if c, _ := ann.post("/o/ann-org/connect/x/app", "client_id", "mine"); c != 400 {
		t.Error("app without a secret", c)
	}
	if c, b := ann.post("/o/ann-org/connect/x/app", "client_id", "mine", "client_secret", "s2"); c != 200 {
		t.Fatal(c, b)
	}
	if _, b := ann.get("/o/ann-org/connect/x"); strings.Contains(b, "s2\"") || !strings.Contains(b, "bills you directly") {
		t.Error("connect page")
	}
	if s, _ := post(parts(3)); s != "failed" {
		t.Error("the server's app went over the limit")
	}
	if id := connect(); id != "mine" || f.users[len(f.users)-1] != "mine:s2" {
		t.Fatal("reconnected through", id, f.users)
	}
	if s, e := post(parts(12)); s != "published" || used() != 8 {
		t.Error("own app should have no limit:", s, e, used())
	}
	acc, _ := store.One[store.Account](context.Background(), a.DB, "WHERE id = 1")
	plain, _ := a.Box.Open(acc.Creds)
	var cr map[string]any
	json.Unmarshal([]byte(plain), &cr)
	cr["expires"] = store.Now() - 10
	b, _ := json.Marshal(cr)
	a.DB.Exec("UPDATE accounts SET creds = ? WHERE id = 1", a.Box.Seal(string(b)))
	n := len(f.users)
	if _, err := a.Creds(context.Background(), 1); err != nil || len(f.users) != n+1 || f.users[n] != "mine:s2" {
		t.Error("renewed with", f.users[n:], err)
	}
	if c, _ := ann.post("/o/ann-org/connect/x/app", "remove", "1"); c != 200 {
		t.Error(c)
	}
	sent := f.posts
	if s, e := post("hi"); s != "failed" || f.posts != sent {
		t.Error("posted with a removed app", s, e)
	}
	if acc, _ = store.One[store.Account](context.Background(), a.DB, "WHERE id = 1"); !strings.Contains(acc.Error, "Reconnect") {
		t.Error("channel not marked:", acc.Error)
	}
	if !app.CanBringApp("x") || app.CanBringApp("tiktok") {
		t.Error("only X takes own apps")
	}
}

func TestXLimitTogether(t *testing.T) {
	a, as := boot(t)
	as("ann")
	f := &fakeX{}
	a.HTTP.Transport = f
	a.Cfg.Billing.Enabled = true
	a.Cfg.Platforms["x"] = config.App{ClientID: "server", ClientSecret: "s"}
	ctx := context.Background()
	acc := &store.Account{OrgID: 1, Platform: "x", RemoteID: "1", Name: "X", Creds: a.Box.Seal(`{"access":"t"}`), Enabled: true}
	if err := store.Insert(ctx, a.DB, acc); err != nil {
		t.Fatal(err)
	}
	for i := range 25 {
		now := store.Now()
		p := &store.Post{OrgID: 1, Body: fmt.Sprint("post ", i), Status: "scheduled", ScheduledAt: now - 1, CreatedAt: now, UpdatedAt: now}
		if err := store.Insert(ctx, a.DB, p); err != nil {
			t.Fatal(err)
		}
		if _, err := a.DB.Exec("INSERT INTO targets (post_id, account_id) VALUES (?, 1)", p.ID); err != nil {
			t.Fatal(err)
		}
	}
	run, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { a.Run(run); close(done) }()
	for range 300 {
		if n, _ := store.Int(ctx, a.DB, "SELECT count(*) FROM targets WHERE status IN ('pending', 'publishing')"); n == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	stop()
	<-done
	if f.posts != 10 {
		t.Errorf("%d posts went out at once with a limit of 10", f.posts)
	}
}
