package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"os"
	"strconv"
	"strings"
)

type linkedin struct{}

func (linkedin) Info() Info {
	return Info{
		ID: "linkedin", Name: "LinkedIn", Color: "#0a66c2", MaxChars: 3000, MaxImages: 20, MaxVideos: 1, OAuth: true, NeedsApp: true,
		Options: []Field{{Name: "visibility", Label: "Visibility", Type: "select", Choices: [][2]string{{"", "Anyone"}, {"CONNECTIONS", "Connections only"}}}},
		AppURL:  "https://www.linkedin.com/developers/apps",
		AppHelp: "Add \"Sign In with LinkedIn using OpenID Connect\" and \"Share on LinkedIn\". For company pages you also need the Community Management API; then set the scopes to: openid profile w_member_social w_organization_social r_organization_admin",
		Profile: ProfileInfo{NameMax: 60, BioMax: 220, EditURL: "https://www.linkedin.com/in/me/edit/intro/", Avatar: [2]int{400, 400}, Banner: [2]int{1584, 396}},
	}
}

const liAPI = "https://api.linkedin.com"

func liHead(e *Env, tok string) H {
	return bearer(tok).with("LinkedIn-Version", or(e.App("linkedin").Version, "202611")).with("X-Restli-Protocol-Version", "2.0.0")
}

func (linkedin) AuthURL(_ context.Context, e *Env, r *AuthRequest) (string, error) {
	app := e.App("linkedin")
	return q("https://www.linkedin.com/oauth/v2/authorization", "response_type", "code", "client_id", app.ClientID, "redirect_uri", r.Redirect, "state", r.State, "scope", or(app.Scopes, "openid profile w_member_social")), nil
}

func (linkedin) Exchange(ctx context.Context, e *Env, r *AuthRequest, code string) ([]Account, error) {
	app := e.App("linkedin")
	var t token
	var c Creds
	if err := e.post(ctx, "https://www.linkedin.com/oauth/v2/accessToken", nil, vals("grant_type", "authorization_code", "code", code, "redirect_uri", r.Redirect, "client_id", app.ClientID, "client_secret", app.ClientSecret), &t); err != nil {
		return nil, err
	}
	if err := t.apply(&c); err != nil {
		return nil, err
	}
	mk := func(urn string) Creds {
		return Creds{Access: c.Access, Refresh: c.Refresh, Expires: c.Expires, Extra: map[string]string{"urn": urn}}
	}
	var me struct{ Sub, Name, Picture string }
	if err := e.get(ctx, liAPI+"/v2/userinfo", bearer(c.Access), &me); err != nil {
		return nil, err
	}
	out := []Account{{RemoteID: "urn:li:person:" + me.Sub, Name: me.Name, Handle: "Personal profile", Avatar: me.Picture, URL: "https://www.linkedin.com/in/me/", Creds: mk("urn:li:person:" + me.Sub)}}
	if hasScope(app.Scopes, "w_organization_social") {
		var acl struct {
			Elements []struct{ Organization string }
		}
		if err := e.get(ctx, liAPI+"/rest/organizationAcls?q=roleAssignee&role=ADMINISTRATOR&state=APPROVED&count=100", liHead(e, c.Access), &acl); err != nil {
			return nil, fmt.Errorf("listing company pages: %w", err)
		}
		for _, el := range acl.Elements {
			id := el.Organization[strings.LastIndex(el.Organization, ":")+1:]
			var o struct{ LocalizedName, VanityName string }
			if e.get(ctx, liAPI+"/rest/organizations/"+id, liHead(e, c.Access), &o) != nil {
				continue
			}
			out = append(out, Account{RemoteID: el.Organization, Name: o.LocalizedName, Handle: "Company page", URL: "https://www.linkedin.com/company/" + id, Creds: mk(el.Organization)})
		}
	}
	return out, nil
}

func (linkedin) RefreshToken(ctx context.Context, e *Env, c *Creds) error {
	if c.Refresh == "" {
		return nil
	}
	app := e.App("linkedin")
	var t token
	if err := e.post(ctx, "https://www.linkedin.com/oauth/v2/accessToken", nil, vals("grant_type", "refresh_token", "refresh_token", c.Refresh, "client_id", app.ClientID, "client_secret", app.ClientSecret), &t); err != nil {
		return err
	}
	return t.apply(c)
}

