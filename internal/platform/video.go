package platform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

type tiktok struct{}

const ttAPI = "https://open.tiktokapis.com/v2"

func (tiktok) Info() Info {
	return Info{
		ID: "tiktok", Name: "TikTok", Color: "#fe2c55", MaxChars: 2200, MaxImages: 35, MaxVideos: 1, NeedMedia: true, OAuth: true, NeedsApp: true,
		Options: []Field{
			{Name: "privacy", Label: "Who can view", Type: "choice", Required: true},
			{Name: "comments", Label: "Allow comments", Type: "bool"}, {Name: "duet", Label: "Allow duets", Type: "bool"}, {Name: "stitch", Label: "Allow stitches", Type: "bool"},
			{Name: "disclose", Label: "Disclose promotional content", Type: "bool"}, {Name: "own_brand", Label: "Your brand", Type: "bool"}, {Name: "paid", Label: "Branded content", Type: "bool"},
		},
		Help:    "By posting you agree to TikTok's Music Usage Confirmation.",
		AppURL:  "https://developers.tiktok.com/apps/",
		AppHelp: "Add Login Kit and the Content Posting API with Direct Post. Until TikTok audits the app it can only post privately. Photo posts need this server's domain verified.",
		Profile: ProfileInfo{NameMax: 30, BioMax: 80, EditURL: "https://www.tiktok.com/setting", Avatar: [2]int{720, 720}},
	}
}

func (tiktok) AuthURL(_ context.Context, e *Env, r *AuthRequest) (string, error) {
	app := e.App("tiktok")
	return q("https://www.tiktok.com/v2/auth/authorize/", "client_key", app.ClientID, "response_type", "code", "redirect_uri", r.Redirect, "state", r.State,
		"scope", or(app.Scopes, "user.info.basic,video.publish")), nil
}

func (tiktok) Exchange(ctx context.Context, e *Env, r *AuthRequest, code string) ([]Account, error) {
	app := e.App("tiktok")
	var t token
	var a Account
	if err := e.post(ctx, ttAPI+"/oauth/token/", nil, vals("client_key", app.ClientID, "client_secret", app.ClientSecret, "code", code, "grant_type", "authorization_code", "redirect_uri", r.Redirect), &t); err != nil {
		return nil, err
	}
	if err := t.apply(&a.Creds); err != nil {
		return nil, err
	}
	var me struct {
		Data struct {
			User struct {
				ID     string `json:"open_id"`
				Name   string `json:"display_name"`
				Avatar string `json:"avatar_url"`
			}
		}
	}
	if err := e.get(ctx, ttAPI+"/user/info/?fields=open_id,display_name,avatar_url", bearer(a.Creds.Access), &me); err != nil {
		return nil, err
	}
	u := me.Data.User
	a.RemoteID, a.Name, a.Avatar = or(u.ID, t.OpenID), u.Name, u.Avatar
	return []Account{a}, nil
}

func (tiktok) RefreshToken(ctx context.Context, e *Env, c *Creds) error {
	app := e.App("tiktok")
	var t token
	if err := e.post(ctx, ttAPI+"/oauth/token/", nil, vals("client_key", app.ClientID, "client_secret", app.ClientSecret, "grant_type", "refresh_token", "refresh_token", c.Refresh), &t); err != nil {
		return err
	}
	return t.apply(c)
}

func (tiktok) Choices(ctx context.Context, e *Env, c *Creds, _ string) ([][2]string, error) {
	cr, err := tiktok{}.Creator(ctx, e, c)
	return cr.Privacy, err
}

