// Package server is the web interface and the REST API.
package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kohanmathers/roost/internal/app"
	"github.com/kohanmathers/roost/internal/media"
	"github.com/kohanmathers/roost/internal/secret"
	"github.com/kohanmathers/roost/internal/store"
)

type Server struct {
	app     *app.App
	web     fs.FS
	dev     bool
	version string
	mu      sync.Mutex
	pages   map[string]*template.Template
	hits    map[string]*bucket
	mux     *http.ServeMux
}

type bucket struct {
	n     int
	reset time.Time
}

type Ctx struct {
	context.Context
	W       http.ResponseWriter
	R       *http.Request
	User    *store.User
	Session *store.Session
	Org     *store.Org
	Role    string
	API     bool
}

type handler func(*Ctx) error

const cookieName = "roost_session"

func New(a *app.App, web fs.FS, dev bool, version string) (*Server, error) {
	s := &Server{app: a, web: web, dev: dev, version: version, pages: map[string]*template.Template{}, hits: map[string]*bucket{}, mux: http.NewServeMux()}
	if err := s.parse(); err != nil {
		return nil, err
	}
	s.routes()
	return s, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data: blob: https:; media-src 'self' blob:; style-src 'self' 'unsafe-inline'; script-src 'self'; object-src 'none'; base-uri 'self'; frame-ancestors 'none'")
	if s.app.Cfg.Secure() {
		h.Set("Strict-Transport-Security", "max-age=31536000")
	}
	s.mux.ServeHTTP(w, r)
}

