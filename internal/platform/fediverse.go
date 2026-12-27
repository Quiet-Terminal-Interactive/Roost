package platform

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

func instance(s string) (string, error) {
	s = strings.TrimSpace(s)
	if i := strings.LastIndex(s, "@"); i >= 0 {
		s = s[i+1:]
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return "", fmt.Errorf("that is not a valid server address")
	}
	return u.Scheme + "://" + u.Host, nil
}

type bluesky struct{}

func (bluesky) Info() Info {
	return Info{
		ID: "bluesky", Name: "Bluesky", Color: "#0a7aff", MaxChars: 300, MaxImages: 4, MaxVideos: 1, Threads: true,
		Fields: []Field{
			{Name: "handle", Label: "Handle", Type: "text", Help: "e.g. you.bsky.social", Required: true},
			{Name: "password", Label: "App password", Type: "password", Help: "Create one under Settings, Privacy and security, App passwords. Don't use your main password.", Required: true},
			{Name: "service", Label: "Server", Type: "text", Default: "https://bsky.social"},
		},
		Profile: ProfileInfo{NameMax: 64, BioMax: 256, Auto: []string{"name", "bio", "avatar", "banner"}, EditURL: "https://bsky.app/settings", Avatar: [2]int{1000, 1000}, Banner: [2]int{3000, 1000}},
	}
}

type bskySession struct {
	Access  string `json:"accessJwt"`
	Refresh string `json:"refreshJwt"`
	Handle  string `json:"handle"`
	DID     string `json:"did"`
	Doc     struct {
		Service []struct {
			Type     string `json:"type"`
			Endpoint string `json:"serviceEndpoint"`
		} `json:"service"`
	} `json:"didDoc"`
}

func (s *bskySession) apply(c *Creds) {
	c.Access, c.Refresh = s.Access, s.Refresh
	c.Expires = time.Now().Add(90 * time.Minute).Unix()
	c.Set("did", s.DID)
	c.Set("handle", s.Handle)
	for _, sv := range s.Doc.Service {
		if sv.Type == "AtprotoPersonalDataServer" {
			c.Set("pds", sv.Endpoint)
		}
	}
}

func (bluesky) Connect(ctx context.Context, e *Env, f map[string]string) (Account, error) {
	host, err := instance(or(f["service"], "https://bsky.social"))
	if err != nil {
		return Account{}, err
	}
	var s bskySession
	if err := e.post(ctx, host+"/xrpc/com.atproto.server.createSession", nil, map[string]string{"identifier": strings.TrimPrefix(strings.TrimSpace(f["handle"]), "@"), "password": f["password"]}, &s); err != nil {
		return Account{}, err
	}
	a := Account{RemoteID: s.DID, Handle: "@" + s.Handle, Name: s.Handle, URL: "https://bsky.app/profile/" + s.Handle}
	a.Creds.Set("service", host)
	s.apply(&a.Creds)
	var p struct{ DisplayName, Avatar string }
	if e.get(ctx, q(host+"/xrpc/app.bsky.actor.getProfile", "actor", s.DID), bearer(s.Access), &p) == nil {
		a.Name, a.Avatar = or(p.DisplayName, s.Handle), p.Avatar
	}
	return a, nil
}

func (bluesky) RefreshToken(ctx context.Context, e *Env, c *Creds) error {
	var s bskySession
	if err := e.post(ctx, c.Get("service")+"/xrpc/com.atproto.server.refreshSession", bearer(c.Refresh), nil, &s); err != nil {
		return err
	}
	s.apply(c)
	return nil
}

func bskyBlob(ctx context.Context, e *Env, c *Creds, mime string, b []byte) (any, error) {
	var out struct{ Blob any }
	err := e.post(ctx, c.Get("service")+"/xrpc/com.atproto.repo.uploadBlob", bearer(c.Access), raw{bytes.NewReader(b), int64(len(b)), mime}, &out)
	return out.Blob, err
}

const bskyMaxImage = 950_000