func (tiktok) Creator(ctx context.Context, e *Env, c *Creds) (Creator, error) {
	var out struct {
		Data struct {
			Nickname   string   `json:"creator_nickname"`
			Username   string   `json:"creator_username"`
			Levels     []string `json:"privacy_level_options"`
			NoComments bool     `json:"comment_disabled"`
			NoDuet     bool     `json:"duet_disabled"`
			NoStitch   bool     `json:"stitch_disabled"`
			MaxSeconds int      `json:"max_video_post_duration_sec"`
		}
		Error struct{ Code, Message string }
	}
	if err := e.post(ctx, ttAPI+"/post/publish/creator_info/query/", bearer(c.Access), map[string]any{}, &out); err != nil {
		return Creator{}, err
	}
	switch code := out.Error.Code; code {
	case "", "ok":
	case "spam_risk_too_many_posts":
		return Creator{}, errors.New("this TikTok account has reached its daily posting limit. Try again later")
	case "reached_active_user_cap":
		return Creator{}, errors.New("this TikTok app has reached its daily limit of accounts. Try again tomorrow")
	case "spam_risk_user_banned_from_posting":
		return Creator{}, errors.New("TikTok has blocked this account from making new posts")
	default:
		return Creator{}, fmt.Errorf("this TikTok account can't post right now, try again later: %s", or(out.Error.Message, code))
	}
	d := out.Data
	names := map[string]string{"PUBLIC_TO_EVERYONE": "Everyone", "MUTUAL_FOLLOW_FRIENDS": "Friends", "FOLLOWER_OF_CREATOR": "Followers", "SELF_ONLY": "Only me"}
	cr := Creator{Name: d.Nickname, Handle: d.Username, NoComments: d.NoComments, NoDuet: d.NoDuet, NoStitch: d.NoStitch, MaxSeconds: d.MaxSeconds}
	for _, l := range d.Levels {
		cr.Privacy = append(cr.Privacy, [2]string{l, or(names[l], l)})
	}
	return cr, nil
}

func checkTikTok(p *Post) []string {
	var out []string
	own, paid := p.Opt("own_brand", "") != "", p.Opt("paid", "") != ""
	if p.Opt("disclose", "") != "" && !own && !paid {
		out = append(out, "Say if the post promotes your brand, a third party, or both")
	}
	if paid && p.Opt("privacy", "") == "SELF_ONLY" {
		out = append(out, "Branded content visibility cannot be set to private")
	}
	return out
}

func (tiktok) Publish(ctx context.Context, e *Env, c *Creds, p *Post) (Result, error) {
	images, video := p.split()
	cr, err := tiktok{}.Creator(ctx, e, c)
	if err != nil {
		return Result{}, err
	}
	privacy := p.Opt("privacy", "")
	if !slices.ContainsFunc(cr.Privacy, func(l [2]string) bool { return l[0] == privacy }) {
		return Result{}, errors.New("this TikTok account no longer allows the chosen \"Who can view\" setting. Duplicate the post and pick another")
	}
	if video != nil && cr.MaxSeconds > 0 && video.Duration > float64(cr.MaxSeconds) {
		return Result{}, fmt.Errorf("the video is longer than the %d seconds this TikTok account can post", cr.MaxSeconds)
	}
	info := map[string]any{
		"privacy_level": privacy, "disable_comment": cr.NoComments || p.Opt("comments", "") == "",
		"brand_organic_toggle": p.Opt("own_brand", "") != "", "brand_content_toggle": p.Opt("paid", "") != "",
	}
	var out struct {
		Data struct {
			ID     string `json:"publish_id"`
			Upload string `json:"upload_url"`
		}
	}
	if video != nil {
		info["title"], info["disable_duet"], info["disable_stitch"] = p.Text, cr.NoDuet || p.Opt("duet", "") == "", cr.NoStitch || p.Opt("stitch", "") == ""
		chunk, n := video.Size, int64(1)
		if video.Size > 64<<20 {
			chunk = 32 << 20
			n = video.Size / chunk
		}
		if err := e.post(ctx, ttAPI+"/post/publish/video/init/", bearer(c.Access), map[string]any{"post_info": info,
			"source_info": map[string]any{"source": "FILE_UPLOAD", "video_size": video.Size, "chunk_size": chunk, "total_chunk_count": n}}, &out); err != nil {
			return Result{}, err
		}
		for i := range n {
			from, to := i*chunk, (i+1)*chunk
			if i == n-1 {
				to = video.Size
			}
			b, err := readAt(video.Path, from, to-from)
			if err != nil {
				return Result{}, err
			}
			if _, err := e.do(ctx, "PUT", out.Data.Upload, H{"Content-Range": fmt.Sprintf("bytes %d-%d/%d", from, to-1, video.Size)}, raw{bytes.NewReader(b), int64(len(b)), video.Mime}, nil); err != nil {
				return Result{}, err
			}
		}
	} else {
		var urls []string
		for _, m := range images {
			urls = append(urls, m.JPEGURL)
		}
		info["title"], info["description"] = p.Title(90), p.Text
		if err := e.post(ctx, ttAPI+"/post/publish/content/init/", bearer(c.Access), map[string]any{"post_info": info, "post_mode": "DIRECT_POST", "media_type": "PHOTO",
			"source_info": map[string]any{"source": "PULL_FROM_URL", "photo_cover_index": 0, "photo_images": urls}}, &out); err != nil {
			return Result{}, err
		}
	}
	r := Result{ID: out.Data.ID}
	err = e.poll(ctx, 150, func() (bool, error) {
		var s struct {
			Data struct {
				Status string
				Reason string  `json:"fail_reason"`
				IDs    []int64 `json:"publicaly_available_post_id"`
			}
		}
		if err := e.post(ctx, ttAPI+"/post/publish/status/fetch/", bearer(c.Access), map[string]string{"publish_id": out.Data.ID}, &s); err != nil {
			var pe *Error
			if errors.As(err, &pe) && pe.Retryable {
				return false, nil
			}
			return false, err
		}
		switch s.Data.Status {
		case "FAILED":
			return false, fmt.Errorf("TikTok rejected the post: %s", s.Data.Reason)
		case "PUBLISH_COMPLETE":
			if len(s.Data.IDs) > 0 {
				r.ID = strconv.FormatInt(s.Data.IDs[0], 10)
			}
			return true, nil
		}
		return false, nil
	})
	return r, err
}