var liEscape = strings.NewReplacer(`\`, `\\`, `|`, `\|`, `{`, `\{`, `}`, `\}`, `@`, `\@`, `[`, `\[`, `]`, `\]`, `(`, `\(`, `)`, `\)`, `<`, `\<`, `>`, `\>`, `*`, `\*`, `_`, `\_`, `~`, `\~`)

func (linkedin) Publish(ctx context.Context, e *Env, c *Creds, p *Post) (Result, error) {
	urn, h := c.Get("urn"), liHead(e, c.Access)
	images, video := p.split()
	text := Parts(linkedin{}.Info(), p.Text)[0]
	body := map[string]any{
		"author": urn, "commentary": liEscape.Replace(text), "visibility": p.Opt("visibility", "PUBLIC"), "lifecycleState": "PUBLISHED", "isReshareDisabledByAuthor": false,
		"distribution": map[string]any{"feedDistribution": "MAIN_FEED", "targetEntities": []any{}, "thirdPartyDistributionChannels": []any{}},
	}
	if video != nil {
		id, err := liVideo(ctx, e, h, urn, video)
		if err != nil {
			return Result{}, err
		}
		body["content"] = map[string]any{"media": map[string]string{"id": id, "title": p.Title(100)}}
	}
	var ims []any
	for _, m := range images {
		var up struct {
			Value struct{ UploadURL, Image string }
		}
		if err := e.post(ctx, liAPI+"/rest/images?action=initializeUpload", h, map[string]any{"initializeUploadRequest": map[string]string{"owner": urn}}, &up); err != nil {
			return Result{}, err
		}
		b, done, err := file(m)
		if err != nil {
			return Result{}, err
		}
		_, err = e.do(ctx, "PUT", up.Value.UploadURL, bearer(c.Access), b, nil)
		done()
		if err != nil {
			return Result{}, err
		}
		ims = append(ims, map[string]string{"id": up.Value.Image, "altText": Clip(m.Alt, 4000)})
	}
	if len(ims) == 1 {
		body["content"] = map[string]any{"media": ims[0]}
	} else if len(ims) > 1 {
		body["content"] = map[string]any{"multiImage": map[string]any{"images": ims}}
	}
	hd, err := e.do(ctx, "POST", liAPI+"/rest/posts", h, body, nil)
	if err != nil {
		return Result{}, err
	}
	id := hd.Get("x-restli-id")
	return Result{ID: id, URL: "https://www.linkedin.com/feed/update/" + id + "/"}, nil
}

func liVideo(ctx context.Context, e *Env, h H, urn string, m *Media) (string, error) {
	var up struct {
		Value struct {
			Video, UploadToken string
			Parts              []struct {
				URL   string `json:"uploadUrl"`
				First int64  `json:"firstByte"`
				Last  int64  `json:"lastByte"`
			} `json:"uploadInstructions"`
		}
	}
	if err := e.post(ctx, liAPI+"/rest/videos?action=initializeUpload", h, map[string]any{"initializeUploadRequest": map[string]any{"owner": urn, "fileSizeBytes": m.Size, "uploadCaptions": false, "uploadThumbnail": false}}, &up); err != nil {
		return "", err
	}
	tags := []string{}
	for _, part := range up.Value.Parts {
		n := part.Last - part.First + 1
		if n <= 0 || n > 64<<20 {
			return "", fmt.Errorf("LinkedIn asked for an unexpected upload size")
		}
		b, err := readAt(m.Path, part.First, n)
		if err != nil {
			return "", err
		}
		hd, err := e.do(ctx, "PUT", part.URL, nil, raw{bytes.NewReader(b), n, "application/octet-stream"}, nil)
		if err != nil {
			return "", err
		}
		tags = append(tags, strings.Trim(hd.Get("ETag"), `"`))
	}
	id := up.Value.Video
	if err := e.post(ctx, liAPI+"/rest/videos?action=finalizeUpload", h, map[string]any{"finalizeUploadRequest": map[string]any{"video": id, "uploadToken": up.Value.UploadToken, "uploadedPartIds": tags}}, nil); err != nil {
		return "", err
	}
	return id, e.poll(ctx, 200, func() (bool, error) {
		var s struct{ Status, ProcessingFailureReason string }
		if err := e.get(ctx, liAPI+"/rest/videos/"+url.QueryEscape(id), h, &s); err != nil {
			return false, err
		}
		if s.Status == "PROCESSING_FAILED" {
			return false, fmt.Errorf("LinkedIn could not process the video: %s", s.ProcessingFailureReason)
		}
		return s.Status == "AVAILABLE", nil
	})
}

