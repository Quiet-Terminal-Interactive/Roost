package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kohanmathers/roost/internal/app"
	"github.com/kohanmathers/roost/internal/config"
	"github.com/kohanmathers/roost/internal/netsafe"
	"github.com/kohanmathers/roost/internal/platform"
	"github.com/kohanmathers/roost/internal/secret"
	"github.com/kohanmathers/roost/internal/store"
)

type offer struct {
	platform.Info
	Ready bool
}

func (s *Server) channels(c *Ctx) error {
	accs, err := s.accounts(c)
	if err != nil {
		return err
	}
	var list []offer
	for _, p := range platform.All {
		list = append(list, offer{p.Info(), s.app.Available(p.Info()) || app.CanBringApp(p.Info().ID)})
	}
	return s.render(c, "channels", "Channels", map[string]any{"Accounts": accs, "Platforms": list})
}

func (s *Server) platformOf(c *Ctx) (platform.Provider, error) {
	p, ok := platform.Get(c.R.PathValue("platform"))
	if !ok {
		return nil, app.ErrNotFound
	}
	own, err := s.app.OrgApp(c, c.Org.ID, p.Info().ID)
	if err != nil {
		return nil, err
	}
	if own.ClientID == "" && !s.app.Available(p.Info()) {
		return nil, &app.Error{Msg: p.Info().Name + " isn't set up on this server yet. Its administrator needs to add a developer app first.", Status: 409}
	}
	return p, nil
}

func (s *Server) connectPage(c *Ctx) error {
	p, ok := platform.Get(c.R.PathValue("platform"))
	if ok && app.CanBringApp(p.Info().ID) {
		i := p.Info()
		own, err := s.app.OrgApp(c, c.Org.ID, i.ID)
		if err != nil {
			return err
		}
		limit := s.app.Cfg.PlanFor(c.Org.Plan).X
		return s.render(c, "connect", "Connect "+i.Name, map[string]any{"Info": i, "Bring": true, "Shared": s.app.Available(i), "Limit": limit,
			"Own": own.ClientID, "Metrics": own.Metrics != nil && *own.Metrics, "Callback": s.callback(i.ID)})
	}
	p, err := s.platformOf(c)
	if err != nil {
		return err
	}
	return s.render(c, "connect", "Connect "+p.Info().Name, map[string]any{"Info": p.Info(), "Shared": true})
}

func (s *Server) saveOrgApp(c *Ctx) error {
	p, ok := platform.Get(c.R.PathValue("platform"))
	if !ok || !app.CanBringApp(p.Info().ID) {
		return app.ErrNotFound
	}
	i := p.Info()
	if c.form("remove") != "" {
		if err := s.app.SetOrgApp(c, c.Org.ID, i.ID, config.App{}); err != nil {
			return err
		}
		return c.done(c.url("/connect/"+i.ID), "Your "+i.Name+" app was removed. Reconnect any channels that used it.")
	}
	old, err := s.app.OrgApp(c, c.Org.ID, i.ID)
	if err != nil {
		return err
	}
	on := c.form("metrics") != ""
	n := config.App{ClientID: c.form("client_id"), ClientSecret: c.form("client_secret"), Metrics: &on}
	if n.ClientSecret == "" && n.ClientID == old.ClientID {
		n.ClientSecret = old.ClientSecret
	}
	if n.ClientID == "" || n.ClientSecret == "" {
		return app.Fail("Enter the client ID and the client secret")
	}
	if len(n.ClientID) > 300 || len(n.ClientSecret) > 300 {
		return app.Fail("That client ID or secret is too long")
	}
	if err := s.app.SetOrgApp(c, c.Org.ID, i.ID, n); err != nil {
		return err
	}
	return c.done(c.url("/connect/"+i.ID), "Saved. Now connect your channel, or reconnect it if it's already here, to use your app.")
}

func (s *Server) callback(id string) string { return s.app.Cfg.URL + "/oauth/" + id + "/callback" }