func (bluesky) video(ctx context.Context, e *Env, c *Creds, m *Media) (any, error) {
	pds, err := url.Parse(or(c.Get("pds"), c.Get("service")))
	if err != nil {
		return nil, err
	}
	var auth struct{ Token string }
	if err := e.get(ctx, q(c.Get("service")+"/xrpc/com.atproto.server.getServiceAuth", "aud", "did:web:"+pds.Host, "lxm", "com.atproto.repo.uploadBlob",
		"exp", strconv.FormatInt(time.Now().Add(25*time.Minute).Unix(), 10)), bearer(c.Access), &auth); err != nil {
		return nil, err
	}
	body, done, err := file(m)
	if err != nil {
		return nil, err
	}
	defer done()
	type job struct {
		JobID, State, Error, Message string
		Blob                         any
	}
	var up struct {
		job
		JobStatus job
	}
	if err := e.post(ctx, q("https://video.bsky.app/xrpc/app.bsky.video.uploadVideo", "did", c.Get("did"), "name", "video.mp4"), bearer(auth.Token), body, &up); err != nil {
		return nil, err
	}
	id := or(up.JobID, up.JobStatus.JobID)
	var blob any
	err = e.poll(ctx, 200, func() (bool, error) {
		var s struct{ JobStatus job }
		if err := e.get(ctx, q("https://video.bsky.app/xrpc/app.bsky.video.getJobStatus", "jobId", id), nil, &s); err != nil {
			return false, err
		}
		if s.JobStatus.State == "JOB_STATE_FAILED" {
			return false, fmt.Errorf("Bluesky could not process the video: %s", or(s.JobStatus.Message, s.JobStatus.Error))
		}
		blob = s.JobStatus.Blob
		return blob != nil, nil
	})
	return blob, err
}

var (
	tagRe     = regexp.MustCompile(`(?:^|\s)(#[^\s#.,;:!?()\[\]{}"']+)`)
	mentionRe = regexp.MustCompile(`(?:^|[\s(])(@(?:[a-zA-Z0-9-]+\.)+[a-zA-Z]{2,})`)
)

func facets(ctx context.Context, e *Env, c *Creds, text string) []any {
	var out []any
	add := func(from, to int, feat map[string]string) {
		out = append(out, map[string]any{"index": map[string]int{"byteStart": from, "byteEnd": to}, "features": []any{feat}})
	}
	for _, m := range urlRe.FindAllStringIndex(text, -1) {
		add(m[0], m[1], map[string]string{"$type": "app.bsky.richtext.facet#link", "uri": text[m[0]:m[1]]})
	}
	for _, m := range tagRe.FindAllStringSubmatchIndex(text, -1) {
		add(m[2], m[3], map[string]string{"$type": "app.bsky.richtext.facet#tag", "tag": text[m[2]+1 : m[3]]})
	}
	for _, m := range mentionRe.FindAllStringSubmatchIndex(text, -1) {
		var r struct{ DID string }
		if e.get(ctx, q(c.Get("service")+"/xrpc/com.atproto.identity.resolveHandle", "handle", text[m[2]+1:m[3]]), nil, &r) == nil && r.DID != "" {
			add(m[2], m[3], map[string]string{"$type": "app.bsky.richtext.facet#mention", "did": r.DID})
		}
	}
	return out
}

var ogRe = regexp.MustCompile(`(?is)<meta\s[^>]*?(?:property|name)=["'](og:title|og:description|og:image|description)["'][^>]*>`)
var contentRe = regexp.MustCompile(`(?is)content=(?:"([^"]*)"|'([^']*)')`)
var titleRe = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)

func (bluesky) card(ctx context.Context, e *Env, c *Creds, link string) any {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	fetch := func(u string, max int64) []byte {
		req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
		if err != nil {
			return nil
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; Roost link preview)")
		res, err := e.HTTP.Do(req)
		if err != nil {
			return nil
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			return nil
		}
		b, _ := io.ReadAll(io.LimitReader(res.Body, max))
		return b
	}
	page := fetch(link, 1<<20)
	if page == nil {
		return nil
	}
	og := map[string]string{}
	for _, m := range ogRe.FindAllSubmatch(page, -1) {
		if v := contentRe.FindSubmatch(m[0]); v != nil && og[string(m[1])] == "" {
			og[string(m[1])] = html.UnescapeString(string(v[1]) + string(v[2]))
		}
	}
	title := og["og:title"]
	if t := titleRe.FindSubmatch(page); title == "" && t != nil {
		title = html.UnescapeString(strings.TrimSpace(string(t[1])))
	}
	ext := map[string]any{"uri": link, "title": Clip(or(title, link), 300), "description": Clip(or(og["og:description"], og["description"]), 600)}
	if img := og["og:image"]; img != "" {
		if base, err := url.Parse(link); err == nil {
			if ref, err := base.Parse(img); err == nil {
				if b := fetch(ref.String(), bskyMaxImage+1); len(b) > 0 && len(b) <= bskyMaxImage {
					if mime := http.DetectContentType(b); strings.HasPrefix(mime, "image/") {
						if blob, err := bskyBlob(ctx, e, c, mime, b); err == nil {
							ext["thumb"] = blob
						}
					}
				}
			}
		}
	}
	return map[string]any{"$type": "app.bsky.embed.external", "external": ext}
}