/* ---------- Pinterest ---------- */

type pinterest struct{}

const pinAPI = "https://api.pinterest.com/v5"

func (pinterest) Info() Info {
	return Info{
		ID: "pinterest", Name: "Pinterest", Color: "#e60023", MaxChars: 800, MaxImages: 5, MaxVideos: 1, NeedMedia: true, OAuth: true, NeedsApp: true,
		Options: []Field{{Name: "board", Label: "Board", Type: "choice", Required: true}, {Name: "title", Label: "Title", Type: "text", Help: "Defaults to the first line"}, {Name: "link", Label: "Destination link", Type: "text", Help: "Defaults to the first link in the text"}},
		AppURL:  "https://developers.pinterest.com/apps/",
		AppHelp: "Request standard access. With trial access, Pins are only visible to you.",
		Profile: ProfileInfo{NameMax: 65, BioMax: 500, EditURL: "https://www.pinterest.com/settings/", Avatar: [2]int{400, 400}, Banner: [2]int{1600, 900}},
	}
}

func (pinterest) AuthURL(_ context.Context, e *Env, r *AuthRequest) (string, error) {
	app := e.App("pinterest")
	return q("https://www.pinterest.com/oauth/", "client_id", app.ClientID, "redirect_uri", r.Redirect, "response_type", "code", "state", r.State, "scope", or(app.Scopes, "boards:read,pins:read,pins:write,user_accounts:read")), nil
}

func (pinterest) Exchange(ctx context.Context, e *Env, r *AuthRequest, code string) ([]Account, error) {
	app := e.App("pinterest")
	var t token
	var a Account
	if err := e.post(ctx, pinAPI+"/oauth/token", basic(app.ClientID, app.ClientSecret), vals("grant_type", "authorization_code", "code", code, "redirect_uri", r.Redirect, "continuous_refresh", "true"), &t); err != nil {
		return nil, err
	}
	if err := t.apply(&a.Creds); err != nil {
		return nil, err
	}
	var me struct {
		ID, Username string
		Image        string `json:"profile_image"`
		Business     string `json:"business_name"`
	}
	if err := e.get(ctx, pinAPI+"/user_account", bearer(a.Creds.Access), &me); err != nil {
		return nil, err
	}
	a.RemoteID, a.Name, a.Handle, a.Avatar, a.URL = or(me.ID, me.Username), or(me.Business, me.Username), me.Username, me.Image, "https://www.pinterest.com/"+me.Username+"/"
	return []Account{a}, nil
}

func (pinterest) RefreshToken(ctx context.Context, e *Env, c *Creds) error {
	app := e.App("pinterest")
	var t token
	if err := e.post(ctx, pinAPI+"/oauth/token", basic(app.ClientID, app.ClientSecret), vals("grant_type", "refresh_token", "refresh_token", c.Refresh), &t); err != nil {
		return err
	}
	return t.apply(c)
}

func (pinterest) Choices(ctx context.Context, e *Env, c *Creds, _ string) ([][2]string, error) {
	var out [][2]string
	mark := ""
	for range 10 {
		var b struct {
			Items    []struct{ ID, Name string }
			Bookmark string
		}
		if err := e.get(ctx, q(pinAPI+"/boards", "page_size", "100", "bookmark", mark), bearer(c.Access), &b); err != nil {
			return nil, err
		}
		for _, i := range b.Items {
			out = append(out, [2]string{i.ID, i.Name})
		}
		if mark = b.Bookmark; mark == "" {
			break
		}
	}
	return out, nil
}