func (s *Server) connect(c *Ctx) error {
	p, err := s.platformOf(c)
	if err != nil {
		return err
	}
	if !c.User.Verified {
		return &app.Error{Msg: "Confirm your email address before connecting channels. You can resend the link from Account settings.", Status: 403}
	}
	if !s.allow("connect:"+strconv.FormatInt(c.User.ID, 10), 30, 10*time.Minute) {
		return tooMany
	}
	i := p.Info()
	fields := map[string]string{}
	for _, f := range i.Fields {
		fields[f.Name] = c.form(f.Name)
		if fields[f.Name] == "" {
			fields[f.Name] = f.Default
		}
		if f.Required && fields[f.Name] == "" {
			return app.Fail("%s is required", f.Label)
		}
	}
	ctx, cancel := context.WithTimeout(c, time.Minute)
	defer cancel()
	if o, ok := p.(platform.OAuther); ok {
		req := &platform.AuthRequest{Redirect: s.callback(i.ID), State: secret.Token(32), Verifier: secret.Token(48), Fields: fields}
		env, own, err := s.app.ConnectEnv(ctx, c.Org.ID, i.ID)
		if err != nil {
			return err
		}
		to, err := o.AuthURL(ctx, env, req)
		if err != nil {
			return app.Fail("Could not start: %v", err)
		}
		b, _ := json.Marshal(map[string]any{"verifier": req.Verifier, "extra": req.Extra, "own": own})
		if err := store.Insert(c, s.app.DB, &store.OAuthState{Hash: secret.Hash(req.State), OrgID: c.Org.ID, UserID: c.User.ID, Platform: i.ID, Data: s.app.Box.Seal(string(b)), ExpiresAt: store.Now() + 1200}); err != nil {
			return err
		}
		http.Redirect(c.W, c.R, to, http.StatusSeeOther)
		return nil
	}
	acc, err := p.(platform.Connector).Connect(ctx, s.app.Env, fields)
	if err != nil {
		return app.Fail("Could not connect: %v", err)
	}
	if _, err := s.app.SaveAccounts(c, c.Org, i.ID, []platform.Account{acc}); err != nil {
		return err
	}
	return c.done(c.url("/channels"), acc.Name+" is connected.")
}

func (s *Server) oauthCallback(c *Ctx) error {
	p, ok := platform.Get(c.R.PathValue("platform"))
	if !ok {
		return app.ErrNotFound
	}
	o, ok := p.(platform.OAuther)
	if !ok {
		return app.ErrNotFound
	}
	hash := secret.Hash(c.R.FormValue("state"))
	st, err := store.One[store.OAuthState](c, s.app.DB, "WHERE hash = ? AND platform = ? AND user_id = ? AND expires_at > ?", hash, p.Info().ID, c.User.ID, store.Now())
	if err != nil {
		return &app.Error{Msg: "That sign-in has expired. Start again from the Channels page.", Status: 400}
	}
	if n, err := store.Exec(c, s.app.DB, "DELETE FROM oauth_states WHERE hash = ?", hash); err != nil || n == 0 {
		return &app.Error{Msg: "That sign-in was already used", Status: 400}
	}
	org, err := store.One[store.Org](c, s.app.DB, "WHERE id = ?", st.OrgID)
	if err != nil {
		return missing(err)
	}
	mem, err := store.One[store.Member](c, s.app.DB, "WHERE org_id = ? AND user_id = ?", org.ID, c.User.ID)
	if err != nil || !app.RoleAtLeast(mem.Role, "admin") {
		return app.ErrNotFound
	}
	c.Org, c.Role = &org, mem.Role
	back := func(msg string) error {
		c.flash("error", msg)
		http.Redirect(c.W, c.R, c.url("/channels"), http.StatusSeeOther)
		return nil
	}
	if e := c.R.FormValue("error"); e != "" {
		return back(p.Info().Name + " did not grant access: " + platform.Clip(orDefault(c.R.FormValue("error_description"), e), 200))
	}
	plain, err := s.app.Box.Open(st.Data)
	if err != nil {
		return err
	}
	var d struct {
		Verifier, Own string
		Extra         map[string]string
	}
	if err := json.Unmarshal([]byte(plain), &d); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(c, time.Minute)
	defer cancel()
	env, own, err := s.app.ConnectEnv(ctx, org.ID, p.Info().ID)
	if err != nil {
		return err
	}
	if own != d.Own {
		return back("The developer app was changed in the meantime. Connect again.")
	}
	list, err := o.Exchange(ctx, env, &platform.AuthRequest{Redirect: s.callback(p.Info().ID), Verifier: d.Verifier, Extra: d.Extra}, c.R.FormValue("code"))
	if err != nil {
		return back("Could not connect: " + err.Error())
	}
	app.MarkOwnApp(list, own)
	n, err := s.app.SaveAccounts(c, &org, p.Info().ID, list)
	if err != nil {
		var ae *app.Error
		if errors.As(err, &ae) {
			return back(ae.Msg)
		}
		return err
	}
	msg := list[0].Name + " is connected."
	if n > 1 {
		msg = strconv.Itoa(n) + " channels are connected."
	}
	return c.done(c.url("/channels"), msg)
}

func (s *Server) affect(c *Ctx, q, to, msg string) error {
	n, err := store.Exec(c, s.app.DB, q, c.id("id"), c.Org.ID)
	if err != nil {
		return err
	}
	if n == 0 {
		return app.ErrNotFound
	}
	return c.done(c.url(to), msg)
}

