package server

import (
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kohanmathers/roost/internal/app"
	"github.com/kohanmathers/roost/internal/secret"
	"github.com/kohanmathers/roost/internal/store"
)

func (s *Server) mailOn() bool { return s.app.Cfg.SMTP.Host != "" }

func (s *Server) mail(to, subject, body string) {
	if !s.mailOn() {
		return
	}
	c := s.app.Cfg.SMTP
	go func() {
		from := c.From
		if from == "" {
			from = c.User
		}
		addr, err := mail.ParseAddress(from)
		if err != nil {
			slog.Error("smtp.from is not a valid address", "err", err)
			return
		}
		msg := "From: " + addr.String() + "\r\nTo: <" + to + ">\r\nSubject: " + mime.QEncoding.Encode("utf-8", subject) + "\r\nDate: " + time.Now().Format(time.RFC1123Z) +
			"\r\nMessage-ID: <" + secret.Token(12) + "@" + addr.Address[strings.LastIndex(addr.Address, "@")+1:] + ">\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + strings.ReplaceAll(body, "\n", "\r\n")
		var auth smtp.Auth
		if c.User != "" {
			auth = smtp.PlainAuth("", c.User, c.Password, c.Host)
		}
		if err := sendMail(c.Host, c.Port, auth, addr.Address, to, []byte(msg)); err != nil {
			slog.Error("sending email failed", "err", err)
		}
	}()
}

