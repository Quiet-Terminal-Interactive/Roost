package platform

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
)

type x struct{}

func (x) Info() Info {
	return Info{
		ID: "x", Name: "X", Color: "#0f1419", MaxChars: 280, MaxImages: 4, MaxVideos: 1, Threads: true, OAuth: true, NeedsApp: true,
		Options: []Field{{Name: "reply", Label: "Who can reply", Type: "select", Choices: [][2]string{{"", "Everyone"}, {"following", "Accounts you follow"}, {"mentionedUsers", "Only mentioned accounts"}}}},
		AppURL:  "https://developer.x.com/en/portal/dashboard",
		AppHelp: "Create an app with OAuth 2.0, type \"Web App\", read and write. X bills your developer account for API posts.",
		Profile: ProfileInfo{NameMax: 50, BioMax: 160, EditURL: "https://x.com/settings/profile", Avatar: [2]int{400, 400}, Banner: [2]int{1500, 500}},
	}
}

func challenge(verifier string) string {
	s := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(s[:])
}

func basic(id, secret string) H {
	return H{"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte(id+":"+secret))}
}

func (x) AuthURL(_ context.Context, e *Env, r *AuthRequest) (string, error) {
	return q("https://x.com/i/oauth2/authorize", "response_type", "code", "client_id", e.App("x").ClientID, "redirect_uri", r.Redirect, "state", r.State,
		"scope", or(e.App("x").Scopes, "tweet.read tweet.write users.read media.write offline.access"), "code_challenge", challenge(r.Verifier), "code_challenge_method", "S256"), nil
}

func (x) Exchange(ctx context.Context, e *Env, r *AuthRequest, code string) ([]Account, error) {
	var t token
	var a Account
	app := e.App("x")
	if err := e.post(ctx, "https://api.x.com/2/oauth2/token", basic(app.ClientID, app.ClientSecret),
		vals("grant_type", "authorization_code", "code", code, "redirect_uri", r.Redirect, "code_verifier", r.Verifier, "client_id", app.ClientID), &t); err != nil {
		return nil, err
	}
	if err := t.apply(&a.Creds); err != nil {
		return nil, err
	}
	var me struct {
		Data struct {
			ID, Name, Username string
			Avatar             string `json:"profile_image_url"`
		}
	}
	if err := e.get(ctx, "https://api.x.com/2/users/me?user.fields=profile_image_url", bearer(a.Creds.Access), &me); err != nil {
		return nil, err
	}
	a.RemoteID, a.Name, a.Handle, a.Avatar, a.URL = me.Data.ID, me.Data.Name, "@"+me.Data.Username, me.Data.Avatar, "https://x.com/"+me.Data.Username
	a.Creds.Set("username", me.Data.Username)
	return []Account{a}, nil
}

func (x) RefreshToken(ctx context.Context, e *Env, c *Creds) error {
	var t token
	app := e.App("x")
	if err := e.post(ctx, "https://api.x.com/2/oauth2/token", basic(app.ClientID, app.ClientSecret),
		vals("grant_type", "refresh_token", "refresh_token", c.Refresh, "client_id", app.ClientID), &t); err != nil {
		return err
	}
	return t.apply(c)
}

const xMaxImage = 5_000_000

func (p x) upload(ctx context.Context, e *Env, h H, m *Media) (string, error) {
	cat := "tweet_image"
	if m.Video() {
		cat = "tweet_video"
	} else if m.Mime == "image/gif" {
		cat = "tweet_gif"
	}
	mime, size, read := m.Mime, m.Size, func(off, n int64) ([]byte, error) { return readAt(m.Path, off, n) }
	if cat == "tweet_image" && size > xMaxImage {
		b, _, _, err := m.Shrink(xMaxImage)
		if err != nil {
			return "", err
		}
		mime, size, read = "image/jpeg", int64(len(b)), func(off, n int64) ([]byte, error) { return b[off : off+n], nil }
	}
	type info struct {
		Data struct {
			ID         string
			Processing *struct {
				State string
				Error struct{ Message string }
			} `json:"processing_info"`
		}
	}
	var in info
	base := "https://api.x.com/2/media/upload"
	if err := e.post(ctx, base+"/initialize", h, map[string]any{"media_type": mime, "total_bytes": size, "media_category": cat}, &in); err != nil {
		return "", err
	}
	id := in.Data.ID
	const chunk = 4 << 20
	for i, off := 0, int64(0); off < size; i, off = i+1, off+chunk {
		b, err := read(off, min(chunk, size-off))
		if err != nil {
			return "", err
		}
		f := (&form{}).field("segment_index", strconv.Itoa(i)).bytes("media", fileName(m), "application/octet-stream", b)
		if err := e.post(ctx, base+"/"+id+"/append", h, f, nil); err != nil {
			return "", err
		}
	}
	var fin info
	if err := e.post(ctx, base+"/"+id+"/finalize", h, nil, &fin); err != nil {
		return "", err
	}
	if fin.Data.Processing != nil {
		err := e.poll(ctx, 150, func() (bool, error) {
			var s info
			if err := e.get(ctx, q(base, "command", "STATUS", "media_id", id), h, &s); err != nil {
				return false, err
			}
			if s.Data.Processing == nil || s.Data.Processing.State == "succeeded" {
				return true, nil
			}
			if s.Data.Processing.State == "failed" {
				return false, fmt.Errorf("X could not process the media: %s", s.Data.Processing.Error.Message)
			}
			return false, nil
		})
		if err != nil {
			return "", err
		}
	}
	if m.Alt != "" && !m.Video() {
		_ = e.post(ctx, "https://api.x.com/2/media/metadata", h, map[string]any{"id": id, "metadata": map[string]any{"alt_text": map[string]string{"text": Clip(m.Alt, 1000)}}}, nil)
	}
	return id, nil
}

func (p x) Publish(ctx context.Context, e *Env, c *Creds, post *Post) (Result, error) {
	h := bearer(c.Access)
	var ids []string
	for _, m := range post.Media {
		id, err := p.upload(ctx, e, h, m)
		if err != nil {
			return Result{}, err
		}
		ids = append(ids, id)
	}
	return chain(Parts(p.Info(), post.Text), func(i int, text string, prev Result) (Result, error) {
		body := map[string]any{"text": text}
		if i == 0 {
			if len(ids) > 0 {
				body["media"] = map[string]any{"media_ids": ids}
			}
			if r := post.Opt("reply", ""); r != "" {
				body["reply_settings"] = r
			}
		} else {
			body["reply"] = map[string]string{"in_reply_to_tweet_id": prev.ID}
		}
		var out struct{ Data struct{ ID string } }
		if err := e.post(ctx, "https://api.x.com/2/tweets", h, body, &out); err != nil {
			return Result{}, err
		}
		return Result{ID: out.Data.ID, URL: "https://x.com/" + or(c.Get("username"), "i") + "/status/" + out.Data.ID}, nil
	})
}

func (x) Metrics(ctx context.Context, e *Env, c *Creds, id string) (Metrics, error) {
	if m := e.App("x").Metrics; m == nil || !*m {
		return Metrics{}, ErrNoMetrics
	}
	var out struct {
		Data struct {
			M struct {
				Likes   int64 `json:"like_count"`
				Replies int64 `json:"reply_count"`
				Posts   int64 `json:"retweet_count"`
				Quotes  int64 `json:"quote_count"`
				Views   int64 `json:"impression_count"`
			} `json:"public_metrics"`
		}
	}
	err := e.get(ctx, "https://api.x.com/2/tweets/"+id+"?tweet.fields=public_metrics", bearer(c.Access), &out)
	m := out.Data.M
	return Metrics{m.Likes, m.Replies, m.Posts + m.Quotes, m.Views}, err
}

var ErrNoMetrics = &Error{Message: "metrics are not available"}

func hasScope(scopes, s string) bool {
	for _, f := range strings.FieldsFunc(scopes, func(r rune) bool { return r == ' ' || r == ',' }) {
		if f == s {
			return true
		}
	}
	return false
}