func (s *Server) toggleChannel(c *Ctx) error {
	return s.affect(c, "UPDATE accounts SET enabled = 1 - enabled WHERE id = ? AND org_id = ?", "/channels", "Channel updated.")
}

func (s *Server) deleteChannel(c *Ctx) error {
	if err := s.app.DeleteAccount(c, c.Org.ID, c.id("id")); err != nil {
		return err
	}
	return c.done(c.url("/channels"), "Channel disconnected. Nothing was deleted from the platform itself.")
}

func (s *Server) account(c *Ctx) (store.Account, error) {
	a, err := store.One[store.Account](c, s.app.DB, "WHERE id = ? AND org_id = ?", c.id("id"), c.Org.ID)
	return a, missing(err)
}

func (s *Server) choices(c *Ctx) error {
	a, err := s.account(c)
	if err != nil {
		return err
	}
	p, _ := platform.Get(a.Platform)
	ch, ok := p.(platform.Chooser)
	if !ok {
		return app.ErrNotFound
	}
	cr, err := s.app.Creds(c, a.ID)
	if err != nil {
		return app.Fail("%v", err)
	}
	ctx, cancel := context.WithTimeout(c, 30*time.Second)
	defer cancel()
	list, err := ch.Choices(ctx, s.app.Env, cr, c.R.PathValue("field"))
	if err != nil {
		return app.Fail("%v", err)
	}
	return c.json(200, map[string]any{"choices": list})
}

func (s *Server) creator(c *Ctx) error {
	a, err := s.account(c)
	if err != nil {
		return err
	}
	p, _ := platform.Get(a.Platform)
	cp, ok := p.(platform.Creatorer)
	if !ok {
		return app.ErrNotFound
	}
	cr, err := s.app.Creds(c, a.ID)
	if err != nil {
		return app.Fail("%v", err)
	}
	ctx, cancel := context.WithTimeout(c, 30*time.Second)
	defer cancel()
	info, err := cp.Creator(ctx, s.app.Env, cr)
	if err != nil {
		return app.Fail("%v", err)
	}
	return c.json(200, info)
}

/* ---------- brand ---------- */

func (s *Server) brandPage(c *Ctx) error {
	b, err := s.app.Brand(c, c.Org.ID)
	if err != nil {
		return err
	}
	rows, err := s.app.BrandRows(c, b)
	if err != nil {
		return err
	}
	get := func(id int64) *store.Media {
		if m, err := store.One[store.Media](c, s.app.DB, "WHERE id = ? AND org_id = ?", id, c.Org.ID); err == nil {
			return &m
		}
		return nil
	}
	return s.render(c, "brand", "Brand", map[string]any{"Brand": b, "Rows": rows, "Avatar": get(b.AvatarID), "Banner": get(b.BannerID)})
}

func (s *Server) saveBrand(c *Ctx) error {
	b := store.Brand{OrgID: c.Org.ID, Name: platform.Clip(c.form("name"), 100), Bio: strings.ReplaceAll(platform.Clip(c.form("bio"), 1000), "\r\n", "\n"), Website: c.form("website")}
	if b.Website != "" {
		if _, err := netsafe.CheckURL(b.Website); err != nil {
			return app.Fail("Enter the website as a full address, starting with https://")
		}
	}
	for f, p := range map[string]*int64{"avatar": &b.AvatarID, "banner": &b.BannerID} {
		id, _ := strconv.ParseInt(c.form(f), 10, 64)
		if id == 0 {
			continue
		}
		m, err := store.One[store.Media](c, s.app.DB, "WHERE id = ? AND org_id = ?", id, c.Org.ID)
		if err != nil || !strings.HasPrefix(m.Mime, "image/") {
			return app.Fail("Pick an image from the media library")
		}
		*p = id
	}
	if err := s.app.SaveBrand(c, b); err != nil {
		return err
	}
	return c.done(c.url("/brand"), "Brand saved. Nothing changes on your channels until you apply it.")
}

func (s *Server) syncBrand(c *Ctx) error {
	b, err := s.app.Brand(c, c.Org.ID)
	if err != nil {
		return err
	}
	if !c.User.Verified {
		return &app.Error{Msg: "Confirm your email address first", Status: 403}
	}
	ctx, cancel := context.WithTimeout(c, 2*time.Minute)
	defer cancel()
	if err := s.app.SyncBrand(ctx, b, c.id("id"), strings.Split(c.form("parts"), ",")); err != nil {
		return app.Fail("%v", err)
	}
	return c.done(c.url("/brand"), "Profile updated.")
}