func (s *Server) routes() {
	m := s.mux
	pub := func(p string, h handler) { m.HandleFunc(p, s.wrap(h, "", false)) }
	user := func(p string, h handler) { m.HandleFunc(p, s.wrap(h, "user", false)) }
	admin := func(p string, h handler) { m.HandleFunc(p, s.wrap(h, "site-admin", false)) }
	org := func(p, role string, h handler) {
		method, path, _ := strings.Cut(p, " ")
		m.HandleFunc(method+" /o/{org}"+path, s.wrap(h, role, false))
	}
	api := func(p, role string, h handler) {
		method, path, _ := strings.Cut(p, " ")
		m.HandleFunc(method+" /api/v1"+path, s.wrap(h, role, true))
	}

	static, _ := fs.Sub(s.web, "static")
	files := http.StripPrefix("/static/", http.FileServerFS(static))
	m.HandleFunc("GET /static/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("v") && !s.dev {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		files.ServeHTTP(w, r)
	})
	m.HandleFunc("GET /media/{name}", s.serveMedia)
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := s.app.DB.PingContext(r.Context()); err != nil {
			http.Error(w, "database unavailable", 503)
			return
		}
		w.Write([]byte("ok\n"))
	})
	m.HandleFunc("POST /stripe/webhook", s.stripeWebhook)

	pub("GET /{$}", s.home)
	pub("GET /login", s.loginPage)
	pub("POST /login", s.login)
	pub("GET /register", s.registerPage)
	pub("POST /register", s.register)
	pub("GET /forgot", func(c *Ctx) error { return s.render(c, "forgot", "Forgot password", nil) })
	pub("POST /forgot", s.forgot)
	pub("GET /reset/{token}", s.resetPage)
	pub("POST /reset/{token}", s.reset)
	pub("GET /verify/{token}", s.verify)
	pub("GET /invite/{token}", s.invitePage)
	user("POST /invite/{token}", s.acceptInvite)
	user("POST /logout", s.logout)
	user("GET /account", s.accountPage)
	user("POST /account", s.saveAccount)
	user("POST /account/password", s.changePassword)
	user("POST /account/verify", s.resendVerify)
	user("POST /account/delete", s.deleteAccount)
	user("GET /orgs/new", func(c *Ctx) error { return s.render(c, "new_org", "New organisation", zones) })
	user("POST /orgs/new", s.createOrg)
	user("GET /oauth/{platform}/callback", s.oauthCallback)

	org("GET /{$}", "viewer", s.dashboard)
	org("GET /calendar", "viewer", s.calendar)
	org("GET /posts", "viewer", s.postsPage)
	org("GET /posts/{id}", "viewer", s.postPage)
	org("GET /compose", "editor", s.compose)
	org("POST /posts", "editor", s.savePost)
	org("POST /posts/{id}", "editor", s.savePost)
	org("POST /posts/{id}/delete", "editor", s.deletePost)
	org("POST /posts/{id}/move", "editor", s.movePost)
	org("POST /posts/{id}/retry", "editor", s.retryPost)
	org("GET /media", "viewer", s.mediaPage)
	org("GET /media.json", "viewer", s.listMedia)
	org("POST /media", "editor", s.upload)
	org("POST /media/{id}", "editor", s.saveMedia)
	org("POST /media/{id}/delete", "editor", s.deleteMedia)
	org("GET /channels", "viewer", s.channels)
	org("GET /connect/{platform}", "admin", s.connectPage)
	org("POST /connect/{platform}", "admin", s.connect)
	org("POST /connect/{platform}/app", "admin", s.saveOrgApp)
	org("POST /channels/{id}/toggle", "admin", s.toggleChannel)
	org("POST /channels/{id}/delete", "admin", s.deleteChannel)
	org("GET /channels/{id}/choices/{field}", "editor", s.choices)
	org("GET /channels/{id}/creator", "editor", s.creator)
	org("GET /brand", "viewer", s.brandPage)
	org("POST /brand", "admin", s.saveBrand)
	org("POST /brand/{id}/sync", "admin", s.syncBrand)
	org("POST /brand/{id}/override", "admin", s.overrideBrand)
	org("POST /brand/{id}/done", "admin", s.brandDone)
	org("GET /brand/{id}/{part}", "viewer", s.brandImage)
	org("GET /queue", "viewer", s.queuePage)
	org("POST /queue", "editor", s.addSlots)
	org("POST /queue/{id}/delete", "editor", s.deleteSlot)
	org("GET /feeds", "viewer", s.feedsPage)
	org("POST /feeds", "admin", s.addFeed)
	org("POST /feeds/{id}/toggle", "admin", s.toggleFeed)
	org("POST /feeds/{id}/delete", "admin", s.deleteFeed)
	org("GET /webhooks", "admin", s.webhooksPage)
	org("POST /webhooks", "admin", s.addWebhook)
	org("POST /webhooks/{id}/test", "admin", s.testWebhook)
	org("POST /webhooks/{id}/toggle", "admin", s.toggleWebhook)
	org("POST /webhooks/{id}/delete", "admin", s.deleteWebhook)
	org("GET /analytics", "viewer", s.analytics)
	org("GET /settings", "viewer", s.settingsPage)
	org("POST /settings", "admin", s.saveSettings)
	org("POST /invites", "admin", s.invite)
	org("POST /invites/{id}/delete", "admin", s.deleteInvite)
	org("POST /members/{id}/role", "admin", s.setRole)
	org("POST /members/{id}/remove", "viewer", s.removeMember)
	org("POST /tokens", "editor", s.createToken)
	org("POST /tokens/{id}/delete", "editor", s.deleteToken)
	org("GET /billing", "admin", s.billingPage)
	org("POST /billing/checkout", "owner", s.checkout)
	org("POST /billing/portal", "owner", s.portal)
	org("POST /delete", "owner", s.deleteOrg)

	admin("GET /admin", s.adminPage)
	admin("POST /admin/users/{id}/{action}", s.adminUser)
	admin("POST /admin/orgs/{id}/plan", s.adminPlan)
	admin("POST /admin/platforms/{id}", s.adminPlatform)

	api("GET /me", "viewer", s.apiMe)
	api("GET /channels", "viewer", s.apiChannels)
	api("GET /posts", "viewer", s.apiPosts)
	api("POST /posts", "editor", s.savePost)
	api("GET /posts/{id}", "viewer", s.apiPost)
	api("PUT /posts/{id}", "editor", s.savePost)
	api("DELETE /posts/{id}", "editor", s.deletePost)
	api("GET /media", "viewer", s.listMedia)
	api("POST /media", "editor", s.upload)
	api("DELETE /media/{id}", "editor", s.deleteMedia)
	api("GET /queue/next", "viewer", s.apiNext)

	pub("/", func(*Ctx) error { return app.ErrNotFound })
}