func (p bluesky) Publish(ctx context.Context, e *Env, c *Creds, post *Post) (Result, error) {
	images, video := post.split()
	var embed any
	switch {
	case video != nil:
		blob, err := p.video(ctx, e, c, video)
		if err != nil {
			return Result{}, err
		}
		v := map[string]any{"$type": "app.bsky.embed.video", "video": blob, "alt": video.Alt}
		if video.Width > 0 && video.Height > 0 {
			v["aspectRatio"] = map[string]int{"width": video.Width, "height": video.Height}
		}
		embed = v
	case len(images) > 0:
		var list []any
		for _, m := range images {
			b, w, h, err := m.Shrink(bskyMaxImage)
			if err != nil {
				return Result{}, err
			}
			blob, err := bskyBlob(ctx, e, c, "image/jpeg", b)
			if err != nil {
				return Result{}, err
			}
			list = append(list, map[string]any{"alt": m.Alt, "image": blob, "aspectRatio": map[string]int{"width": w, "height": h}})
		}
		embed = map[string]any{"$type": "app.bsky.embed.images", "images": list}
	default:
		if l := firstURL(Parts(p.Info(), post.Text)[0]); l != "" {
			embed = p.card(ctx, e, c, l)
		}
	}
	var root map[string]string
	cids := map[string]string{}
	return chain(Parts(p.Info(), post.Text), func(i int, text string, prev Result) (Result, error) {
		rec := map[string]any{"$type": "app.bsky.feed.post", "text": text, "createdAt": time.Now().UTC().Format("2006-01-02T15:04:05.000Z")}
		if f := facets(ctx, e, c, text); f != nil {
			rec["facets"] = f
		}
		if i == 0 && embed != nil {
			rec["embed"] = embed
		}
		if i > 0 {
			rec["reply"] = map[string]any{"root": root, "parent": map[string]string{"uri": prev.ID, "cid": cids[prev.ID]}}
		}
		var out struct{ URI, CID string }
		if err := e.post(ctx, c.Get("service")+"/xrpc/com.atproto.repo.createRecord", bearer(c.Access), map[string]any{"repo": c.Get("did"), "collection": "app.bsky.feed.post", "record": rec}, &out); err != nil {
			return Result{}, err
		}
		if i == 0 {
			root = map[string]string{"uri": out.URI, "cid": out.CID}
		}
		cids[out.URI] = out.CID
		return Result{ID: out.URI, URL: "https://bsky.app/profile/" + c.Get("handle") + "/post/" + out.URI[strings.LastIndex(out.URI, "/")+1:]}, nil
	})
}

func (bluesky) Metrics(ctx context.Context, e *Env, c *Creds, id string) (Metrics, error) {
	var out struct {
		Posts []struct{ LikeCount, ReplyCount, RepostCount, QuoteCount int64 }
	}
	if err := e.get(ctx, q(c.Get("service")+"/xrpc/app.bsky.feed.getPosts", "uris", id), bearer(c.Access), &out); err != nil {
		return Metrics{}, err
	}
	if len(out.Posts) == 0 {
		return Metrics{}, &Error{Status: 404, Message: "the post no longer exists"}
	}
	p := out.Posts[0]
	return Metrics{Likes: p.LikeCount, Comments: p.ReplyCount, Shares: p.RepostCount + p.QuoteCount}, nil
}

func (bluesky) UpdateProfile(ctx context.Context, e *Env, c *Creds, p *Profile) error {
	s, h := c.Get("service"), bearer(c.Access)
	var cur struct {
		CID   string
		Value map[string]any
	}
	err := e.get(ctx, q(s+"/xrpc/com.atproto.repo.getRecord", "repo", c.Get("did"), "collection", "app.bsky.actor.profile", "rkey", "self"), h, &cur)
	if err != nil && !strings.Contains(err.Error(), "locate record") {
		return err
	}
	rec := cur.Value
	if rec == nil {
		rec = map[string]any{"$type": "app.bsky.actor.profile"}
	}
	if p.Name != "" {
		rec["displayName"] = p.Name
	}
	if p.Bio != "" {
		rec["description"] = p.Bio
	}
	for k, img := range map[string]*Image{"avatar": p.Avatar, "banner": p.Banner} {
		if img != nil {
			blob, err := bskyBlob(ctx, e, c, "image/jpeg", img.Data)
			if err != nil {
				return err
			}
			rec[k] = blob
		}
	}
	body := map[string]any{"repo": c.Get("did"), "collection": "app.bsky.actor.profile", "rkey": "self", "record": rec}
	if cur.CID != "" {
		body["swapRecord"] = cur.CID
	}
	return e.post(ctx, s+"/xrpc/com.atproto.repo.putRecord", h, body, nil)
}