func (s *Server) overrideBrand(c *Ctx) error {
	a, err := s.account(c)
	if err != nil {
		return err
	}
	if err := s.app.SaveProfileOverride(c, a.ID, platform.Clip(c.form("name"), 100), platform.Clip(c.form("bio"), 1000)); err != nil {
		return err
	}
	return c.done(c.url("/brand"), "Saved for "+a.Name+".")
}

func (s *Server) brandDone(c *Ctx) error {
	a, err := s.account(c)
	if err != nil {
		return err
	}
	if err := s.app.MarkBrandDone(c, a.ID); err != nil {
		return err
	}
	return c.done(c.url("/brand"), a.Name+" is marked as done.")
}

func (s *Server) brandImage(c *Ctx) error {
	a, err := s.account(c)
	if err != nil {
		return err
	}
	b, err := s.app.Brand(c, c.Org.ID)
	if err != nil {
		return err
	}
	p, ok := platform.Get(a.Platform)
	if !ok {
		return app.ErrNotFound
	}
	part, id, size := c.R.PathValue("part"), b.AvatarID, p.Info().Profile.Avatar
	if part == "banner" {
		id, size = b.BannerID, p.Info().Profile.Banner
	} else if part != "avatar" {
		return app.ErrNotFound
	}
	if id == 0 || size[0] == 0 {
		return app.ErrNotFound
	}
	img, err := s.app.BrandImage(c, c.Org.ID, id, size)
	if err != nil {
		return err
	}
	c.W.Header().Set("Content-Type", "image/jpeg")
	c.W.Header().Set("Content-Disposition", `attachment; filename="`+a.Platform+"-"+part+`.jpg"`)
	_, err = c.W.Write(img)
	return err
}

/* ---------- feeds ---------- */

func (s *Server) feedsPage(c *Ctx) error {
	fs, err := store.All[store.Feed](c, s.app.DB, "WHERE org_id = ? ORDER BY id", c.Org.ID)
	if err != nil {
		return err
	}
	accs, err := s.accounts(c)
	if err != nil {
		return err
	}
	type row struct {
		store.Feed
		Accounts []store.Account
	}
	var rows []row
	for _, f := range fs {
		r := row{Feed: f}
		ids := decodeIDs(f.Accounts)
		for _, a := range accs {
			if slices.Contains(ids, a.ID) {
				r.Accounts = append(r.Accounts, a)
			}
		}
		rows = append(rows, r)
	}
	return s.render(c, "feeds", "Feeds", map[string]any{"Feeds": rows, "Accounts": accs})
}

func (s *Server) addFeed(c *Ctx) error {
	if err := s.app.CheckLimit(c, c.Org, "Feeds", 1); err != nil {
		return err
	}
	u := c.form("url")
	if _, err := netsafe.CheckURL(u); err != nil {
		return app.Fail("%v", err)
	}
	mode := c.form("mode")
	if !slices.Contains([]string{"draft", "queue", "now"}, mode) {
		return app.Fail("Pick what to do with new items")
	}
	ids := []int64{}
	for _, v := range c.R.PostForm["channel"] {
		id, _ := strconv.ParseInt(v, 10, 64)
		if n, err := store.Int(c, s.app.DB, "SELECT count(*) FROM accounts WHERE id = ? AND org_id = ?", id, c.Org.ID); err != nil {
			return err
		} else if n == 1 {
			ids = append(ids, id)
		}
	}
	if mode != "draft" && len(ids) == 0 {
		return app.Fail("Pick at least one channel")
	}
	b, _ := json.Marshal(ids)
	f := store.Feed{OrgID: c.Org.ID, UserID: c.User.ID, URL: u, Template: orDefault(c.form("template"), "{title}\n\n{link}"), Mode: mode, Accounts: string(b)}
	if err := s.app.AddFeed(c, &f); err != nil {
		return err
	}
	return c.done(c.url("/feeds"), f.Title+" was added. Items published from now on will be picked up.")
}

func (s *Server) toggleFeed(c *Ctx) error {
	return s.affect(c, "UPDATE feeds SET enabled = 1 - enabled WHERE id = ? AND org_id = ?", "/feeds", "Feed updated.")
}

func (s *Server) deleteFeed(c *Ctx) error {
	return s.affect(c, "DELETE FROM feeds WHERE id = ? AND org_id = ?", "/feeds", "Feed removed.")
}

/* ---------- webhooks ---------- */