/* ---------- YouTube ---------- */

type youtube struct{}

const ytAPI = "https://www.googleapis.com/youtube/v3"

func (youtube) Info() Info {
	return Info{
		ID: "youtube", Name: "YouTube", Color: "#ff0033", MaxChars: 5000, MaxVideos: 1, NeedVideo: true, OAuth: true, NeedsApp: true,
		Options: []Field{
			{Name: "title", Label: "Title", Type: "text", Help: "Defaults to the first line. Vertical videos up to 3 minutes become Shorts."},
			{Name: "privacy", Label: "Visibility", Type: "select", Choices: [][2]string{{"", "Public"}, {"unlisted", "Unlisted"}, {"private", "Private"}}},
			{Name: "tags", Label: "Tags", Type: "text", Help: "Comma separated"}, {Name: "kids", Label: "Made for kids", Type: "bool"},
		},
		AppURL:  "https://console.cloud.google.com/apis/credentials",
		AppHelp: "Enable the YouTube Data API v3 and create an OAuth client of type \"Web application\". Google keeps uploads from unverified projects private until the project passes its audit.",
		Profile: ProfileInfo{NameMax: 100, BioMax: 1000, Auto: []string{"bio", "banner"}, EditURL: "https://studio.youtube.com/channel/editing/profile", Avatar: [2]int{800, 800}, Banner: [2]int{2560, 1440}},
	}
}

func (youtube) AuthURL(_ context.Context, e *Env, r *AuthRequest) (string, error) {
	app := e.App("youtube")
	return q("https://accounts.google.com/o/oauth2/v2/auth", "client_id", app.ClientID, "redirect_uri", r.Redirect, "response_type", "code", "state", r.State, "access_type", "offline", "prompt", "consent",
		"scope", or(app.Scopes, "https://www.googleapis.com/auth/youtube.upload https://www.googleapis.com/auth/youtube")), nil
}

func (youtube) Exchange(ctx context.Context, e *Env, r *AuthRequest, code string) ([]Account, error) {
	app := e.App("youtube")
	var t token
	var c Creds
	if err := e.post(ctx, "https://oauth2.googleapis.com/token", nil, vals("client_id", app.ClientID, "client_secret", app.ClientSecret, "code", code, "grant_type", "authorization_code", "redirect_uri", r.Redirect), &t); err != nil {
		return nil, err
	}
	if err := t.apply(&c); err != nil {
		return nil, err
	}
	var ch struct {
		Items []struct {
			ID      string
			Snippet struct {
				Title, CustomURL string
				Thumbnails       struct{ Default struct{ URL string } }
			}
		}
	}
	if err := e.get(ctx, ytAPI+"/channels?part=snippet&mine=true", bearer(c.Access), &ch); err != nil {
		return nil, err
	}
	var out []Account
	for _, i := range ch.Items {
		c.Set("id", i.ID)
		out = append(out, Account{RemoteID: i.ID, Name: i.Snippet.Title, Handle: i.Snippet.CustomURL, Avatar: i.Snippet.Thumbnails.Default.URL, URL: "https://www.youtube.com/channel/" + i.ID, Creds: c})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("this Google account has no YouTube channel")
	}
	return out[:1], nil
}