func (pinterest) Publish(ctx context.Context, e *Env, c *Creds, p *Post) (Result, error) {
	h := bearer(c.Access)
	images, video := p.split()
	body := map[string]any{"board_id": p.Opt("board", ""), "title": p.Title(100), "description": p.Text}
	if l := p.Opt("link", firstURL(p.Text)); l != "" {
		body["link"] = l
	}
	if video != nil {
		var up struct {
			ID     string            `json:"media_id"`
			URL    string            `json:"upload_url"`
			Params map[string]string `json:"upload_parameters"`
		}
		if err := e.post(ctx, pinAPI+"/media", h, map[string]string{"media_type": "video"}, &up); err != nil {
			return Result{}, err
		}
		f := &form{}
		for k, v := range up.Params {
			f.field(k, v)
		}
		if err := postSized(ctx, e, up.URL, f.media("file", video)); err != nil {
			return Result{}, err
		}
		if err := e.poll(ctx, 200, func() (bool, error) {
			var s struct{ Status string }
			if err := e.get(ctx, pinAPI+"/media/"+up.ID, h, &s); err != nil {
				return false, err
			}
			if s.Status == "failed" {
				return false, fmt.Errorf("Pinterest could not process the video")
			}
			return s.Status == "succeeded", nil
		}); err != nil {
			return Result{}, err
		}
		src := map[string]any{"source_type": "video_id", "media_id": up.ID}
		if video.ThumbURL != "" {
			src["cover_image_url"] = video.ThumbURL
		} else {
			src["cover_image_key_frame_time"] = 1
		}
		body["media_source"] = src
	} else if len(images) == 1 {
		body["media_source"], body["alt_text"] = map[string]string{"source_type": "image_url", "url": images[0].JPEGURL}, Clip(images[0].Alt, 500)
	} else {
		var items []any
		for _, m := range images {
			items = append(items, map[string]string{"url": m.JPEGURL})
		}
		body["media_source"] = map[string]any{"source_type": "multiple_image_urls", "items": items}
	}
	var out struct{ ID string }
	if err := e.post(ctx, pinAPI+"/pins", h, body, &out); err != nil {
		return Result{}, err
	}
	return Result{ID: out.ID, URL: "https://www.pinterest.com/pin/" + out.ID + "/"}, nil
}