func (s *Server) webhooksPage(c *Ctx) error {
	hs, err := store.All[store.Webhook](c, s.app.DB, "WHERE org_id = ? ORDER BY id", c.Org.ID)
	if err != nil {
		return err
	}
	type row struct {
		store.Webhook
		Host, Key string
		Account   string
		Last      []store.Delivery
	}
	accs, err := s.accounts(c)
	if err != nil {
		return err
	}
	var rows []row
	for _, h := range hs {
		r := row{Webhook: h}
		u, _ := s.app.Box.Open(h.URL)
		if x, err := netsafe.CheckURL(u); err == nil {
			r.Host = x.Host
		}
		r.Key, _ = s.app.Box.Open(h.Secret)
		for _, a := range accs {
			if a.ID == h.AccountID {
				r.Account = a.Name
			}
		}
		if r.Last, err = store.All[store.Delivery](c, s.app.DB, "WHERE webhook_id = ? ORDER BY id DESC LIMIT 8", h.ID); err != nil {
			return err
		}
		rows = append(rows, r)
	}
	return s.render(c, "webhooks", "Webhooks", map[string]any{"Hooks": rows, "Events": app.Events, "Accounts": accs})
}

func (s *Server) addWebhook(c *Ctx) error {
	if err := s.app.CheckLimit(c, c.Org, "Webhooks", 1); err != nil {
		return err
	}
	u := c.form("url")
	x, err := netsafe.CheckURL(u)
	if err != nil {
		return app.Fail("%v", err)
	}
	kind := "json"
	switch {
	case (x.Host == "discord.com" || x.Host == "discordapp.com" || strings.HasSuffix(x.Host, ".discord.com")) && strings.Contains(x.Path, "/webhooks/"):
		kind = "discord"
	case x.Host == "hooks.slack.com":
		kind = "slack"
	}
	if k := c.form("kind"); k == "json" || k == "discord" || k == "slack" {
		kind = k
	}
	var evs []string
	for _, e := range app.Events {
		if slices.Contains(c.R.PostForm["event"], e[0]) {
			evs = append(evs, e[0])
		}
	}
	if len(evs) == 0 {
		return app.Fail("Pick at least one event")
	}
	acc, _ := strconv.ParseInt(c.form("channel"), 10, 64)
	h := store.Webhook{OrgID: c.Org.ID, Name: platform.Clip(orDefault(c.form("name"), x.Host), 80), Kind: kind, URL: s.app.Box.Seal(u), Secret: s.app.Box.Seal(secret.Token(24)), Events: strings.Join(evs, ","),
		AccountID: acc, Template: platform.Clip(c.form("template"), 1500), Enabled: true, CreatedAt: store.Now()}
	if err := store.Insert(c, s.app.DB, &h); err != nil {
		return err
	}
	return c.done(c.url("/webhooks"), h.Name+" was added. Send a test to check it.")
}

func (s *Server) testWebhook(c *Ctx) error {
	h, err := store.One[store.Webhook](c, s.app.DB, "WHERE id = ? AND org_id = ?", c.id("id"), c.Org.ID)
	if err != nil {
		return missing(err)
	}
	if !s.allow("hook:"+strconv.FormatInt(c.Org.ID, 10), 10, time.Minute) {
		return tooMany
	}
	if err := s.app.TestWebhook(c, c.Org, h); err != nil {
		return err
	}
	return c.done(c.url("/webhooks"), "Test sent. The result is listed under the webhook.")
}

func (s *Server) toggleWebhook(c *Ctx) error {
	return s.affect(c, "UPDATE webhooks SET enabled = 1 - enabled WHERE id = ? AND org_id = ?", "/webhooks", "Webhook updated.")
}

func (s *Server) deleteWebhook(c *Ctx) error {
	return s.affect(c, "DELETE FROM webhooks WHERE id = ? AND org_id = ?", "/webhooks", "Webhook removed.")
}

/* ---------- organisation settings ---------- */

type memberRow struct {
	User store.User
	Role string
}

func (s *Server) settingsPage(c *Ctx) error {
	ms, err := store.All[store.Member](c, s.app.DB, "WHERE org_id = ? ORDER BY created_at", c.Org.ID)
	if err != nil {
		return err
	}
	var rows []memberRow
	for _, m := range ms {
		u, err := store.One[store.User](c, s.app.DB, "WHERE id = ?", m.UserID)
		if err != nil {
			return err
		}
		rows = append(rows, memberRow{u, m.Role})
	}
	inv, err := store.All[store.Invite](c, s.app.DB, "WHERE org_id = ? AND expires_at > ? ORDER BY id", c.Org.ID, store.Now())
	if err != nil {
		return err
	}
	toks, err := store.All[store.APIToken](c, s.app.DB, "WHERE org_id = ? AND (user_id = ? OR ?) ORDER BY id", c.Org.ID, c.User.ID, app.RoleAtLeast(c.Role, "admin"))
	if err != nil {
		return err
	}
	once := func(name string) string {
		ck, err := c.R.Cookie(name)
		if err != nil {
			return ""
		}
		http.SetCookie(c.W, &http.Cookie{Name: name, Path: "/", MaxAge: -1})
		v, _ := s.app.Box.Open(ck.Value)
		return v
	}
	return s.render(c, "settings", "Settings", map[string]any{"Members": rows, "Invites": inv, "Tokens": toks, "Zones": zones, "NewToken": once("roost_token"), "InviteLink": once("roost_invite")})
}