func (youtube) RefreshToken(ctx context.Context, e *Env, c *Creds) error {
	app := e.App("youtube")
	var t token
	if err := e.post(ctx, "https://oauth2.googleapis.com/token", nil, vals("client_id", app.ClientID, "client_secret", app.ClientSecret, "grant_type", "refresh_token", "refresh_token", c.Refresh), &t); err != nil {
		return err
	}
	return t.apply(c)
}

func (youtube) Publish(ctx context.Context, e *Env, c *Creds, p *Post) (Result, error) {
	_, v := p.split()
	clean := strings.NewReplacer("<", "", ">", "").Replace
	var tags []string
	for _, t := range strings.Split(p.Opt("tags", ""), ",") {
		if t = strings.TrimSpace(t); t != "" {
			tags = append(tags, t)
		}
	}
	h := bearer(c.Access)
	hd, err := e.do(ctx, "POST", "https://www.googleapis.com/upload/youtube/v3/videos?uploadType=resumable&part=snippet,status",
		h.with("X-Upload-Content-Type", v.Mime).with("X-Upload-Content-Length", strconv.FormatInt(v.Size, 10)), map[string]any{
			"snippet": map[string]any{"title": or(clean(p.Title(100)), "Untitled"), "description": clean(p.Text), "tags": tags},
			"status":  map[string]any{"privacyStatus": p.Opt("privacy", "public"), "selfDeclaredMadeForKids": p.Opt("kids", "") != ""},
		}, nil)
	if err != nil {
		return Result{}, err
	}
	body, done, err := file(v)
	if err != nil {
		return Result{}, err
	}
	defer done()
	var out struct{ ID string }
	if _, err := e.do(ctx, "PUT", hd.Get("Location"), h, body, &out); err != nil {
		return Result{}, err
	}
	return Result{ID: out.ID, URL: "https://www.youtube.com/watch?v=" + out.ID}, nil
}

func (youtube) Metrics(ctx context.Context, e *Env, c *Creds, id string) (Metrics, error) {
	var out struct {
		Items []struct {
			Statistics struct{ ViewCount, LikeCount, CommentCount string }
		}
	}
	if err := e.get(ctx, q(ytAPI+"/videos", "part", "statistics", "id", id), bearer(c.Access), &out); err != nil {
		return Metrics{}, err
	}
	if len(out.Items) == 0 {
		return Metrics{}, &Error{Status: http.StatusNotFound, Message: "the video no longer exists"}
	}
	s := out.Items[0].Statistics
	n := func(s string) int64 { v, _ := strconv.ParseInt(s, 10, 64); return v }
	return Metrics{Likes: n(s.LikeCount), Comments: n(s.CommentCount), Views: n(s.ViewCount)}, nil
}

func (youtube) UpdateProfile(ctx context.Context, e *Env, c *Creds, p *Profile) error {
	h := bearer(c.Access)
	var cur struct {
		Items []struct {
			ID       string         `json:"id"`
			Branding map[string]any `json:"brandingSettings"`
		} `json:"items"`
	}
	if err := e.get(ctx, ytAPI+"/channels?part=brandingSettings&mine=true", h, &cur); err != nil {
		return err
	}
	if len(cur.Items) == 0 {
		return fmt.Errorf("the channel was not found")
	}
	b := cur.Items[0].Branding
	if b == nil {
		b = map[string]any{}
	}
	if p.Bio != "" {
		ch, _ := b["channel"].(map[string]any)
		if ch == nil {
			ch = map[string]any{}
		}
		ch["description"] = p.Bio
		b["channel"] = ch
	}
	if p.Banner != nil {
		var up struct{ URL string }
		if err := e.post(ctx, "https://www.googleapis.com/upload/youtube/v3/channelBanners/insert?uploadType=media", h, raw{bytes.NewReader(p.Banner.Data), int64(len(p.Banner.Data)), "image/jpeg"}, &up); err != nil {
			return err
		}
		b["image"] = map[string]string{"bannerExternalUrl": up.URL}
	}
	_, err := e.do(ctx, "PUT", ytAPI+"/channels?part=brandingSettings", h, map[string]any{"id": cur.Items[0].ID, "brandingSettings": b}, nil)
	return err
}