/* ---------- Mastodon ---------- */

type mastodon struct{}

const mastoScopes = "read:accounts read:statuses write:statuses write:media write:accounts"

func (mastodon) Info() Info {
	return Info{
		ID: "mastodon", Name: "Mastodon", Color: "#6364ff", MaxChars: 500, MaxImages: 4, MaxVideos: 1, Threads: true, OAuth: true,
		Fields: []Field{{Name: "instance", Label: "Server", Type: "text", Help: "e.g. mastodon.social. Pleroma, Akkoma and other compatible servers work too.", Required: true}},
		Options: []Field{
			{Name: "visibility", Label: "Visibility", Type: "select", Choices: [][2]string{{"", "Public"}, {"unlisted", "Quiet public"}, {"private", "Followers"}}},
			{Name: "cw", Label: "Content warning", Type: "text"},
		},
		Profile: ProfileInfo{NameMax: 30, BioMax: 500, Auto: []string{"name", "bio", "website", "avatar", "banner"}, Avatar: [2]int{400, 400}, Banner: [2]int{1500, 500}},
	}
}

func (mastodon) AuthURL(ctx context.Context, e *Env, r *AuthRequest) (string, error) {
	host, err := instance(r.Fields["instance"])
	if err != nil {
		return "", err
	}
	var app struct {
		ID     string `json:"client_id"`
		Secret string `json:"client_secret"`
	}
	if err := e.post(ctx, host+"/api/v1/apps", nil, vals("client_name", "Roost", "redirect_uris", r.Redirect, "scopes", mastoScopes, "website", e.Site), &app); err != nil {
		return "", err
	}
	r.Extra = map[string]string{"host": host, "id": app.ID, "secret": app.Secret}
	return q(host+"/oauth/authorize", "response_type", "code", "client_id", app.ID, "redirect_uri", r.Redirect, "scope", mastoScopes, "state", r.State), nil
}

func (mastodon) Exchange(ctx context.Context, e *Env, r *AuthRequest, code string) ([]Account, error) {
	host := r.Extra["host"]
	var t token
	var a Account
	if err := e.post(ctx, host+"/oauth/token", nil, vals("grant_type", "authorization_code", "code", code, "client_id", r.Extra["id"], "client_secret", r.Extra["secret"], "redirect_uri", r.Redirect, "scope", mastoScopes), &t); err != nil {
		return nil, err
	}
	if err := t.apply(&a.Creds); err != nil {
		return nil, err
	}
	a.Creds.Set("host", host)
	var me struct {
		ID, Username, Avatar, URL string
		Name                      string `json:"display_name"`
	}
	if err := e.get(ctx, host+"/api/v1/accounts/verify_credentials", bearer(a.Creds.Access), &me); err != nil {
		return nil, err
	}
	u, _ := url.Parse(host)
	a.RemoteID, a.Name, a.Handle, a.Avatar, a.URL = me.ID+"@"+u.Host, or(me.Name, me.Username), "@"+me.Username+"@"+u.Host, me.Avatar, me.URL
	var in struct {
		Max           int `json:"max_toot_chars"`
		Configuration struct {
			Statuses struct {
				Max int `json:"max_characters"`
			}
		}
	}
	if e.get(ctx, host+"/api/v1/instance", nil, &in) == nil {
		a.MaxChars = max(in.Configuration.Statuses.Max, in.Max)
	}
	return []Account{a}, nil
}

func (p mastodon) Publish(ctx context.Context, e *Env, c *Creds, post *Post) (Result, error) {
	host, h := c.Get("host"), bearer(c.Access)
	var ids []string
	for _, m := range post.Media {
		var up struct{ ID string }
		if err := e.post(ctx, host+"/api/v2/media", h, (&form{}).field("description", Clip(m.Alt, 1500)).media("file", m), &up); err != nil {
			return Result{}, err
		}
		if err := e.poll(ctx, 100, func() (bool, error) {
			var s struct{ URL *string }
			err := e.get(ctx, host+"/api/v1/media/"+up.ID, h, &s)
			return s.URL != nil, err
		}); err != nil {
			return Result{}, err
		}
		ids = append(ids, up.ID)
	}
	return chain(Parts(p.Info(), post.Text), func(i int, text string, prev Result) (Result, error) {
		b := map[string]any{"status": text, "visibility": post.Opt("visibility", "public")}
		if cw := post.Opt("cw", ""); cw != "" {
			b["spoiler_text"] = cw
		}
		if i == 0 && len(ids) > 0 {
			b["media_ids"] = ids
		}
		if i > 0 {
			b["in_reply_to_id"] = prev.ID
		}
		var out struct{ ID, URL string }
		err := e.post(ctx, host+"/api/v1/statuses", h.with("Idempotency-Key", post.Key+"-"+strconv.Itoa(i)), b, &out)
		return Result{ID: out.ID, URL: out.URL}, err
	})
}