func (s *Server) once(c *Ctx, name, v string) {
	http.SetCookie(c.W, &http.Cookie{Name: name, Value: s.app.Box.Seal(v), Path: "/", MaxAge: 120, HttpOnly: true, Secure: s.app.Cfg.Secure(), SameSite: http.SameSiteLaxMode})
}

func (s *Server) saveSettings(c *Ctx) error {
	name, tz := c.form("name"), c.form("timezone")
	if name == "" || len(name) > 80 {
		return app.Fail("Enter a name")
	}
	if _, err := time.LoadLocation(tz); err != nil || tz == "" || tz == "Local" {
		return app.Fail("Pick a valid timezone, for example Europe/London")
	}
	if _, err := s.app.DB.ExecContext(c, "UPDATE orgs SET name = ?, timezone = ? WHERE id = ?", name, tz, c.Org.ID); err != nil {
		return err
	}
	return c.done(c.url("/settings"), "Saved.")
}

func (s *Server) invite(c *Ctx) error {
	email, role := c.form("email"), c.form("role")
	if !checkEmail(email) {
		return app.Fail("Enter a valid email address")
	}
	if !app.ValidRole(role) || !app.RoleAtLeast(c.Role, role) {
		return app.Fail("Pick a role no higher than your own")
	}
	if !s.allow("invite:"+strconv.FormatInt(c.Org.ID, 10), 30, time.Hour) {
		return tooMany
	}
	if err := s.app.CheckLimit(c, c.Org, "Members", 1); err != nil {
		return err
	}
	t := secret.Token(32)
	if err := store.Insert(c, s.app.DB, &store.Invite{OrgID: c.Org.ID, Email: email, Role: role, Hash: secret.Hash(t), ExpiresAt: store.Now() + 7*86400, CreatedAt: store.Now()}); err != nil {
		return err
	}
	link := s.app.Cfg.URL + "/invite/" + t
	s.once(c, "roost_invite", link)
	if s.mailOn() {
		s.mail(email, c.User.Name+" invited you to "+c.Org.Name, "Join "+c.Org.Name+" on "+s.app.Cfg.Name+":\n\n"+link+"\n\nThe link works for 7 days.\n")
	}
	return c.done(c.url("/settings")+"#members", "Invite created.")
}

func (s *Server) deleteInvite(c *Ctx) error {
	return s.affect(c, "DELETE FROM invites WHERE id = ? AND org_id = ?", "/settings", "Invite cancelled.")
}

func (s *Server) changeMember(c *Ctx, fn func(*sql.Tx) error, losesOwner bool) error {
	return s.app.DB.Tx(c, func(tx *sql.Tx) error {
		m, err := store.One[store.Member](c, tx, "WHERE org_id = ? AND user_id = ?", c.Org.ID, c.id("id"))
		if err != nil {
			return missing(err)
		}
		if m.UserID != c.User.ID && !app.RoleAtLeast(c.Role, m.Role) {
			return app.Fail("You can't change someone with a higher role")
		}
		if m.Role == "owner" && losesOwner {
			n, err := store.Int(c, tx, "SELECT count(*) FROM members WHERE org_id = ? AND role = 'owner'", c.Org.ID)
			if err != nil {
				return err
			}
			if n < 2 {
				return app.Fail("An organisation needs at least one owner")
			}
		}
		return fn(tx)
	})
}

func (s *Server) setRole(c *Ctx) error {
	role := c.form("role")
	if !app.ValidRole(role) || !app.RoleAtLeast(c.Role, role) {
		return app.Fail("Pick a role no higher than your own")
	}
	err := s.changeMember(c, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(c, "UPDATE members SET role = ? WHERE org_id = ? AND user_id = ?", role, c.Org.ID, c.id("id"))
		return err
	}, role != "owner")
	if err != nil {
		return err
	}
	return c.done(c.url("/settings")+"#members", "Role changed.")
}