func postSized(ctx context.Context, e *Env, u string, f *form) error {
	tmp, err := os.CreateTemp("", "roost-form-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	r, ct := f.reader()
	defer f.stop()
	n, err := tmp.ReadFrom(r)
	if err != nil {
		return err
	}
	if _, err := tmp.Seek(0, 0); err != nil {
		return err
	}
	_, err = e.do(ctx, "POST", u, H{"Accept": "*/*"}, raw{tmp, n, ct}, nil)
	return err
}

type reddit struct{}

func (reddit) Info() Info {
	return Info{
		ID: "reddit", Name: "Reddit", Color: "#ff4500", MaxChars: 40000, MaxImages: 1, OAuth: true, NeedsApp: true,
		Options: []Field{{Name: "subreddit", Label: "Subreddit", Type: "text", Help: "e.g. selfhosted, or u_yourname for your profile", Required: true}, {Name: "title", Label: "Title", Type: "text", Help: "Defaults to the first line"},
			{Name: "link", Label: "Link", Type: "text", Help: "Makes this a link post"}, {Name: "nsfw", Label: "NSFW", Type: "bool"}, {Name: "spoiler", Label: "Spoiler", Type: "bool"}},
		AppURL:  "https://www.reddit.com/prefs/apps",
		AppHelp: "Create a \"web app\". Reddit may require you to request API access first.",
		Profile: ProfileInfo{NameMax: 30, BioMax: 200, EditURL: "https://www.reddit.com/settings/profile", Avatar: [2]int{256, 256}, Banner: [2]int{1280, 384}},
	}
}

func (reddit) AuthURL(_ context.Context, e *Env, r *AuthRequest) (string, error) {
	app := e.App("reddit")
	return q("https://www.reddit.com/api/v1/authorize", "client_id", app.ClientID, "response_type", "code", "state", r.State, "redirect_uri", r.Redirect, "duration", "permanent", "scope", or(app.Scopes, "identity submit read")), nil
}

func (reddit) Exchange(ctx context.Context, e *Env, r *AuthRequest, code string) ([]Account, error) {
	app := e.App("reddit")
	var t token
	var a Account
	if err := e.post(ctx, "https://www.reddit.com/api/v1/access_token", basic(app.ClientID, app.ClientSecret), vals("grant_type", "authorization_code", "code", code, "redirect_uri", r.Redirect), &t); err != nil {
		return nil, err
	}
	if err := t.apply(&a.Creds); err != nil {
		return nil, err
	}
	var me struct {
		ID, Name string
		Icon     string `json:"icon_img"`
	}
	if err := e.get(ctx, "https://oauth.reddit.com/api/v1/me", bearer(a.Creds.Access), &me); err != nil {
		return nil, err
	}
	a.RemoteID, a.Name, a.Handle, a.Avatar, a.URL = me.ID, me.Name, "u/"+me.Name, html.UnescapeString(me.Icon), "https://www.reddit.com/user/"+me.Name
	a.Creds.Set("name", me.Name)
	return []Account{a}, nil
}

func (reddit) RefreshToken(ctx context.Context, e *Env, c *Creds) error {
	app := e.App("reddit")
	var t token
	if err := e.post(ctx, "https://www.reddit.com/api/v1/access_token", basic(app.ClientID, app.ClientSecret), vals("grant_type", "refresh_token", "refresh_token", c.Refresh), &t); err != nil {
		return err
	}
	return t.apply(c)
}

func (reddit) Publish(ctx context.Context, e *Env, c *Creds, p *Post) (Result, error) {
	h := bearer(c.Access)
	text := Parts(reddit{}.Info(), p.Text)[0]
	v := vals("api_type", "json", "sr", strings.TrimPrefix(strings.TrimPrefix(p.Opt("subreddit", ""), "/"), "r/"), "title", or(p.Title(300), "Image"), "kind", "self", "text", text, "sendreplies", "true",
		"nsfw", strconv.FormatBool(p.Opt("nsfw", "") != ""), "spoiler", strconv.FormatBool(p.Opt("spoiler", "") != ""))
	if l := p.Opt("link", ""); l != "" {
		v.Set("kind", "link")
		v.Set("url", l)
	}
	if len(p.Media) > 0 {
		m := p.Media[0]
		var lease struct {
			Args struct {
				Action string
				Fields []struct{ Name, Value string }
			}
		}
		if err := e.post(ctx, "https://oauth.reddit.com/api/media/asset.json", h, vals("filepath", fileName(m), "mimetype", m.Mime), &lease); err != nil {
			return Result{}, err
		}
		f, key := &form{}, ""
		for _, x := range lease.Args.Fields {
			f.field(x.Name, x.Value)
			if x.Name == "key" {
				key = x.Value
			}
		}
		action := "https:" + strings.TrimPrefix(lease.Args.Action, "https:")
		if err := postSized(ctx, e, action, f.media("file", m)); err != nil {
			return Result{}, err
		}
		v.Set("kind", "image")
		v.Set("url", action+"/"+key)
	}
	var out struct {
		JSON struct {
			Errors [][]any
			Data   struct{ URL, Name string }
		}
	}
	if err := e.post(ctx, "https://oauth.reddit.com/api/submit", h, v, &out); err != nil {
		return Result{}, err
	}
	if len(out.JSON.Errors) > 0 {
		b, _ := json.Marshal(out.JSON.Errors[0])
		msg := string(b)
		if len(out.JSON.Errors[0]) > 1 {
			msg = fmt.Sprint(out.JSON.Errors[0][1])
		}
		return Result{}, &Error{Message: "Reddit: " + msg}
	}
	return Result{ID: out.JSON.Data.Name, URL: or(out.JSON.Data.URL, "https://www.reddit.com/user/"+c.Get("name")+"/submitted/")}, nil
}

func (reddit) Metrics(ctx context.Context, e *Env, c *Creds, id string) (Metrics, error) {
	if id == "" {
		return Metrics{}, ErrNoMetrics
	}
	var out struct {
		Data struct {
			Children []struct {
				Data struct {
					Score    int64
					Comments int64 `json:"num_comments"`
					Cross    int64 `json:"num_crossposts"`
				}
			}
		}
	}
	if err := e.get(ctx, q("https://oauth.reddit.com/api/info", "id", id), bearer(c.Access), &out); err != nil {
		return Metrics{}, err
	}
	if len(out.Data.Children) == 0 {
		return Metrics{}, &Error{Status: 404, Message: "the post no longer exists"}
	}
	d := out.Data.Children[0].Data
	return Metrics{Likes: d.Score, Comments: d.Comments, Shares: d.Cross}, nil
}

/* ---------- Tumblr ---------- */

type tumblr struct{}

const tumAPI = "https://api.tumblr.com/v2"

func (tumblr) Info() Info {
	return Info{
		ID: "tumblr", Name: "Tumblr", Color: "#36465d", MaxChars: 4096, MaxImages: 10, MaxVideos: 1, Mixed: true, OAuth: true, NeedsApp: true,
		Options: []Field{{Name: "tags", Label: "Tags", Type: "text", Help: "Comma separated"}},
		AppURL:  "https://www.tumblr.com/oauth/apps",
		AppHelp: "Register an application and add the callback URL under OAuth2 redirect URLs.",
		Profile: ProfileInfo{NameMax: 60, BioMax: 1000, EditURL: "https://www.tumblr.com/settings", Avatar: [2]int{512, 512}, Banner: [2]int{3000, 1055}},
	}
}

func (tumblr) AuthURL(_ context.Context, e *Env, r *AuthRequest) (string, error) {
	app := e.App("tumblr")
	return q("https://www.tumblr.com/oauth2/authorize", "client_id", app.ClientID, "response_type", "code", "scope", or(app.Scopes, "basic write offline_access"), "state", r.State, "redirect_uri", r.Redirect), nil
}

func (tumblr) Exchange(ctx context.Context, e *Env, r *AuthRequest, code string) ([]Account, error) {
	app := e.App("tumblr")
	var t token
	var c Creds
	if err := e.post(ctx, tumAPI+"/oauth2/token", nil, vals("grant_type", "authorization_code", "code", code, "client_id", app.ClientID, "client_secret", app.ClientSecret, "redirect_uri", r.Redirect), &t); err != nil {
		return nil, err
	}
	if err := t.apply(&c); err != nil {
		return nil, err
	}
	var me struct {
		Response struct {
			User struct {
				Blogs []struct {
					Name, Title, URL, UUID string
					Primary                bool
				}
			}
		}
	}
	if err := e.get(ctx, tumAPI+"/user/info", bearer(c.Access), &me); err != nil {
		return nil, err
	}
	for _, b := range me.Response.User.Blogs {
		if b.Primary {
			c.Set("blog", b.Name)
			return []Account{{RemoteID: or(b.UUID, b.Name), Name: or(b.Title, b.Name), Handle: b.Name, URL: b.URL, Avatar: tumAPI + "/blog/" + b.Name + "/avatar/64", Creds: c}}, nil
		}
	}
	return nil, fmt.Errorf("no Tumblr blog was found")
}

func (tumblr) RefreshToken(ctx context.Context, e *Env, c *Creds) error {
	app := e.App("tumblr")
	var t token
	if err := e.post(ctx, tumAPI+"/oauth2/token", nil, vals("grant_type", "refresh_token", "refresh_token", c.Refresh, "client_id", app.ClientID, "client_secret", app.ClientSecret), &t); err != nil {
		return err
	}
	return t.apply(c)
}

func (tumblr) Publish(ctx context.Context, e *Env, c *Creds, p *Post) (Result, error) {
	content := []any{}
	f := &form{}
	for i, m := range p.Media {
		kind, id := "image", "m"+strconv.Itoa(i)
		media := map[string]any{"type": m.Mime, "identifier": id}
		if m.Video() {
			kind = "video"
			content = append(content, map[string]any{"type": kind, "media": media, "provider": "tumblr"})
			continue
		}
		content = append(content, map[string]any{"type": kind, "media": []any{media}, "alt_text": m.Alt})
	}
	for _, para := range strings.Split(Parts(tumblr{}.Info(), p.Text)[0], "\n\n") {
		if para = strings.TrimSpace(para); para != "" {
			b := map[string]any{"type": "text", "text": para}
			var fm []any
			for _, m := range urlRe.FindAllStringIndex(para, -1) {
				fm = append(fm, map[string]any{"type": "link", "url": para[m[0]:m[1]], "start": len([]rune(para[:m[0]])), "end": len([]rune(para[:m[1]]))})
			}
			if fm != nil {
				b["formatting"] = fm
			}
			content = append(content, b)
		}
	}
	f.json("json", map[string]any{"content": content, "tags": p.Opt("tags", ""), "state": "published"})
	for i, m := range p.Media {
		f.media("m"+strconv.Itoa(i), m)
	}
	var out struct{ Response struct{ ID json.Number } }
	if err := e.post(ctx, tumAPI+"/blog/"+c.Get("blog")+"/posts", bearer(c.Access), f, &out); err != nil {
		return Result{}, err
	}
	id := out.Response.ID.String()
	return Result{ID: id, URL: "https://www.tumblr.com/" + c.Get("blog") + "/" + id}, nil
}

/* ---------- DEV ---------- */

type devto struct{}

func (devto) Info() Info {
	return Info{
		ID: "devto", Name: "DEV", Color: "#3b49df", MaxChars: 100000, MaxImages: 10,
		Fields:  []Field{{Name: "key", Label: "API key", Type: "password", Help: "Create one at dev.to/settings/extensions.", Required: true}},
		Options: []Field{{Name: "title", Label: "Title", Type: "text", Help: "Defaults to the first line"}, {Name: "tags", Label: "Tags", Type: "text", Help: "Up to 4, comma separated"}, {Name: "canonical", Label: "Canonical URL", Type: "text"}},
		Help:    "Posts are Markdown articles. The first image becomes the cover.",
		Profile: ProfileInfo{NameMax: 30, BioMax: 200, EditURL: "https://dev.to/settings", Avatar: [2]int{640, 640}},
	}
}

func (devto) Connect(ctx context.Context, e *Env, f map[string]string) (Account, error) {
	var me struct {
		ID             int64
		Name, Username string
		Image          string `json:"profile_image"`
	}
	k := strings.TrimSpace(f["key"])
	if err := e.get(ctx, "https://dev.to/api/users/me", H{"api-key": k}, &me); err != nil {
		return Account{}, err
	}
	return Account{RemoteID: strconv.FormatInt(me.ID, 10), Name: me.Name, Handle: "@" + me.Username, Avatar: me.Image, URL: "https://dev.to/" + me.Username, Creds: Creds{Access: k}}, nil
}

func (devto) Publish(ctx context.Context, e *Env, c *Creds, p *Post) (Result, error) {
	md := Parts(devto{}.Info(), p.Text)[0]
	art := map[string]any{"title": or(p.Title(128), "Untitled"), "published": true}
	for i, m := range p.Media {
		if i == 0 {
			art["main_image"] = m.URL
			continue
		}
		md += "\n\n![" + strings.NewReplacer("[", "", "]", "").Replace(m.Alt) + "](" + m.URL + ")"
	}
	art["body_markdown"] = md
	if t := p.Opt("tags", ""); t != "" {
		art["tags"] = strings.Split(strings.ReplaceAll(t, " ", ""), ",")
	}
	if u := p.Opt("canonical", ""); u != "" {
		art["canonical_url"] = u
	}
	var out struct {
		ID  int64
		URL string
	}
	err := e.post(ctx, "https://dev.to/api/articles", H{"api-key": c.Access}, map[string]any{"article": art}, &out)
	return Result{ID: strconv.FormatInt(out.ID, 10), URL: out.URL}, err
}

func (devto) Metrics(ctx context.Context, e *Env, c *Creds, id string) (Metrics, error) {
	var out struct {
		L int64 `json:"public_reactions_count"`
		C int64 `json:"comments_count"`
	}
	err := e.get(ctx, "https://dev.to/api/articles/"+id, H{"api-key": c.Access}, &out)
	return Metrics{Likes: out.L, Comments: out.C}, err
}

/* ---------- WordPress ---------- */

type wordpress struct{}

func (wordpress) Info() Info {
	return Info{
		ID: "wordpress", Name: "WordPress", Color: "#21759b", MaxChars: 200000, MaxImages: 20, MaxVideos: 5, Mixed: true,
		Fields: []Field{{Name: "site", Label: "Site address", Type: "text", Help: "e.g. https://blog.example.com", Required: true}, {Name: "username", Label: "Username", Type: "text", Required: true},
			{Name: "password", Label: "Application password", Type: "password", Help: "Users, Profile, Application Passwords. Not your login password.", Required: true}},
		Options: []Field{{Name: "title", Label: "Title", Type: "text", Help: "Defaults to the first line"}, {Name: "status", Label: "Publish as", Type: "select", Choices: [][2]string{{"", "Published"}, {"draft", "Draft"}, {"private", "Private"}}}},
		Profile: ProfileInfo{NameMax: 100, BioMax: 1000, Auto: []string{"name", "bio", "website"}, Avatar: [2]int{512, 512}},
	}
}

func (wordpress) Connect(ctx context.Context, e *Env, f map[string]string) (Account, error) {
	s := strings.TrimRight(strings.TrimSpace(f["site"]), "/")
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return Account{}, fmt.Errorf("that is not a valid site address")
	}
	c := Creds{Access: f["password"]}
	c.Set("site", s)
	c.Set("user", strings.TrimSpace(f["username"]))
	var me struct {
		ID      int64
		Name    string
		Avatars map[string]string `json:"avatar_urls"`
	}
	if err := e.get(ctx, s+"/wp-json/wp/v2/users/me", basic(c.Get("user"), c.Access), &me); err != nil {
		return Account{}, err
	}
	return Account{RemoteID: s + "#" + strconv.FormatInt(me.ID, 10), Name: u.Host + u.Path, Handle: me.Name, Avatar: me.Avatars["96"], URL: s, Creds: c}, nil
}