func (mastodon) Metrics(ctx context.Context, e *Env, c *Creds, id string) (Metrics, error) {
	var s struct {
		F int64 `json:"favourites_count"`
		R int64 `json:"replies_count"`
		B int64 `json:"reblogs_count"`
	}
	err := e.get(ctx, c.Get("host")+"/api/v1/statuses/"+id, bearer(c.Access), &s)
	return Metrics{Likes: s.F, Comments: s.R, Shares: s.B}, err
}

func (mastodon) UpdateProfile(ctx context.Context, e *Env, c *Creds, p *Profile) error {
	f := &form{}
	if p.Name != "" {
		f.field("display_name", p.Name)
	}
	if p.Bio != "" {
		f.field("note", p.Bio)
	}
	if p.Website != "" {
		var me struct {
			Source struct {
				Fields []struct{ Name, Value string }
			}
		}
		if err := e.get(ctx, c.Get("host")+"/api/v1/accounts/verify_credentials", bearer(c.Access), &me); err != nil {
			return err
		}
		n, found := 0, false
		for _, x := range me.Source.Fields {
			if strings.EqualFold(x.Name, "website") {
				x.Value, found = p.Website, true
			}
			f.field(fmt.Sprintf("fields_attributes[%d][name]", n), x.Name).field(fmt.Sprintf("fields_attributes[%d][value]", n), x.Value)
			n++
		}
		if !found && n < 4 {
			f.field(fmt.Sprintf("fields_attributes[%d][name]", n), "Website").field(fmt.Sprintf("fields_attributes[%d][value]", n), p.Website)
		}
	}
	if p.Avatar != nil {
		f.bytes("avatar", "avatar.jpg", "image/jpeg", p.Avatar.Data)
	}
	if p.Banner != nil {
		f.bytes("header", "banner.jpg", "image/jpeg", p.Banner.Data)
	}
	_, err := e.do(ctx, "PATCH", c.Get("host")+"/api/v1/accounts/update_credentials", bearer(c.Access), f, nil)
	return err
}

/* ---------- Lemmy ---------- */

type lemmy struct{}

func (lemmy) Info() Info {
	return Info{
		ID: "lemmy", Name: "Lemmy", Color: "#00a846", MaxChars: 10000, MaxImages: 1, MaxVideos: 0,
		Fields: []Field{{Name: "instance", Label: "Server", Type: "text", Help: "e.g. lemmy.world", Required: true}, {Name: "username", Label: "Username", Type: "text", Required: true},
			{Name: "password", Label: "Password", Type: "password", Help: "Used once to log in and not stored.", Required: true}, {Name: "totp", Label: "Two-factor code", Type: "text"}},
		Options: []Field{{Name: "community", Label: "Community", Type: "text", Help: "e.g. technology@lemmy.world", Required: true}, {Name: "title", Label: "Title", Type: "text", Help: "Defaults to the first line"}},
		Profile: ProfileInfo{NameMax: 50, BioMax: 300, Auto: []string{"name", "bio", "avatar", "banner"}, Avatar: [2]int{512, 512}, Banner: [2]int{1500, 500}},
	}
}

func (lemmy) Connect(ctx context.Context, e *Env, f map[string]string) (Account, error) {
	host, err := instance(f["instance"])
	if err != nil {
		return Account{}, err
	}
	body := map[string]string{"username_or_email": f["username"], "password": f["password"]}
	if f["totp"] != "" {
		body["totp_2fa_token"] = f["totp"]
	}
	var l struct{ JWT string }
	if err := e.post(ctx, host+"/api/v3/user/login", nil, body, &l); err != nil {
		return Account{}, err
	}
	var s struct {
		My struct {
			View struct {
				Person struct {
					ID     int64
					Name   string
					Avatar string
					Actor  string `json:"actor_id"`
					Disp   string `json:"display_name"`
				}
			} `json:"local_user_view"`
		} `json:"my_user"`
	}
	if err := e.get(ctx, host+"/api/v3/site", bearer(l.JWT), &s); err != nil {
		return Account{}, err
	}
	p := s.My.View.Person
	a := Account{RemoteID: p.Actor, Name: or(p.Disp, p.Name), Handle: p.Name + "@" + strings.SplitN(host, "://", 2)[1], Avatar: p.Avatar, URL: p.Actor, Creds: Creds{Access: l.JWT}}
	a.Creds.Set("host", host)
	return a, nil
}