func (s *Server) removeMember(c *Ctx) error {
	self := c.id("id") == c.User.ID
	if !self && !app.RoleAtLeast(c.Role, "admin") {
		return &app.Error{Msg: "Your role in this organisation doesn't allow that", Status: 403}
	}
	err := s.changeMember(c, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(c, "DELETE FROM api_tokens WHERE org_id = ? AND user_id = ?", c.Org.ID, c.id("id")); err != nil {
			return err
		}
		_, err := tx.ExecContext(c, "DELETE FROM members WHERE org_id = ? AND user_id = ?", c.Org.ID, c.id("id"))
		return err
	}, true)
	if err != nil {
		return err
	}
	if self {
		return c.done("/", "You left "+c.Org.Name+".")
	}
	return c.done(c.url("/settings")+"#members", "Member removed.")
}

func (s *Server) createToken(c *Ctx) error {
	name := platform.Clip(orDefault(c.form("name"), "API token"), 60)
	if n, err := store.Int(c, s.app.DB, "SELECT count(*) FROM api_tokens WHERE org_id = ? AND user_id = ?", c.Org.ID, c.User.ID); err != nil {
		return err
	} else if n >= 50 {
		return app.Fail("Delete a token you no longer use first")
	}
	t := "roost_" + secret.Token(30)
	if err := store.Insert(c, s.app.DB, &store.APIToken{OrgID: c.Org.ID, UserID: c.User.ID, Name: name, Prefix: t[:12], Hash: secret.Hash(t), CreatedAt: store.Now()}); err != nil {
		return err
	}
	s.once(c, "roost_token", t)
	return c.done(c.url("/settings")+"#api", "Token created.")
}

func (s *Server) deleteToken(c *Ctx) error {
	n, err := store.Exec(c, s.app.DB, "DELETE FROM api_tokens WHERE id = ? AND org_id = ? AND (user_id = ? OR ?)", c.id("id"), c.Org.ID, c.User.ID, app.RoleAtLeast(c.Role, "admin"))
	if err != nil {
		return err
	}
	if n == 0 {
		return app.ErrNotFound
	}
	return c.done(c.url("/settings")+"#api", "Token revoked.")
}

func (s *Server) deleteOrg(c *Ctx) error {
	if c.form("confirm") != c.Org.Slug {
		return app.Fail("Type %s to confirm", c.Org.Slug)
	}
	files, err := store.All[store.Media](c, s.app.DB, "WHERE org_id = ?", c.Org.ID)
	if err != nil {
		return err
	}
	if err := s.app.DeleteOrg(c, c.Org.ID); err != nil {
		return err
	}
	for _, m := range files {
		s.app.Media.Delete(m.Key, m.Thumb, m.JPEG)
	}
	return c.done("/", c.Org.Name+" was deleted.")
}

/* ---------- billing ---------- */

func (s *Server) billingPage(c *Ctx) error {
	d := map[string]any{"Plans": s.app.Cfg.Plans, "Request": secret.Token(18)}
	if s.app.Cfg.Billing.Enabled {
		done := c.R.FormValue("done") != ""
		co, err := s.app.LatestCheckout(c, c.Org.ID, done)
		if err != nil {
			slog.Error("could not check a payment", "org", c.Org.ID, "err", err)
			d["Unknown"] = true
		}
		o, err := store.One[store.Org](c, s.app.DB, "WHERE id = ?", c.Org.ID)
		if err != nil {
			return err
		}
		c.Org = &o
		if co != nil {
			d["Unpaid"] = done && co.Status == "open"
			d["Pending"] = done && co.Status == "complete" && !app.SubLive(o.SubStatus)
			if co.EndsAt > 0 && co.Sub == o.Sub && app.SubLive(o.SubStatus) {
				d["Ends"] = time.Unix(co.EndsAt, 0).In(app.Location(&o)).Format("2 January 2006")
			}
		}
		d["Live"] = app.SubLive(o.SubStatus)
	}
	use, err := s.app.Usage(c, c.Org)
	if err != nil {
		return err
	}
	d["Usage"] = use
	return s.render(c, "billing", "Plan and usage", d)
}

func (s *Server) checkout(c *Ctx) error {
	u, err := s.app.Checkout(c, c.Org, c.User, c.form("every") == "year", c.form("request"))
	if err != nil {
		return err
	}
	http.Redirect(c.W, c.R, u, http.StatusSeeOther)
	return nil
}

func (s *Server) portal(c *Ctx) error {
	u, err := s.app.Portal(c, c.Org)
	if err != nil {
		return err
	}
	http.Redirect(c.W, c.R, u, http.StatusSeeOther)
	return nil
}

/* ---------- administration ---------- */