func sendMail(host string, port int, auth smtp.Auth, from, to string, msg []byte) error {
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	if port != 465 {
		return smtp.SendMail(addr, auth, from, []string{to}, msg)
	}
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 30 * time.Second}, "tcp", addr, &tls.Config{ServerName: host})
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(2 * time.Minute))
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		return err
	}
	if auth != nil {
		if err := c.Auth(auth); err != nil {
			return err
		}
	}
	if err := c.Mail(from); err != nil {
		return err
	}
	if err := c.Rcpt(to); err != nil {
		return err
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

const sessionLife = 30 * 24 * time.Hour

func (s *Server) start(c *Ctx, user int64) error {
	t := secret.Token(32)
	if err := store.Insert(c, s.app.DB, &store.Session{Hash: secret.Hash(t), UserID: user, CSRF: secret.Token(24), ExpiresAt: time.Now().Add(sessionLife).Unix()}); err != nil {
		return err
	}
	http.SetCookie(c.W, &http.Cookie{Name: cookieName, Value: t, Path: "/", MaxAge: int(sessionLife.Seconds()), HttpOnly: true, Secure: s.app.Cfg.Secure(), SameSite: http.SameSiteLaxMode})
	return nil
}

func next(c *Ctx) string {
	n := c.R.FormValue("next")
	if !strings.HasPrefix(n, "/") || strings.HasPrefix(n, "//") || strings.ContainsAny(n, "\\\r\n\t") {
		return "/"
	}
	return n
}

func (s *Server) home(c *Ctx) error {
	if c.User == nil {
		return s.render(c, "home", "", map[string]any{"Plans": s.app.Cfg.Plans})
	}
	orgs, err := s.orgs(c, c.User.ID)
	if err != nil {
		return err
	}
	if len(orgs) == 0 {
		http.Redirect(c.W, c.R, "/orgs/new", http.StatusSeeOther)
		return nil
	}
	to := orgs[0].Slug
	if ck, err := c.R.Cookie("roost_org"); err == nil {
		for _, o := range orgs {
			if o.Slug == ck.Value {
				to = o.Slug
			}
		}
	}
	http.Redirect(c.W, c.R, "/o/"+to+"/", http.StatusSeeOther)
	return nil
}

type authForm struct{ Error, Email, Name, Next, Note string }

func (s *Server) loginPage(c *Ctx) error {
	if c.User != nil {
		http.Redirect(c.W, c.R, next(c), http.StatusSeeOther)
		return nil
	}
	return s.render(c, "login", "Log in", authForm{Next: next(c)})
}

var dummyHash, _ = secret.HashPassword("not a real password")

func (s *Server) login(c *Ctx) error {
	email := c.form("email")
	if !s.allow("login:"+s.ip(c.R), 20, 5*time.Minute) || !s.allow("login:"+strings.ToLower(email), 10, 5*time.Minute) {
		return tooMany
	}
	u, err := store.One[store.User](c, s.app.DB, "WHERE email = ?", email)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	hash := u.Password
	if err != nil {
		hash = dummyHash
	}
	if !secret.CheckPassword(hash, c.R.PostFormValue("password")) || err != nil {
		return s.renderStatus(c, 401, "login", "Log in", authForm{Error: "That email and password don't match.", Email: email, Next: next(c)})
	}
	if u.Suspended {
		return s.renderStatus(c, 403, "login", "Log in", authForm{Error: "This account is suspended.", Email: email})
	}
	if err := s.start(c, u.ID); err != nil {
		return err
	}
	return c.done(next(c), "")
}

func (s *Server) logout(c *Ctx) error {
	if _, err := s.app.DB.ExecContext(c, "DELETE FROM sessions WHERE hash = ?", c.Session.Hash); err != nil {
		return err
	}
	http.SetCookie(c.W, &http.Cookie{Name: cookieName, Path: "/", MaxAge: -1})
	return c.done("/", "")
}

func (s *Server) canRegister(c *Ctx) (first, ok bool, err error) {
	n, err := store.Int(c, s.app.DB, "SELECT count(*) FROM users")
	if err != nil {
		return false, false, err
	}
	if n == 0 {
		return true, true, nil
	}
	switch s.app.Cfg.Registration {
	case "open":
		return false, true, nil
	case "invite":
		if t, found := strings.CutPrefix(next(c), "/invite/"); found {
			_, err := store.One[store.Invite](c, s.app.DB, "WHERE hash = ? AND expires_at > ?", secret.Hash(t), store.Now())
			return false, err == nil, nil
		}
	}
	return false, false, nil
}

func (s *Server) registerPage(c *Ctx) error {
	first, ok, err := s.canRegister(c)
	if err != nil {
		return err
	}
	if !ok {
		return &app.Error{Msg: "Sign-ups are closed on this server. Ask for an invite.", Status: 403}
	}
	f := authForm{Next: next(c)}
	if first {
		f.Note = "This is a new server, so the first account becomes its administrator."
	}
	return s.render(c, "register", "Sign up", f)
}

func checkEmail(e string) bool {
	a, err := mail.ParseAddress(e)
	return err == nil && a.Address == e && len(e) < 255 && strings.Contains(e[strings.LastIndex(e, "@"):], ".")
}

func checkPassword(p string) error {
	if len(p) < 10 {
		return app.Fail("Use at least 10 characters for the password")
	}
	if len(p) > 1000 {
		return app.Fail("That password is too long")
	}
	return nil
}

func (s *Server) register(c *Ctx) error {
	first, ok, err := s.canRegister(c)
	if err != nil {
		return err
	}
	if !ok {
		return &app.Error{Msg: "Sign-ups are closed on this server", Status: 403}
	}
	if !s.allow("register:"+s.ip(c.R), 10, time.Hour) {
		return tooMany
	}
	f := authForm{Email: c.form("email"), Name: c.form("name"), Next: next(c)}
	pw := c.R.PostFormValue("password")
	switch {
	case f.Name == "" || len(f.Name) > 80:
		f.Error = "Enter your name"
	case !checkEmail(f.Email):
		f.Error = "Enter a valid email address"
	default:
		if err := checkPassword(pw); err != nil {
			f.Error = err.Error()
		}
	}
	if f.Error == "" {
		hash, err := secret.HashPassword(pw)
		if err != nil {
			return err
		}
		u := store.User{Email: f.Email, Name: f.Name, Password: hash, IsAdmin: first, Verified: first || !s.mailOn(), CreatedAt: store.Now()}
		n, err := store.Int(c, s.app.DB, "SELECT count(*) FROM users WHERE email = ?", f.Email)
		if err != nil {
			return err
		}
		if n > 0 {
			f.Error = "There is already an account with that email"
		} else {
			if err := store.Insert(c, s.app.DB, &u); err != nil {
				return err
			}
			if !u.Verified {
				if err := s.sendVerify(c, &u); err != nil {
					return err
				}
			}
			if err := s.start(c, u.ID); err != nil {
				return err
			}
			return c.done(f.Next, "")
		}
	}
	return s.renderStatus(c, 400, "register", "Sign up", f)
}

/* ---------- email links ---------- */

func (s *Server) link(ctx context.Context, kind string, user int64, life time.Duration) (string, error) {
	t := secret.Token(32)
	return t, store.Insert(ctx, s.app.DB, &store.Link{Hash: secret.Hash(kind + t), Kind: kind, UserID: user, ExpiresAt: time.Now().Add(life).Unix()})
}

func (s *Server) sendVerify(c *Ctx, u *store.User) error {
	t, err := s.link(c, "verify", u.ID, 72*time.Hour)
	if err != nil {
		return err
	}
	s.mail(u.Email, "Confirm your email for "+s.app.Cfg.Name, "Hi "+u.Name+",\n\nConfirm your email address to start publishing:\n\n"+s.app.Cfg.URL+"/verify/"+t+"\n\nThe link works for 3 days. If you didn't sign up, ignore this email.\n")
	return nil
}

func (s *Server) resendVerify(c *Ctx) error {
	if c.User.Verified {
		return c.done("/account", "Your email is already confirmed.")
	}
	if !s.allow("verify:"+strconv.FormatInt(c.User.ID, 10), 3, time.Hour) {
		return tooMany
	}
	if err := s.sendVerify(c, c.User); err != nil {
		return err
	}
	return c.done("/account", "We sent you a new link.")
}

func (s *Server) useLink(c *Ctx, kind string) (store.Link, error) {
	l, err := store.One[store.Link](c, s.app.DB, "WHERE hash = ? AND kind = ? AND expires_at > ?", secret.Hash(kind+c.R.PathValue("token")), kind, store.Now())
	if err != nil {
		return l, &app.Error{Msg: "That link has expired or was already used", Status: 404}
	}
	return l, nil
}

func (s *Server) verify(c *Ctx) error {
	l, err := s.useLink(c, "verify")
	if err != nil {
		return err
	}
	if _, err := s.app.DB.ExecContext(c, "UPDATE users SET verified = 1 WHERE id = ?", l.UserID); err != nil {
		return err
	}
	if _, err := s.app.DB.ExecContext(c, "DELETE FROM links WHERE kind = 'verify' AND user_id = ?", l.UserID); err != nil {
		return err
	}
	return c.done("/", "Your email is confirmed.")
}

func (s *Server) forgot(c *Ctx) error {
	if !s.allow("forgot:"+s.ip(c.R), 5, 15*time.Minute) {
		return tooMany
	}
	if !s.mailOn() {
		return app.Fail("This server can't send email. Ask its administrator for a reset link.")
	}
	if u, err := store.One[store.User](c, s.app.DB, "WHERE email = ?", c.form("email")); err == nil {
		t, err := s.link(c, "reset", u.ID, time.Hour)
		if err != nil {
			return err
		}
		s.mail(u.Email, "Reset your "+s.app.Cfg.Name+" password", "Hi "+u.Name+",\n\nChoose a new password here:\n\n"+s.app.Cfg.URL+"/reset/"+t+"\n\nThe link works for one hour. If you didn't ask for this, ignore this email.\n")
	}
	return s.render(c, "forgot", "Forgot password", "If that address has an account, a reset link is on its way.")
}

func (s *Server) resetPage(c *Ctx) error {
	if _, err := s.useLink(c, "reset"); err != nil {
		return err
	}
	return s.render(c, "reset", "Choose a new password", c.R.PathValue("token"))
}

func (s *Server) reset(c *Ctx) error {
	l, err := s.useLink(c, "reset")
	if err != nil {
		return err
	}
	if err := s.setPassword(c, l.UserID, c.R.PostFormValue("password"), true); err != nil {
		return err
	}
	return c.done("/login", "Your password was changed. Log in with the new one.")
}

func (s *Server) setPassword(c *Ctx, user int64, pw string, viaEmail bool) error {
	if err := checkPassword(pw); err != nil {
		return err
	}
	h, err := secret.HashPassword(pw)
	if err != nil {
		return err
	}
	return s.app.DB.Tx(c, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(c, "UPDATE users SET password = ? WHERE id = ?", h, user); err != nil {
			return err
		}
		if _, err := tx.ExecContext(c, "DELETE FROM links WHERE kind = 'reset' AND user_id = ?", user); err != nil {
			return err
		}
		_, err := tx.ExecContext(c, "DELETE FROM sessions WHERE user_id = ?", user)
		return err
	})
}