func (lemmy) Publish(ctx context.Context, e *Env, c *Creds, p *Post) (Result, error) {
	host, h := c.Get("host"), bearer(c.Access)
	var com struct {
		View struct{ Community struct{ ID int64 } } `json:"community_view"`
	}
	if err := e.get(ctx, q(host+"/api/v3/community", "name", strings.TrimPrefix(p.Opt("community", ""), "!")), h, &com); err != nil {
		return Result{}, fmt.Errorf("community: %w", err)
	}
	text := Parts(lemmy{}.Info(), p.Text)[0]
	b := map[string]any{"name": or(p.Title(200), "Image"), "community_id": com.View.Community.ID, "body": text}
	if len(p.Media) > 0 {
		b["url"], b["alt_text"] = p.Media[0].URL, p.Media[0].Alt
	} else if l := firstURL(text); l != "" {
		b["url"] = l
	}
	var out struct {
		View struct{ Post struct{ ID int64 } } `json:"post_view"`
	}
	if err := e.post(ctx, host+"/api/v3/post", h, b, &out); err != nil {
		return Result{}, err
	}
	id := strconv.FormatInt(out.View.Post.ID, 10)
	return Result{ID: id, URL: host + "/post/" + id}, nil
}

func (lemmy) Metrics(ctx context.Context, e *Env, c *Creds, id string) (Metrics, error) {
	var out struct {
		View struct {
			Counts struct{ Upvotes, Comments int64 }
		} `json:"post_view"`
	}
	err := e.get(ctx, q(c.Get("host")+"/api/v3/post", "id", id), bearer(c.Access), &out)
	return Metrics{Likes: out.View.Counts.Upvotes, Comments: out.View.Counts.Comments}, err
}

func (lemmy) UpdateProfile(ctx context.Context, e *Env, c *Creds, p *Profile) error {
	b := map[string]string{}
	if p.Name != "" {
		b["display_name"] = p.Name
	}
	if p.Bio != "" {
		b["bio"] = p.Bio
	}
	if p.Avatar != nil {
		b["avatar"] = p.Avatar.URL
	}
	if p.Banner != nil {
		b["banner"] = p.Banner.URL
	}
	_, err := e.do(ctx, "PUT", c.Get("host")+"/api/v3/user/save_user_settings", bearer(c.Access), b, nil)
	return err
}

/* ---------- Discord, Slack, Telegram ---------- */

type discord struct{}

func (discord) Info() Info {
	return Info{
		ID: "discord", Name: "Discord", Color: "#5865f2", MaxChars: 2000, MaxImages: 10, MaxVideos: 10, Mixed: true,
		Fields:  []Field{{Name: "url", Label: "Webhook URL", Type: "password", Help: "Channel settings, Integrations, Webhooks, New webhook, Copy URL.", Required: true}},
		Options: []Field{{Name: "ping", Label: "Allow @everyone and role pings", Type: "bool"}},
		Profile: ProfileInfo{NameMax: 80, Auto: []string{"name", "avatar"}, EditURL: "https://discord.com/channels/@me", Avatar: [2]int{512, 512}},
	}
}

var discordRe = regexp.MustCompile(`^https://(?:(?:ptb|canary)\.)?discord(?:app)?\.com/api/(?:v\d+/)?webhooks/(\d+)/([\w-]+)$`)

func (discord) Connect(ctx context.Context, e *Env, f map[string]string) (Account, error) {
	m := discordRe.FindStringSubmatch(strings.TrimSpace(f["url"]))
	if m == nil {
		return Account{}, fmt.Errorf("that is not a Discord webhook URL")
	}
	hook := "https://discord.com/api/v10/webhooks/" + m[1] + "/" + m[2]
	var w struct {
		Name, Avatar string
		Guild        string `json:"guild_id"`
		Channel      string `json:"channel_id"`
	}
	if err := e.get(ctx, hook, nil, &w); err != nil {
		return Account{}, err
	}
	a := Account{RemoteID: m[1], Name: w.Name, Handle: "Webhook", Creds: Creds{Access: hook}, URL: "https://discord.com/channels/" + w.Guild + "/" + w.Channel}
	if w.Avatar != "" {
		a.Avatar = "https://cdn.discordapp.com/avatars/" + m[1] + "/" + w.Avatar + ".png"
	}
	a.Creds.Set("guild", w.Guild)
	return a, nil
}