func (s *Server) wrap(h handler, need string, api bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c := &Ctx{Context: r.Context(), W: w, R: r, API: api}
		err := func() (err error) {
			defer func() {
				if v := recover(); v != nil {
					if v == http.ErrAbortHandler {
						panic(v)
					}
					slog.Error("handler panicked", "path", r.URL.Path, "panic", v)
					err = errors.New("panic")
				}
			}()
			if api {
				if err := s.token(c); err != nil {
					return err
				}
			} else {
				if err := s.session(c); err != nil {
					return err
				}
				if r.Method == "POST" {
					if err := s.csrf(c); err != nil {
						return err
					}
				}
			}
			if need != "" && c.User == nil {
				if r.Method == "GET" && !c.wantsJSON() {
					http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
					return nil
				}
				return &app.Error{Msg: "Log in first", Status: 401}
			}
			switch need {
			case "", "user":
			case "site-admin":
				if !c.User.IsAdmin {
					return app.ErrNotFound
				}
			default:
				if !api {
					o, err := store.One[store.Org](c, s.app.DB, "WHERE slug = ?", r.PathValue("org"))
					if err != nil {
						return missing(err)
					}
					c.Org = &o
				}
				mem, err := store.One[store.Member](c, s.app.DB, "WHERE org_id = ? AND user_id = ?", c.Org.ID, c.User.ID)
				if err != nil {
					return missing(err)
				}
				c.Role = mem.Role
				if !app.RoleAtLeast(c.Role, need) {
					return &app.Error{Msg: "Your role in this organisation doesn't allow that", Status: 403}
				}
			}
			return h(c)
		}()
		if err != nil {
			s.fail(c, err)
		}
	}
}

func (s *Server) session(c *Ctx) error {
	ck, err := c.R.Cookie(cookieName)
	if err != nil {
		return nil
	}
	ses, err := store.One[store.Session](c, s.app.DB, "WHERE hash = ? AND expires_at > ?", secret.Hash(ck.Value), store.Now())
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	u, err := store.One[store.User](c, s.app.DB, "WHERE id = ? AND suspended = 0", ses.UserID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	c.User, c.Session = &u, &ses
	return nil
}

func (s *Server) token(c *Ctx) error {
	bad := &app.Error{Msg: "Send a valid token as \"Authorization: Bearer <token>\"", Status: 401}
	t, ok := strings.CutPrefix(c.R.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return bad
	}
	at, err := store.One[store.APIToken](c, s.app.DB, "WHERE hash = ?", secret.Hash(strings.TrimSpace(t)))
	if err != nil {
		if !s.allow("badtoken:"+s.ip(c.R), 30, time.Minute) {
			return tooMany
		}
		return bad
	}
	if !s.allow("api:"+strconv.FormatInt(at.ID, 10), 300, time.Minute) {
		return tooMany
	}
	u, err := store.One[store.User](c, s.app.DB, "WHERE id = ? AND suspended = 0", at.UserID)
	if err != nil {
		return bad
	}
	o, err := store.One[store.Org](c, s.app.DB, "WHERE id = ?", at.OrgID)
	if err != nil {
		return bad
	}
	c.User, c.Org = &u, &o
	if now := store.Now(); now-at.LastUsed > 60 {
		s.app.DB.ExecContext(c, "UPDATE api_tokens SET last_used = ? WHERE id = ?", now, at.ID)
	}
	return nil
}

func (s *Server) csrf(c *Ctx) error {
	bad := &app.Error{Msg: "This page is out of date. Reload it and try again.", Status: 403}
	if c.Session == nil {
		if site := c.R.Header.Get("Sec-Fetch-Site"); site == "cross-site" || site == "same-site" {
			return bad
		}
		if o := c.R.Header.Get("Origin"); o != "" {
			if u, err := url.Parse(o); err != nil || !s.ownHost(c.R, u.Host) {
				return bad
			}
		}
		c.R.Body = http.MaxBytesReader(c.W, c.R.Body, 1<<20)
		return nil
	}
	got := c.R.Header.Get("X-CSRF-Token")
	if got == "" {
		if strings.HasPrefix(c.R.Header.Get("Content-Type"), "multipart/") {
			return bad
		}
		c.R.Body = http.MaxBytesReader(c.W, c.R.Body, 1<<20)
		got = c.R.PostFormValue("_csrf")
	}
	if !secret.Equal(got, c.Session.CSRF) {
		return bad
	}
	return nil
}

func (s *Server) ownHost(r *http.Request, host string) bool {
	u, err := url.Parse(s.app.Cfg.URL)
	return host == r.Host || err == nil && host == u.Host
}

var tooMany = &app.Error{Msg: "Too many attempts. Wait a minute and try again.", Status: 429}

func (s *Server) allow(key string, n int, per time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if len(s.hits) > 20000 {
		for k, b := range s.hits {
			if now.After(b.reset) {
				delete(s.hits, k)
			}
		}
	}
	b := s.hits[key]
	if b == nil || now.After(b.reset) {
		b = &bucket{reset: now.Add(per)}
		s.hits[key] = b
	}
	b.n++
	return b.n <= n
}

func (s *Server) ip(r *http.Request) string {
	if s.app.Cfg.TrustProxy {
		if l := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ","); strings.TrimSpace(l[len(l)-1]) != "" {
			return strings.TrimSpace(l[len(l)-1])
		}
	}
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return h
}

