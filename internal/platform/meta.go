package platform

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

func graph(e *Env) string {
	return "https://graph.facebook.com/" + or(e.App("facebook").Version, "v27.0")
}

type facebook struct{}

func (facebook) Info() Info {
	return Info{
		ID: "facebook", Name: "Facebook Page", Color: "#0866ff", MaxChars: 63206, MaxImages: 10, MaxVideos: 1, OAuth: true, NeedsApp: true,
		Options: []Field{{Name: "link", Label: "Link to attach", Type: "text", Help: "Defaults to the first link in the text. Ignored when there is media."}},
		Help:    "Facebook lets apps post to Pages, not personal profiles. You choose the Pages on Facebook's own screen.",
		AppURL:  "https://developers.facebook.com/apps/",
		AppHelp: "Create a Business app with Facebook Login. Posting for people outside your app's own team needs Meta's App Review.",
		Profile: ProfileInfo{NameMax: 75, BioMax: 101, Auto: []string{"bio", "website", "avatar"}, EditURL: "https://www.facebook.com/settings?tab=profile", Avatar: [2]int{800, 800}, Banner: [2]int{1640, 624}},
	}
}

func (facebook) AuthURL(_ context.Context, e *Env, r *AuthRequest) (string, error) {
	app := e.App("facebook")
	return q("https://www.facebook.com/"+or(app.Version, "v27.0")+"/dialog/oauth", "client_id", app.ClientID, "redirect_uri", r.Redirect, "state", r.State, "response_type", "code",
		"scope", or(app.Scopes, "pages_show_list,pages_manage_posts,pages_read_engagement,pages_manage_metadata")), nil
}