func (wordpress) Publish(ctx context.Context, e *Env, c *Creds, p *Post) (Result, error) {
	api, h := c.Get("site")+"/wp-json/wp/v2", basic(c.Get("user"), c.Access)
	var b strings.Builder
	for _, para := range strings.Split(Parts(wordpress{}.Info(), p.Text)[0], "\n\n") {
		if para = strings.TrimSpace(para); para != "" {
			b.WriteString("<p>")
			b.WriteString(strings.ReplaceAll(html.EscapeString(para), "\n", "<br>"))
			b.WriteString("</p>\n")
		}
	}
	var featured int64
	for _, m := range p.Media {
		body, done, err := file(m)
		if err != nil {
			return Result{}, err
		}
		var up struct {
			ID  int64
			URL string `json:"source_url"`
		}
		_, err = e.do(ctx, "POST", api+"/media", h.with("Content-Disposition", `attachment; filename="`+fileName(m)+`"`), body, &up)
		done()
		if err != nil {
			return Result{}, err
		}
		switch src := html.EscapeString(up.URL); {
		case m.Video():
			b.WriteString(`<video controls src="`)
			b.WriteString(src)
			b.WriteString(`"></video>` + "\n")
		case featured == 0:
			featured = up.ID
		default:
			b.WriteString(`<img src="`)
			b.WriteString(src)
			b.WriteString(`" alt="`)
			b.WriteString(html.EscapeString(m.Alt))
			b.WriteString(`">` + "\n")
		}
	}
	body := map[string]any{"title": or(p.Title(200), "Untitled"), "content": b.String(), "status": p.Opt("status", "publish")}
	if featured > 0 {
		body["featured_media"] = featured
	}
	var out struct {
		ID   int64
		Link string
	}
	err := e.post(ctx, api+"/posts", h, body, &out)
	return Result{ID: strconv.FormatInt(out.ID, 10), URL: out.Link}, err
}

func (wordpress) UpdateProfile(ctx context.Context, e *Env, c *Creds, p *Profile) error {
	b := map[string]string{}
	if p.Name != "" {
		b["name"] = p.Name
	}
	if p.Bio != "" {
		b["description"] = p.Bio
	}
	if p.Website != "" {
		b["url"] = p.Website
	}
	return e.post(ctx, c.Get("site")+"/wp-json/wp/v2/users/me", basic(c.Get("user"), c.Access), b, nil)
}