func missing(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return app.ErrNotFound
	}
	return err
}

func (c *Ctx) wantsJSON() bool {
	return c.API || strings.Contains(c.R.Header.Get("Accept"), "application/json")
}

func (c *Ctx) json(status int, v any) error {
	c.W.Header().Set("Content-Type", "application/json")
	c.W.Header().Set("Cache-Control", "no-store")
	c.W.WriteHeader(status)
	return json.NewEncoder(c.W).Encode(v)
}

func (c *Ctx) id(name string) int64 {
	n, _ := strconv.ParseInt(c.R.PathValue(name), 10, 64)
	return n
}

func (c *Ctx) form(k string) string { return strings.TrimSpace(c.R.PostFormValue(k)) }

func (c *Ctx) decode(v any) error {
	c.R.Body = http.MaxBytesReader(c.W, c.R.Body, 2<<20)
	if err := json.NewDecoder(c.R.Body).Decode(v); err != nil {
		return app.Fail("The request is not valid JSON")
	}
	return nil
}

func (c *Ctx) url(path string) string { return "/o/" + c.Org.Slug + path }

func (c *Ctx) flash(kind, msg string) {
	http.SetCookie(c.W, &http.Cookie{Name: "roost_flash", Value: url.QueryEscape(kind + "|" + msg), Path: "/", MaxAge: 60, HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

func (c *Ctx) done(path, msg string) error {
	if c.wantsJSON() {
		return c.json(200, map[string]any{"ok": true, "message": msg})
	}
	if msg != "" {
		c.flash("ok", msg)
	}
	http.Redirect(c.W, c.R, path, http.StatusSeeOther)
	return nil
}

func (s *Server) fail(c *Ctx, err error) {
	var ae *app.Error
	var big *http.MaxBytesError
	status, msg := 500, "Something went wrong on the server"
	switch {
	case errors.As(err, &ae):
		status, msg = ae.Status, ae.Msg
	case errors.As(err, &big):
		status, msg = 413, "That is too large"
	case errors.Is(err, context.Canceled):
		return
	default:
		slog.Error("request failed", "method", c.R.Method, "path", c.R.URL.Path, "err", err)
	}
	if c.wantsJSON() {
		c.json(status, map[string]string{"error": msg})
		return
	}
	if c.R.Method == "POST" && c.Session != nil && status != 500 {
		if ref, err := url.Parse(c.R.Referer()); err == nil && s.ownHost(c.R, ref.Host) && ref.Path != "" {
			c.flash("error", msg)
			http.Redirect(c.W, c.R, ref.RequestURI(), http.StatusSeeOther)
			return
		}
	}
	c.Org = nil
	if rerr := s.renderStatus(c, status, "error", http.StatusText(status), map[string]any{"Status": status, "Message": msg}); rerr != nil {
		http.Error(c.W, msg, status)
	}
}

type Page struct {
	Title, Flash, FlashKind, CSRF, Path, Version, Role string
	App                                                *app.App
	User                                               *store.User
	Org                                                *store.Org
	Orgs                                               []store.Org
	Billing                                            bool
	Data                                               any
}

func (p *Page) Can(role string) bool { return p.Org != nil && app.RoleAtLeast(p.Role, role) }
func (p *Page) U(path string) string { return "/o/" + p.Org.Slug + path }
func (p *Page) On(path string) bool {
	rest := strings.TrimPrefix(p.Path, "/o/"+p.Org.Slug)
	return rest == path || path != "/" && strings.HasPrefix(rest, path+"/")
}
func (p *Page) Time(n int64) string  { return s2(n, p.Org, "Mon 2 Jan 2006, 15:04") }
func (p *Page) Clock(n int64) string { return s2(n, p.Org, "15:04") }

func s2(n int64, o *store.Org, f string) string {
	if n == 0 {
		return ""
	}
	loc := time.UTC
	if o != nil {
		loc = app.Location(o)
	}
	return time.Unix(n, 0).In(loc).Format(f)
}

func (s *Server) parse() error {
	names, err := fs.Glob(s.web, "templates/pages/*.html")
	if err != nil {
		return err
	}
	pages := map[string]*template.Template{}
	for _, n := range names {
		t, err := template.New("layout.html").Funcs(s.funcs()).ParseFS(s.web, "templates/layout.html", "templates/partials/*.html", n)
		if err != nil {
			return err
		}
		pages[strings.TrimSuffix(n[strings.LastIndex(n, "/")+1:], ".html")] = t
	}
	s.mu.Lock()
	s.pages = pages
	s.mu.Unlock()
	return nil
}

func (s *Server) render(c *Ctx, page, title string, data any) error {
	return s.renderStatus(c, 200, page, title, data)
}

func (s *Server) renderStatus(c *Ctx, status int, page, title string, data any) error {
	if s.dev {
		if err := s.parse(); err != nil {
			http.Error(c.W, err.Error(), 500)
			return nil
		}
	}
	p := &Page{Title: title, App: s.app, User: c.User, Org: c.Org, Role: c.Role, Data: data, Path: c.R.URL.Path, Version: s.version, Billing: s.app.Cfg.Billing.Enabled}
	if c.Session != nil {
		p.CSRF = c.Session.CSRF
		var err error
		if p.Orgs, err = s.orgs(c, c.User.ID); err != nil {
			return err
		}
	}
	if ck, err := c.R.Cookie("roost_flash"); err == nil {
		if v, err := url.QueryUnescape(ck.Value); err == nil {
			p.FlashKind, p.Flash, _ = strings.Cut(v, "|")
		}
		http.SetCookie(c.W, &http.Cookie{Name: "roost_flash", Path: "/", MaxAge: -1})
	}
	s.mu.Lock()
	t := s.pages[page]
	s.mu.Unlock()
	if t == nil {
		return fmt.Errorf("no template %q", page)
	}
	var b bytes.Buffer
	if err := t.Execute(&b, p); err != nil {
		return err
	}
	c.W.Header().Set("Content-Type", "text/html; charset=utf-8")
	if c.User != nil {
		c.W.Header().Set("Cache-Control", "no-store")
	}
	c.W.WriteHeader(status)
	_, err := b.WriteTo(c.W)
	return err
}

func (s *Server) orgs(ctx context.Context, user int64) ([]store.Org, error) {
	return store.All[store.Org](ctx, s.app.DB, "WHERE id IN (SELECT org_id FROM members WHERE user_id = ?) ORDER BY name COLLATE NOCASE", user)
}

/* ---------- files and Stripe ---------- */

func (s *Server) serveMedia(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !media.Valid(name) {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", map[string]string{"jpg": "image/jpeg", "png": "image/png", "gif": "image/gif", "webp": "image/webp", "mp4": "video/mp4", "mov": "video/quicktime", "webm": "video/webm"}[name[strings.LastIndex(name, ".")+1:]])
	h.Set("Cache-Control", "public, max-age=31536000, immutable")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Cross-Origin-Resource-Policy", "cross-origin")
	http.ServeFile(w, r, s.app.Media.Path(name))
}

func (s *Server) stripeWebhook(w http.ResponseWriter, r *http.Request) {
	var b bytes.Buffer
	if _, err := b.ReadFrom(http.MaxBytesReader(w, r.Body, 1<<20)); err != nil {
		http.Error(w, "too large", 413)
		return
	}
	if err := s.app.StripeEvent(r.Context(), r.Header.Get("Stripe-Signature"), b.Bytes()); err != nil {
		slog.Error("Stripe webhook failed", "err", err)
		var ae *app.Error
		status := 500
		if errors.As(err, &ae) {
			status = ae.Status
		}
		http.Error(w, "not processed", status)
		return
	}
	w.WriteHeader(204)
}