func (discord) Publish(ctx context.Context, e *Env, c *Creds, p *Post) (Result, error) {
	parse := []string{"users"}
	if p.Opt("ping", "") != "" {
		parse = []string{"users", "roles", "everyone"}
	}
	var att []any
	for i, m := range p.Media {
		att = append(att, map[string]any{"id": i, "description": Clip(m.Alt, 1000)})
	}
	f := (&form{}).json("payload_json", map[string]any{"content": Parts(discord{}.Info(), p.Text)[0], "allowed_mentions": map[string]any{"parse": parse}, "attachments": att})
	for i, m := range p.Media {
		f.media("files["+strconv.Itoa(i)+"]", m)
	}
	var out struct {
		ID      string
		Channel string `json:"channel_id"`
	}
	if err := e.post(ctx, c.Access+"?wait=true", nil, f, &out); err != nil {
		return Result{}, err
	}
	return Result{ID: out.ID, URL: "https://discord.com/channels/" + c.Get("guild") + "/" + out.Channel + "/" + out.ID}, nil
}

func (discord) UpdateProfile(ctx context.Context, e *Env, c *Creds, p *Profile) error {
	b := map[string]string{}
	if p.Name != "" {
		b["name"] = p.Name
	}
	if p.Avatar != nil {
		b["avatar"] = "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(p.Avatar.Data)
	}
	_, err := e.do(ctx, "PATCH", c.Access, nil, b, nil)
	return err
}

type slack struct{}

func (slack) Info() Info {
	return Info{
		ID: "slack", Name: "Slack", Color: "#4a154b", MaxChars: 12000, MaxImages: 10,
		Fields:  []Field{{Name: "url", Label: "Incoming webhook URL", Type: "password", Help: "Create a Slack app, turn on Incoming Webhooks and add one to a channel.", Required: true}, {Name: "name", Label: "Name", Type: "text", Help: "Shown in this app, e.g. #announcements", Required: true}},
		Profile: ProfileInfo{NameMax: 35, EditURL: "https://api.slack.com/apps", Avatar: [2]int{1024, 1024}},
	}
}

var slackRe = regexp.MustCompile(`^https://hooks\.slack\.com/services/(\w+/\w+)/\w+$`)

func (slack) Connect(_ context.Context, _ *Env, f map[string]string) (Account, error) {
	u := strings.TrimSpace(f["url"])
	m := slackRe.FindStringSubmatch(u)
	if m == nil {
		return Account{}, fmt.Errorf("that is not a Slack incoming webhook URL")
	}
	return Account{RemoteID: m[1], Name: f["name"], Handle: "Webhook", Creds: Creds{Access: u}}, nil
}

func (slack) Publish(ctx context.Context, e *Env, c *Creds, p *Post) (Result, error) {
	esc := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace
	text := Parts(slack{}.Info(), p.Text)[0]
	var blocks []any
	for r := []rune(text); len(r) > 0; {
		n := min(2500, len(r))
		blocks = append(blocks, map[string]any{"type": "section", "text": map[string]string{"type": "mrkdwn", "text": esc(string(r[:n]))}})
		r = r[n:]
	}
	for _, m := range p.Media {
		blocks = append(blocks, map[string]string{"type": "image", "image_url": m.JPEGURL, "alt_text": or(Clip(m.Alt, 1900), "image")})
	}
	b, _ := json.Marshal(map[string]any{"text": or(esc(Clip(text, 300)), "New post"), "blocks": blocks})
	return Result{}, e.post(ctx, c.Access, nil, raw{bytes.NewReader(b), int64(len(b)), "application/json"}, nil)
}

type telegram struct{}

func (telegram) Info() Info {
	return Info{
		ID: "telegram", Name: "Telegram", Color: "#229ed9", MaxChars: 4096, MaxImages: 10, MaxVideos: 10, Mixed: true,
		Fields: []Field{{Name: "token", Label: "Bot token", Type: "password", Help: "Create a bot with @BotFather, then make it an admin of your channel or group.", Required: true},
			{Name: "chat", Label: "Channel or chat ID", Type: "text", Help: "@yourchannel, or a numeric ID", Required: true}},
		Options: []Field{{Name: "silent", Label: "Send without notification", Type: "bool"}},
		Profile: ProfileInfo{NameMax: 128, BioMax: 255, Auto: []string{"name", "bio", "avatar"}, Avatar: [2]int{640, 640}},
	}
}

func (telegram) call(ctx context.Context, e *Env, tok, method string, body, out any) error {
	return e.post(ctx, "https://api.telegram.org/bot"+tok+"/"+method, nil, body, &struct{ Result any }{out})
}

var tgToken = regexp.MustCompile(`^\d+:[\w-]+$`)