func (s *Server) accountPage(c *Ctx) error {
	return s.render(c, "account", "Account settings", s.mailOn())
}

func (s *Server) saveAccount(c *Ctx) error {
	name, email := c.form("name"), c.form("email")
	if name == "" || len(name) > 80 {
		return app.Fail("Enter your name")
	}
	if !checkEmail(email) {
		return app.Fail("Enter a valid email address")
	}
	verified, changed := c.User.Verified, !strings.EqualFold(email, c.User.Email)
	if changed {
		if !secret.CheckPassword(c.User.Password, c.R.PostFormValue("password")) {
			return app.Fail("Enter your current password to change your email address")
		}
		if n, err := store.Int(c, s.app.DB, "SELECT count(*) FROM users WHERE email = ? AND id <> ?", email, c.User.ID); err != nil {
			return err
		} else if n > 0 {
			return app.Fail("There is already an account with that email")
		}
		verified = !s.mailOn()
	}
	err := s.app.DB.Tx(c, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(c, "UPDATE users SET name = ?, email = ?, verified = ? WHERE id = ?", name, email, verified, c.User.ID); err != nil || !changed {
			return err
		}
		_, err := tx.ExecContext(c, "DELETE FROM links WHERE user_id = ?", c.User.ID)
		return err
	})
	if err != nil {
		return err
	}
	if changed && !verified {
		if !s.allow("verify:"+strconv.FormatInt(c.User.ID, 10), 3, time.Hour) {
			return c.done("/account", "Saved. Send yourself a new confirmation link in an hour.")
		}
		c.User.Email = email
		if err := s.sendVerify(c, c.User); err != nil {
			return err
		}
		return c.done("/account", "Saved. Confirm your new address with the link we sent.")
	}
	return c.done("/account", "Saved.")
}