func (facebook) Exchange(ctx context.Context, e *Env, r *AuthRequest, code string) ([]Account, error) {
	app := e.App("facebook")
	var t token
	if err := e.post(ctx, graph(e)+"/oauth/access_token", nil, vals("client_id", app.ClientID, "client_secret", app.ClientSecret, "redirect_uri", r.Redirect, "code", code), &t); err != nil {
		return nil, err
	}
	var long token
	if err := e.post(ctx, graph(e)+"/oauth/access_token", nil, vals("grant_type", "fb_exchange_token", "client_id", app.ClientID, "client_secret", app.ClientSecret, "fb_exchange_token", t.Access), &long); err != nil {
		return nil, err
	}
	var out []Account
	next := q(graph(e)+"/me/accounts", "fields", "id,name,username,link,access_token,picture{url}", "limit", "100")
	for range 10 {
		var pages struct {
			Data []struct {
				ID, Name, Username, Link string
				Token                    string `json:"access_token"`
				Picture                  struct{ Data struct{ URL string } }
			}
			Paging struct{ Next string }
		}
		if err := e.get(ctx, next, bearer(long.Access), &pages); err != nil {
			return nil, err
		}
		for _, p := range pages.Data {
			if p.Token == "" {
				continue
			}
			a := Account{RemoteID: p.ID, Name: p.Name, Handle: p.Username, Avatar: p.Picture.Data.URL, URL: or(p.Link, "https://www.facebook.com/"+p.ID), Creds: Creds{Access: p.Token}}
			a.Creds.Set("id", p.ID)
			out = append(out, a)
		}
		if next = pages.Paging.Next; !strings.HasPrefix(next, "https://graph.facebook.com/") {
			break
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no Facebook Pages were shared with this app")
	}
	return out, nil
}

func (facebook) Publish(ctx context.Context, e *Env, c *Creds, p *Post) (Result, error) {
	base, h := graph(e)+"/"+c.Get("id"), bearer(c.Access)
	images, video := p.split()
	text := Parts(facebook{}.Info(), p.Text)[0]
	var out struct {
		ID     string
		PostID string `json:"post_id"`
	}
	if video != nil {
		if err := e.post(ctx, base+"/videos", h, vals("description", text, "file_url", video.URL), &out); err != nil {
			return Result{}, err
		}
		return Result{ID: out.ID, URL: "https://www.facebook.com/" + c.Get("id") + "/videos/" + out.ID}, nil
	}
	v := vals("message", text)
	for i, m := range images {
		var ph struct{ ID string }
		if err := e.post(ctx, base+"/photos", h, (&form{}).field("published", "false").field("alt_text_custom", m.Alt).media("source", m), &ph); err != nil {
			return Result{}, err
		}
		v.Set("attached_media["+strconv.Itoa(i)+"]", `{"media_fbid":"`+ph.ID+`"}`)
	}
	if len(images) == 0 {
		if l := p.Opt("link", firstURL(text)); l != "" {
			v.Set("link", l)
		}
	}
	if err := e.post(ctx, base+"/feed", h, v, &out); err != nil {
		return Result{}, err
	}
	return Result{ID: out.ID, URL: "https://www.facebook.com/" + out.ID}, nil
}

func (facebook) Metrics(ctx context.Context, e *Env, c *Creds, id string) (Metrics, error) {
	type sum struct {
		Summary struct {
			N int64 `json:"total_count"`
		}
	}
	var out struct {
		Reactions, Comments sum
		Shares              struct{ Count int64 }
	}
	fields := "reactions.summary(total_count).limit(0),comments.summary(total_count).limit(0)"
	if strings.Contains(id, "_") {
		fields += ",shares"
	}
	err := e.get(ctx, q(graph(e)+"/"+id, "fields", fields), bearer(c.Access), &out)
	return Metrics{out.Reactions.Summary.N, out.Comments.Summary.N, out.Shares.Count, 0}, err
}

func (facebook) UpdateProfile(ctx context.Context, e *Env, c *Creds, p *Profile) error {
	base, h := graph(e)+"/"+c.Get("id"), bearer(c.Access)
	v := url.Values{}
	if p.Bio != "" {
		v.Set("about", p.Bio)
	}
	if p.Website != "" {
		v.Set("website", p.Website)
	}
	if len(v) > 0 {
		if err := e.post(ctx, base, h, v, nil); err != nil {
			return err
		}
	}
	if p.Avatar != nil {
		return e.post(ctx, base+"/picture", h, (&form{}).bytes("source", "avatar.jpg", "image/jpeg", p.Avatar.Data), nil)
	}
	return nil
}

func container(ctx context.Context, e *Env, c *Creds, base, edge, status string, v url.Values) (string, error) {
	var out struct{ ID string }
	if err := e.post(ctx, base+"/"+c.Get("id")+"/"+edge, bearer(c.Access), v, &out); err != nil {
		return "", err
	}
	return out.ID, e.poll(ctx, 100, func() (bool, error) {
		s := map[string]any{}
		if err := e.get(ctx, q(base+"/"+out.ID, "fields", status), bearer(c.Access), &s); err != nil {
			return false, err
		}
		switch st, _ := s[strings.Split(status, ",")[0]].(string); st {
		case "FINISHED", "PUBLISHED":
			return true, nil
		case "ERROR", "EXPIRED":
			why, _ := s["error_message"].(string)
			return false, fmt.Errorf("the media was rejected: %s", or(why, "check its format, length and dimensions"))
		}
		return false, nil
	})
}

func metaExchange(ctx context.Context, e *Env, host, prefix, secret, short string) (Creds, error) {
	var t token
	var c Creds
	if err := e.get(ctx, q(host+"/access_token", "grant_type", prefix+"_exchange_token", "client_secret", secret, "access_token", short), nil, &t); err != nil {
		return c, err
	}
	return c, t.apply(&c)
}

func metaRefresh(ctx context.Context, e *Env, host, prefix string, c *Creds) error {
	var t token
	if err := e.get(ctx, q(host+"/refresh_access_token", "grant_type", prefix+"_refresh_token", "access_token", c.Access), nil, &t); err != nil {
		return err
	}
	return t.apply(c)
}

/* ---------- Instagram ---------- */

type instagram struct{}

const igHost = "https://graph.instagram.com"

func igBase(e *Env) string { return igHost + "/" + or(e.App("instagram").Version, "v27.0") }

func (instagram) Info() Info {
	return Info{
		ID: "instagram", Name: "Instagram", Color: "#d62976", MaxChars: 2200, MaxImages: 10, MaxVideos: 10, Mixed: true, NeedMedia: true, OAuth: true, NeedsApp: true,
		Options: []Field{{Name: "type", Label: "Post as", Type: "select", Choices: [][2]string{{"", "Feed post or Reel"}, {"story", "Story"}}, Help: "Stories use the first image or video and have no caption."}},
		Help:    "Needs a professional (creator or business) account. This server must be reachable over https so Instagram can fetch the media.",
		AppURL:  "https://developers.facebook.com/apps/",
		AppHelp: "Add the Instagram product with \"API setup with Instagram login\" and use the Instagram app ID and secret, not the Facebook ones.",
		Profile: ProfileInfo{NameMax: 30, BioMax: 150, EditURL: "https://www.instagram.com/accounts/edit/", Avatar: [2]int{320, 320}}, RefreshBefore: 20 * 24 * time.Hour,
	}
}

func (instagram) AuthURL(_ context.Context, e *Env, r *AuthRequest) (string, error) {
	app := e.App("instagram")
	return q("https://www.instagram.com/oauth/authorize", "client_id", app.ClientID, "redirect_uri", r.Redirect, "response_type", "code", "state", r.State,
		"scope", or(app.Scopes, "instagram_business_basic,instagram_business_content_publish")), nil
}

func (instagram) Exchange(ctx context.Context, e *Env, r *AuthRequest, code string) ([]Account, error) {
	app := e.App("instagram")
	var t token
	if err := e.post(ctx, "https://api.instagram.com/oauth/access_token", nil, vals("client_id", app.ClientID, "client_secret", app.ClientSecret,
		"grant_type", "authorization_code", "redirect_uri", r.Redirect, "code", strings.TrimSuffix(code, "#_")), &t); err != nil {
		return nil, err
	}
	c, err := metaExchange(ctx, e, igHost, "ig", app.ClientSecret, t.Access)
	if err != nil {
		return nil, err
	}
	var me struct {
		ID       string `json:"user_id"`
		Username string
		Name     string
		Avatar   string `json:"profile_picture_url"`
	}
	if err := e.get(ctx, igBase(e)+"/me?fields=user_id,username,name,profile_picture_url", bearer(c.Access), &me); err != nil {
		return nil, err
	}
	c.Set("id", me.ID)
	return []Account{{RemoteID: me.ID, Name: or(me.Name, me.Username), Handle: "@" + me.Username, Avatar: me.Avatar, URL: "https://www.instagram.com/" + me.Username + "/", Creds: c}}, nil
}

func (instagram) RefreshToken(ctx context.Context, e *Env, c *Creds) error {
	return metaRefresh(ctx, e, igHost, "ig", c)
}

func (instagram) Publish(ctx context.Context, e *Env, c *Creds, p *Post) (Result, error) {
	base := igBase(e)
	src := func(m *Media, reel string) url.Values {
		if m.Video() {
			return vals("media_type", reel, "video_url", m.URL)
		}
		v := vals("image_url", m.JPEGURL)
		if m.Alt != "" {
			v.Set("alt_text", m.Alt)
		}
		return v
	}
	var v url.Values
	switch {
	case p.Opt("type", "") == "story":
		v = src(p.Media[0], "STORIES")
		v.Set("media_type", "STORIES")
		v.Del("alt_text")
	case len(p.Media) == 1:
		v = src(p.Media[0], "REELS")
		v.Set("caption", p.Text)
	default:
		var kids []string
		for _, m := range p.Media {
			k := src(m, "VIDEO")
			k.Set("is_carousel_item", "true")
			id, err := container(ctx, e, c, base, "media", "status_code", k)
			if err != nil {
				return Result{}, err
			}
			kids = append(kids, id)
		}
		v = vals("media_type", "CAROUSEL", "children", strings.Join(kids, ","), "caption", p.Text)
	}
	id, err := container(ctx, e, c, base, "media", "status_code", v)
	if err != nil {
		return Result{}, err
	}
	var out struct{ ID, Permalink string }
	if err := e.post(ctx, base+"/"+c.Get("id")+"/media_publish", bearer(c.Access), vals("creation_id", id), &out); err != nil {
		return Result{}, err
	}
	r := Result{ID: out.ID}
	if e.get(ctx, base+"/"+out.ID+"?fields=permalink", bearer(c.Access), &out) == nil {
		r.URL = out.Permalink
	}
	return r, nil
}

func (instagram) Metrics(ctx context.Context, e *Env, c *Creds, id string) (Metrics, error) {
	var out struct {
		L int64 `json:"like_count"`
		C int64 `json:"comments_count"`
	}
	err := e.get(ctx, igBase(e)+"/"+id+"?fields=like_count,comments_count", bearer(c.Access), &out)
	return Metrics{Likes: out.L, Comments: out.C}, err
}

/* ---------- Threads ---------- */

type threads struct{}

const thHost = "https://graph.threads.net"

func (threads) Info() Info {
	return Info{
		ID: "threads", Name: "Threads", Color: "#101010", MaxChars: 500, MaxImages: 20, MaxVideos: 20, Mixed: true, Threads: true, OAuth: true, NeedsApp: true,
		Options: []Field{{Name: "reply", Label: "Who can reply", Type: "select", Choices: [][2]string{{"", "Everyone"}, {"accounts_you_follow", "Accounts you follow"}, {"mentioned_only", "Only mentioned accounts"}}}},
		AppURL:  "https://developers.facebook.com/apps/",
		AppHelp: "Create an app with the \"Access the Threads API\" use case and use the Threads app ID and secret.",
		Profile: ProfileInfo{NameMax: 30, BioMax: 150, EditURL: "https://www.threads.com/settings", Avatar: [2]int{320, 320}}, RefreshBefore: 20 * 24 * time.Hour,
	}
}

func (threads) AuthURL(_ context.Context, e *Env, r *AuthRequest) (string, error) {
	app := e.App("threads")
	return q("https://threads.net/oauth/authorize", "client_id", app.ClientID, "redirect_uri", r.Redirect, "response_type", "code", "state", r.State,
		"scope", or(app.Scopes, "threads_basic,threads_content_publish,threads_manage_insights")), nil
}

func (threads) Exchange(ctx context.Context, e *Env, r *AuthRequest, code string) ([]Account, error) {
	app := e.App("threads")
	var t token
	if err := e.post(ctx, thHost+"/oauth/access_token", nil, vals("client_id", app.ClientID, "client_secret", app.ClientSecret,
		"grant_type", "authorization_code", "redirect_uri", r.Redirect, "code", strings.TrimSuffix(code, "#_")), &t); err != nil {
		return nil, err
	}
	c, err := metaExchange(ctx, e, thHost, "th", app.ClientSecret, t.Access)
	if err != nil {
		return nil, err
	}
	var me struct {
		ID, Username, Name string
		Avatar             string `json:"threads_profile_picture_url"`
	}
	if err := e.get(ctx, thHost+"/v1.0/me?fields=id,username,name,threads_profile_picture_url", bearer(c.Access), &me); err != nil {
		return nil, err
	}
	c.Set("id", me.ID)
	return []Account{{RemoteID: me.ID, Name: or(me.Name, me.Username), Handle: "@" + me.Username, Avatar: me.Avatar, URL: "https://www.threads.com/@" + me.Username, Creds: c}}, nil
}

func (threads) RefreshToken(ctx context.Context, e *Env, c *Creds) error {
	return metaRefresh(ctx, e, thHost, "th", c)
}

func (p threads) Publish(ctx context.Context, e *Env, c *Creds, post *Post) (Result, error) {
	base := thHost + "/v1.0"
	src := func(m *Media) url.Values {
		v := vals("media_type", "IMAGE", "image_url", m.JPEGURL)
		if m.Video() {
			v = vals("media_type", "VIDEO", "video_url", m.URL)
		}
		if m.Alt != "" {
			v.Set("alt_text", m.Alt)
		}
		return v
	}
	return chain(Parts(p.Info(), post.Text), func(i int, text string, prev Result) (Result, error) {
		v := vals("media_type", "TEXT")
		if i == 0 && len(post.Media) == 1 {
			v = src(post.Media[0])
		} else if i == 0 && len(post.Media) > 1 {
			var kids []string
			for _, m := range post.Media {
				k := src(m)
				k.Set("is_carousel_item", "true")
				id, err := container(ctx, e, c, base, "threads", "status,error_message", k)
				if err != nil {
					return Result{}, err
				}
				kids = append(kids, id)
			}
			v = vals("media_type", "CAROUSEL", "children", strings.Join(kids, ","))
		}
		v.Set("text", text)
		if i > 0 {
			v.Set("reply_to_id", prev.ID)
		} else if r := post.Opt("reply", ""); r != "" {
			v.Set("reply_control", r)
		}
		id, err := container(ctx, e, c, base, "threads", "status,error_message", v)
		if err != nil {
			return Result{}, err
		}
		var out struct{ ID, Permalink string }
		if err := e.post(ctx, base+"/"+c.Get("id")+"/threads_publish", bearer(c.Access), vals("creation_id", id), &out); err != nil {
			return Result{}, err
		}
		r := Result{ID: out.ID}
		if i == 0 && e.get(ctx, base+"/"+out.ID+"?fields=permalink", bearer(c.Access), &out) == nil {
			r.URL = out.Permalink
		}
		return r, nil
	})
}

func (threads) Metrics(ctx context.Context, e *Env, c *Creds, id string) (Metrics, error) {
	var out struct {
		Data []struct {
			Name   string
			Values []struct{ Value int64 }
		}
	}
	err := e.get(ctx, thHost+"/v1.0/"+id+"/insights?metric=views,likes,replies,reposts,quotes", bearer(c.Access), &out)
	var m Metrics
	for _, d := range out.Data {
		if len(d.Values) == 0 {
			continue
		}
		n := d.Values[0].Value
		switch d.Name {
		case "views":
			m.Views = n
		case "likes":
			m.Likes = n
		case "replies":
			m.Comments = n
		default:
			m.Shares += n
		}
	}
	return m, err
}