func (s *Server) adminPage(c *Ctx) error {
	q := strings.TrimSpace(c.R.FormValue("q"))
	like := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(q) + "%"
	users, err := store.All[store.User](c, s.app.DB, `WHERE email LIKE ? ESCAPE '\' OR name LIKE ? ESCAPE '\' ORDER BY id DESC LIMIT 50`, like, like)
	if err != nil {
		return err
	}
	orgs, err := store.All[store.Org](c, s.app.DB, `WHERE name LIKE ? ESCAPE '\' OR slug LIKE ? ESCAPE '\' ORDER BY id DESC LIMIT 50`, like, like)
	if err != nil {
		return err
	}
	n := map[string]int64{}
	for k, qq := range map[string]string{
		"Users": "SELECT count(*) FROM users", "Organisations": "SELECT count(*) FROM orgs", "On Pro": "SELECT count(*) FROM orgs WHERE plan = 'pro'", "Channels": "SELECT count(*) FROM accounts",
		"Posts published": "SELECT count(*) FROM posts WHERE status IN ('published', 'partial')", "Media stored": "SELECT coalesce(sum(size), 0) FROM media",
	} {
		if n[k], err = store.Int(c, s.app.DB, qq); err != nil {
			return err
		}
	}
	type prow struct {
		platform.Info
		App      config.App
		Callback string
		FromFile bool
		Ready    bool
	}
	var ps []prow
	for _, p := range platform.All {
		if i := p.Info(); i.NeedsApp {
			ps = append(ps, prow{i, s.app.PlatformApp(i.ID), s.callback(i.ID), s.app.Cfg.Platforms[i.ID].ClientID != "", s.app.Available(i)})
		}
	}
	reset := ""
	if ck, err := c.R.Cookie("roost_reset"); err == nil {
		reset, _ = s.app.Box.Open(ck.Value)
		http.SetCookie(c.W, &http.Cookie{Name: "roost_reset", Path: "/", MaxAge: -1})
	}
	return s.render(c, "admin", "Administration", map[string]any{"Users": users, "Orgs": orgs, "N": n, "Platforms": ps, "Q": q, "Reset": reset})
}

func (s *Server) adminUser(c *Ctx) error {
	id := c.id("id")
	if id == c.User.ID {
		return app.Fail("You can't do that to your own account here")
	}
	var q, msg string
	switch c.R.PathValue("action") {
	case "suspend":
		q, msg = "UPDATE users SET suspended = 1 - suspended WHERE id = ?", "User updated."
	case "admin":
		q, msg = "UPDATE users SET is_admin = 1 - is_admin WHERE id = ?", "User updated."
	case "verify":
		q, msg = "UPDATE users SET verified = 1 WHERE id = ?", "Email marked as confirmed."
	case "reset":
		if _, err := store.One[store.User](c, s.app.DB, "WHERE id = ?", id); err != nil {
			return missing(err)
		}
		t, err := s.link(c, "reset", id, 24*time.Hour)
		if err != nil {
			return err
		}
		s.once(c, "roost_reset", s.app.Cfg.URL+"/reset/"+t)
		return c.done("/admin", "Reset link created.")
	default:
		return app.ErrNotFound
	}
	if _, err := s.app.DB.ExecContext(c, q, id); err != nil {
		return err
	}
	return c.done("/admin", msg)
}

func (s *Server) adminPlan(c *Ctx) error {
	_, err := s.app.DB.ExecContext(c, `UPDATE orgs SET comped = 1 - comped,
		plan = CASE WHEN comped = 0 OR sub_status IN ('active', 'trialing', 'past_due') THEN 'pro' ELSE 'free' END WHERE id = ?`, c.id("id"))
	if err != nil {
		return err
	}
	return c.done("/admin", "Plan changed.")
}

func (s *Server) adminPlatform(c *Ctx) error {
	p, ok := platform.Get(c.R.PathValue("id"))
	if !ok || !p.Info().NeedsApp {
		return app.ErrNotFound
	}
	id := p.Info().ID
	if s.app.Cfg.Platforms[id].ClientID != "" {
		return app.Fail("%s is set in config.yml or the environment, so change it there", p.Info().Name)
	}
	old := s.app.PlatformApp(id)
	a := config.App{ClientID: c.form("client_id"), ClientSecret: c.form("client_secret"), Scopes: c.form("scopes"), Version: c.form("version")}
	if a.ClientSecret == "" {
		a.ClientSecret = old.ClientSecret
	}
	if id == "x" {
		on := c.form("metrics") != ""
		a.Metrics = &on
	}
	if a.ClientID == "" {
		a = config.App{}
	}
	if err := s.app.SetPlatformApp(c, id, a); err != nil {
		return err
	}
	return c.done("/admin#platforms", p.Info().Name+" saved.")
}