func (s *Server) changePassword(c *Ctx) error {
	if !s.allow("pw:"+strconv.FormatInt(c.User.ID, 10), 10, 10*time.Minute) {
		return tooMany
	}
	if !secret.CheckPassword(c.User.Password, c.R.PostFormValue("current")) {
		return app.Fail("The current password is wrong")
	}
	if err := s.setPassword(c, c.User.ID, c.R.PostFormValue("password"), false); err != nil {
		return err
	}
	if err := s.start(c, c.User.ID); err != nil {
		return err
	}
	return c.done("/account", "Password changed. Other devices were logged out.")
}

func (s *Server) deleteAccount(c *Ctx) error {
	if !secret.CheckPassword(c.User.Password, c.R.PostFormValue("password")) {
		return app.Fail("The password is wrong")
	}
	owned, err := store.All[store.Org](c, s.app.DB, "WHERE id IN (SELECT org_id FROM members WHERE user_id = ? AND role = 'owner')", c.User.ID)
	if err != nil {
		return err
	}
	for _, o := range owned {
		n, err := store.Int(c, s.app.DB, "SELECT count(*) FROM members WHERE org_id = ? AND role = 'owner' AND user_id <> ?", o.ID, c.User.ID)
		if err != nil {
			return err
		}
		if n == 0 {
			return app.Fail("You are the only owner of %s. Delete it or make someone else an owner first.", o.Name)
		}
	}
	if c.User.IsAdmin {
		if n, err := store.Int(c, s.app.DB, "SELECT count(*) FROM users WHERE is_admin = 1 AND id <> ?", c.User.ID); err != nil {
			return err
		} else if n == 0 {
			return app.Fail("You are this server's only administrator. Make someone else one first.")
		}
	}
	err = s.app.DB.Tx(c, func(tx *sql.Tx) error {
		for _, q := range []string{"UPDATE posts SET user_id = 0 WHERE user_id = ?", "UPDATE feeds SET user_id = 0 WHERE user_id = ?", "UPDATE media SET user_id = 0 WHERE user_id = ?", "DELETE FROM users WHERE id = ?"} {
			if _, err := tx.ExecContext(c, q, c.User.ID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	http.SetCookie(c.W, &http.Cookie{Name: cookieName, Path: "/", MaxAge: -1})
	return c.done("/", "Your account was deleted.")
}

var slugRe = regexp.MustCompile(`[^a-z0-9]+`)

func (s *Server) createOrg(c *Ctx) error {
	name, tz := c.form("name"), c.form("timezone")
	if name == "" || len(name) > 80 {
		return app.Fail("Enter a name for the organisation")
	}
	if _, err := time.LoadLocation(tz); err != nil || tz == "" || tz == "Local" {
		tz = "UTC"
	}
	if s.app.Cfg.Billing.Enabled && s.app.Cfg.MaxFreeOrgs > 0 {
		n, err := store.Int(c, s.app.DB, "SELECT count(*) FROM orgs WHERE plan = 'free' AND id IN (SELECT org_id FROM members WHERE user_id = ? AND role = 'owner')", c.User.ID)
		if err != nil {
			return err
		}
		if n >= int64(s.app.Cfg.MaxFreeOrgs) {
			return app.Fail("You already own %d free organisations, which is the most allowed", n)
		}
	}
	base := strings.Trim(slugRe.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if base == "" {
		base = "org"
	}
	base = strings.Trim(base[:min(len(base), 40)], "-")
	o := store.Org{Name: name, Timezone: tz, Plan: "free", CreatedAt: store.Now()}
	err := s.app.DB.Tx(c, func(tx *sql.Tx) error {
		for i := 1; ; i++ {
			o.Slug = base
			if i > 1 {
				o.Slug = fmt.Sprintf("%s-%d", base, i)
			}
			if n, err := store.Int(c, tx, "SELECT count(*) FROM orgs WHERE slug = ?", o.Slug); err != nil {
				return err
			} else if n == 0 {
				break
			}
		}
		if err := store.Insert(c, tx, &o); err != nil {
			return err
		}
		if err := store.Insert(c, tx, &store.Member{OrgID: o.ID, UserID: c.User.ID, Role: "owner", CreatedAt: store.Now()}); err != nil {
			return err
		}
		for wd := 1; wd <= 5; wd++ {
			for _, m := range []int{9 * 60, 12*60 + 30, 17 * 60} {
				if err := store.Insert(c, tx, &store.Slot{OrgID: o.ID, Weekday: wd, Minute: m}); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return c.done("/o/"+o.Slug+"/channels", o.Name+" is ready. Connect your first channel.")
}

func (s *Server) findInvite(c *Ctx) (store.Invite, store.Org, error) {
	i, err := store.One[store.Invite](c, s.app.DB, "WHERE hash = ? AND expires_at > ?", secret.Hash(c.R.PathValue("token")), store.Now())
	if err != nil {
		return i, store.Org{}, &app.Error{Msg: "That invite has expired or was already used", Status: 404}
	}
	o, err := store.One[store.Org](c, s.app.DB, "WHERE id = ?", i.OrgID)
	return i, o, err
}

func (s *Server) invitePage(c *Ctx) error {
	i, o, err := s.findInvite(c)
	if err != nil {
		return err
	}
	return s.render(c, "invite", "Join "+o.Name, map[string]any{"Invite": i, "To": o, "Token": c.R.PathValue("token")})
}

func (s *Server) acceptInvite(c *Ctx) error {
	i, o, err := s.findInvite(c)
	if err != nil {
		return err
	}
	err = s.app.DB.Tx(c, func(tx *sql.Tx) error {
		n, err := store.Exec(c, tx, "DELETE FROM invites WHERE id = ?", i.ID)
		if err != nil {
			return err
		}
		if n == 0 {
			return app.Fail("That invite was already used")
		}
		_, err = tx.ExecContext(c, "INSERT OR IGNORE INTO members (org_id, user_id, role, created_at) VALUES (?, ?, ?, ?)", i.OrgID, c.User.ID, i.Role, store.Now())
		return err
	})
	if err != nil {
		return err
	}
	return c.done("/o/"+o.Slug+"/", "You joined "+o.Name+".")
}