func (t telegram) Connect(ctx context.Context, e *Env, f map[string]string) (Account, error) {
	tok := strings.TrimSpace(f["token"])
	if !tgToken.MatchString(tok) {
		return Account{}, fmt.Errorf("that is not a bot token")
	}
	var chat struct {
		ID              int64
		Title, Username string
		FirstName       string `json:"first_name"`
	}
	if err := t.call(ctx, e, tok, "getChat", map[string]string{"chat_id": strings.TrimSpace(f["chat"])}, &chat); err != nil {
		return Account{}, err
	}
	a := Account{RemoteID: strconv.FormatInt(chat.ID, 10), Name: or(chat.Title, or(chat.FirstName, chat.Username)), Creds: Creds{Access: tok}}
	if chat.Username != "" {
		a.Handle, a.URL = "@"+chat.Username, "https://t.me/"+chat.Username
	}
	a.Creds.Set("chat", a.RemoteID)
	a.Creds.Set("username", chat.Username)
	return a, nil
}

const tgMaxPhoto = 10_000_000

func (t telegram) Publish(ctx context.Context, e *Env, c *Creds, p *Post) (Result, error) {
	type msg struct {
		ID int64 `json:"message_id"`
	}
	text := Parts(t.Info(), p.Text)[0]
	chat, silent := c.Get("chat"), strconv.FormatBool(p.Opt("silent", "") != "")
	done := func(m msg) Result {
		id := strconv.FormatInt(m.ID, 10)
		r := Result{ID: id}
		if u := c.Get("username"); u != "" {
			r.URL = "https://t.me/" + u + "/" + id
		}
		return r
	}
	var first *Result
	if len(p.Media) > 0 {
		caption := text
		if Count("telegram", text) > 1024 {
			caption = ""
		} else {
			text = ""
		}
		var list []map[string]string
		f := (&form{}).field("chat_id", chat).field("disable_notification", silent)
		for i, m := range p.Media {
			kind := "photo"
			if m.Video() {
				kind = "video"
			}
			list = append(list, map[string]string{"type": kind, "media": "attach://f" + strconv.Itoa(i)})
		}
		attach := func(name string, m *Media) error {
			if m.Video() || m.Size <= tgMaxPhoto {
				f.media(name, m)
				return nil
			}
			b, _, _, err := m.Shrink(tgMaxPhoto)
			if err == nil {
				f.bytes(name, "media.jpg", "image/jpeg", b)
			}
			return err
		}
		list[0]["caption"] = caption
		method := "sendMediaGroup"
		var one msg
		var many []msg
		var out any = &many
		if len(p.Media) == 1 {
			kind := list[0]["type"]
			method, out = map[string]string{"photo": "sendPhoto", "video": "sendVideo"}[kind], &one
			f.field("caption", caption)
			if err := attach(kind, p.Media[0]); err != nil {
				return Result{}, err
			}
		} else {
			f.json("media", list)
			for i, m := range p.Media {
				if err := attach("f"+strconv.Itoa(i), m); err != nil {
					return Result{}, err
				}
			}
		}
		if err := t.call(ctx, e, c.Access, method, f, out); err != nil {
			return Result{}, err
		}
		if len(many) > 0 {
			one = many[0]
		}
		r := done(one)
		first = &r
	}
	if text != "" {
		var m msg
		if err := t.call(ctx, e, c.Access, "sendMessage", map[string]any{"chat_id": chat, "text": text, "disable_notification": silent == "true"}, &m); err != nil {
			if first == nil {
				return Result{}, err
			}
			first.Warning = "The media was sent but the text was not: " + err.Error()
			return *first, nil
		}
		if first == nil {
			r := done(m)
			first = &r
		}
	}
	return *first, nil
}

func (t telegram) UpdateProfile(ctx context.Context, e *Env, c *Creds, p *Profile) error {
	chat := c.Get("chat")
	if p.Name != "" {
		if err := t.call(ctx, e, c.Access, "setChatTitle", map[string]string{"chat_id": chat, "title": p.Name}, nil); err != nil && !strings.Contains(err.Error(), "not modified") {
			return err
		}
	}
	if p.Bio != "" {
		if err := t.call(ctx, e, c.Access, "setChatDescription", map[string]string{"chat_id": chat, "description": p.Bio}, nil); err != nil && !strings.Contains(err.Error(), "not modified") {
			return err
		}
	}
	if p.Avatar != nil {
		return t.call(ctx, e, c.Access, "setChatPhoto", (&form{}).field("chat_id", chat).bytes("photo", "photo.jpg", "image/jpeg", p.Avatar.Data), nil)
	}
	return nil
}
