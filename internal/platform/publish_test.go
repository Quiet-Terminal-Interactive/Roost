package platform

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kohanmathers/roost/internal/config"
)

type fake struct {
	t     *testing.T
	rules [][2]string
	log   []string
	auth  []string
}

func (f *fake) RoundTrip(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
		if r.ContentLength > 0 && int64(len(body)) != r.ContentLength {
			f.t.Errorf("%s: Content-Length %d but sent %d bytes", r.URL, r.ContentLength, len(body))
		}
	}
	f.log = append(f.log, r.Method+" "+r.URL.String()+"\n"+string(body))
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	for _, rule := range f.rules {
		m, u, _ := strings.Cut(rule[0], " ")
		if r.Method == m && strings.Contains(r.URL.String(), u) {
			h, out := http.Header{"Content-Type": {"application/json"}}, rule[1]
			if v, ok := strings.CutPrefix(out, "header:"); ok {
				k, val, _ := strings.Cut(v, "=")
				h.Set(k, val)
				out = ""
			}
			return &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(out)), Request: r}, nil
		}
	}
	f.t.Errorf("unexpected request: %s %s", r.Method, r.URL)
	return &http.Response{StatusCode: 404, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{}")), Request: r}, nil
}

func env(t *testing.T, rules ...[2]string) (*Env, *fake) {
	f := &fake{t: t, rules: rules}
	return &Env{HTTP: &http.Client{Transport: f}, App: func(string) config.App { return config.App{ClientID: "id", ClientSecret: "sec"} }, Site: "https://roost.test", Poll: time.Millisecond}, f
}

func attachment(t *testing.T, mime string, size int) *Media {
	p := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(p, []byte(strings.Repeat("z", size)), 0o600); err != nil {
		t.Fatal(err)
	}
	return &Media{Path: p, Name: "f.jpg", Mime: mime, Alt: "a cat", URL: "https://roost.test/media/f", JPEGURL: "https://roost.test/media/f.jpg", Size: int64(size), Width: 10, Height: 10,
		Shrink: func(int) ([]byte, int, int, error) { return []byte("jpeg"), 10, 10, nil }}
}

func TestPublish(t *testing.T) {
	const img, vid = "image/jpeg", "video/mp4"
	for _, c := range []struct {
		name, platform string
		media          []string
		size           int
		text           string
		opts, creds    map[string]string
		rules          [][2]string
		url            string
		want           []string
	}{
		{name: "thread with image", platform: "x", media: []string{img}, text: "one\n---\ntwo", creds: map[string]string{"username": "me"},
			rules: [][2]string{{"POST /2/media/upload/initialize", `{"data":{"id":"77"}}`}, {"POST /77/append", ""}, {"POST /77/finalize", `{"data":{"id":"77"}}`}, {"POST /2/media/metadata", "{}"}, {"POST api.x.com/2/tweets", `{"data":{"id":"5"}}`}},
			url:   "https://x.com/me/status/5", want: []string{`"media_ids":["77"]`, `"in_reply_to_tweet_id":"5"`, `"total_bytes":10`}},
		{name: "video in chunks", platform: "x", media: []string{vid}, size: 5 << 20, text: "v",
			rules: [][2]string{{"POST /initialize", `{"data":{"id":"7"}}`}, {"POST /7/append", ""}, {"POST /7/finalize", `{"data":{"id":"7","processing_info":{"state":"pending"}}}`}, {"GET command=STATUS", `{"data":{"processing_info":{"state":"succeeded"}}}`}, {"POST /2/tweets", `{"data":{"id":"5"}}`}},
			url:   "https://x.com/i/status/5", want: []string{"tweet_video", "segment_index"}},
		{name: "link", platform: "facebook", text: "hi https://a.test/x", creds: map[string]string{"id": "9"}, rules: [][2]string{{"POST /9/feed", `{"id":"9_1"}`}}, url: "https://www.facebook.com/9_1", want: []string{"link=https%3A%2F%2Fa.test%2Fx"}},
		{name: "photos", platform: "facebook", media: []string{img, img}, text: "hi", creds: map[string]string{"id": "9"}, rules: [][2]string{{"POST /9/photos", `{"id":"p"}`}, {"POST /9/feed", `{"id":"9_1"}`}}, url: "https://www.facebook.com/9_1", want: []string{"attached_media%5B1%5D"}},
		{name: "carousel", platform: "instagram", media: []string{img, vid}, text: "cap", creds: map[string]string{"id": "3"},
			rules: [][2]string{{"POST /3/media_publish", `{"id":"m"}`}, {"POST /3/media", `{"id":"c"}`}, {"GET /c?fields=status_code", `{"status_code":"FINISHED"}`}, {"GET /m?fields=permalink", `{"id":"m","permalink":"https://ig.test/m"}`}},
			url:   "https://ig.test/m", want: []string{"children=c%2Cc", "is_carousel_item=true", "video_url=", "caption=cap", "f.jpg"}},
		{name: "chain", platform: "threads", text: "one\n---\ntwo", creds: map[string]string{"id": "3"},
			rules: [][2]string{{"POST /3/threads_publish", `{"id":"m"}`}, {"POST /3/threads", `{"id":"c"}`}, {"GET /c?fields=status", `{"status":"FINISHED"}`}, {"GET /m?fields=permalink", `{"id":"m","permalink":"https://th.test/m"}`}},
			url:   "https://th.test/m", want: []string{"reply_to_id=m"}},
		{name: "video", platform: "tiktok", media: []string{vid}, text: "clip", opts: map[string]string{"privacy": "SELF_ONLY"},
			rules: [][2]string{{"POST /creator_info/query/", `{"data":{"privacy_level_options":["SELF_ONLY"]},"error":{"code":"ok"}}`}, {"POST /video/init/", `{"data":{"publish_id":"p","upload_url":"https://up.test/x"}}`}, {"PUT up.test/x", ""}, {"POST /status/fetch/", `{"data":{"status":"PUBLISH_COMPLETE"}}`}},
			want:  []string{`"total_chunk_count":1`, `"privacy_level":"SELF_ONLY"`}},
		{name: "video", platform: "youtube", media: []string{vid}, text: "My title\nmore", rules: [][2]string{{"POST uploadType=resumable", "header:Location=https://up.test/y"}, {"PUT up.test/y", `{"id":"vv"}`}}, url: "https://www.youtube.com/watch?v=vv", want: []string{`"title":"My title"`}},
		{name: "image", platform: "linkedin", media: []string{img}, text: "Hello (world) #tag", creds: map[string]string{"urn": "urn:li:person:1"},
			rules: [][2]string{{"POST /rest/images", `{"value":{"uploadUrl":"https://up.test/l","image":"urn:li:image:1"}}`}, {"PUT up.test/l", ""}, {"POST /rest/posts", "header:X-Restli-Id=urn:li:share:1"}},
			url:   "https://www.linkedin.com/feed/update/urn:li:share:1/", want: []string{`Hello \\(world\\) #tag`, "urn:li:image:1"}},
		{name: "image", platform: "bluesky", media: []string{img}, text: "héy #tag https://a.test", creds: map[string]string{"service": "https://pds.test", "did": "did:1", "handle": "me.test"},
			rules: [][2]string{{"POST uploadBlob", `{"blob":{"ref":"b"}}`}, {"POST createRecord", `{"uri":"at://did:1/app.bsky.feed.post/k","cid":"c"}`}},
			url:   "https://bsky.app/profile/me.test/post/k", want: []string{`"byteStart":5`, "app.bsky.embed.images"}},
		{name: "text", platform: "mastodon", text: "toot", creds: map[string]string{"host": "https://m.test"}, rules: [][2]string{{"POST /api/v1/statuses", `{"id":"1","url":"https://m.test/@me/1"}`}}, url: "https://m.test/@me/1", want: []string{"toot"}},
		{name: "image", platform: "pinterest", media: []string{img}, text: "Pin", opts: map[string]string{"board": "b1"}, rules: [][2]string{{"POST /v5/pins", `{"id":"1"}`}}, url: "https://www.pinterest.com/pin/1/", want: []string{`"board_id":"b1"`}},
		{name: "text", platform: "reddit", text: "Title\nBody", opts: map[string]string{"subreddit": "r/test"}, rules: [][2]string{{"POST /api/submit", `{"json":{"errors":[],"data":{"url":"https://r.test/1","name":"t3_1"}}}`}}, url: "https://r.test/1", want: []string{"sr=test", "kind=self"}},
		{name: "image", platform: "reddit", media: []string{img}, text: "Title", opts: map[string]string{"subreddit": "test"}, creds: map[string]string{"name": "me"},
			rules: [][2]string{{"POST /api/media/asset.json", `{"args":{"action":"//s3.test","fields":[{"name":"key","value":"k1"}]}}`}, {"POST https://s3.test", ""}, {"POST /api/submit", `{"json":{"data":{}}}`}}, url: "https://www.reddit.com/user/me/submitted/", want: []string{"kind=image", "s3.test%2Fk1"}},
		{name: "image", platform: "tumblr", media: []string{img}, text: "Hi", creds: map[string]string{"blog": "b"}, rules: [][2]string{{"POST /blog/b/posts", `{"response":{"id":123456789012345678}}`}}, url: "https://www.tumblr.com/b/123456789012345678", want: []string{`"identifier":"m0"`}},
		{name: "text", platform: "telegram", text: "Hi", creds: map[string]string{"chat": "1", "username": "chan"}, rules: [][2]string{{"POST /sendMessage", `{"ok":true,"result":{"message_id":4}}`}}, url: "https://t.me/chan/4", want: []string{"Hi"}},
		{name: "image", platform: "telegram", media: []string{img}, text: "Hi", creds: map[string]string{"chat": "1", "username": "chan"}, rules: [][2]string{{"POST /sendPhoto", `{"ok":true,"result":{"message_id":4}}`}}, url: "https://t.me/chan/4", want: []string{"caption"}},
		{name: "image", platform: "discord", media: []string{img}, text: "Hi @everyone", creds: map[string]string{"guild": "g"}, rules: [][2]string{{"POST /hook?wait=true", `{"id":"1","channel_id":"c"}`}}, url: "https://discord.com/channels/g/c/1", want: []string{`"parse":["users"]`, "files[0]"}},
		{name: "text", platform: "slack", text: "a < b", rules: [][2]string{{"POST /hook", "ok"}}, want: []string{`\u0026lt;`}},
		{name: "text", platform: "lemmy", text: "Title\nBody", opts: map[string]string{"community": "!c@l.test"}, creds: map[string]string{"host": "https://l.test"}, rules: [][2]string{{"GET /api/v3/community", `{"community_view":{"community":{"id":8}}}`}, {"POST /api/v3/post", `{"post_view":{"post":{"id":2}}}`}}, url: "https://l.test/post/2", want: []string{`"community_id":8`}},
		{name: "article", platform: "devto", text: "Title\nBody", rules: [][2]string{{"POST /api/articles", `{"id":3,"url":"https://dev.to/x"}`}}, url: "https://dev.to/x", want: []string{"body_markdown"}},
		{name: "post", platform: "wordpress", media: []string{img}, text: "Title\n\n<b>x</b>", creds: map[string]string{"site": "https://w.test", "user": "u"}, rules: [][2]string{{"POST /wp/v2/media", `{"id":6,"source_url":"https://w.test/i.jpg"}`}, {"POST /wp/v2/posts", `{"id":3,"link":"https://w.test/3"}`}}, url: "https://w.test/3", want: []string{`"featured_media":6`, `\u0026lt;b\u0026gt;`}},
	} {
		t.Run(c.platform+" "+c.name, func(t *testing.T) {
			e, f := env(t, c.rules...)
			p, ok := Get(c.platform)
			if !ok {
				t.Fatal("no such platform")
			}
			post := &Post{Text: c.text, Options: c.opts, Key: "k"}
			for _, m := range c.media {
				post.Media = append(post.Media, attachment(t, m, max(c.size, 10)))
			}
			if bad := Check(p.Info(), 0, post); len(bad) > 0 {
				t.Fatalf("Check: %v", bad)
			}
			res, err := p.Publish(context.Background(), e, &Creds{Access: "https://tok.test/hook", Extra: c.creds}, post)
			if err != nil {
				t.Fatal(err)
			}
			if res.URL != c.url {
				t.Errorf("url %q, want %q", res.URL, c.url)
			}
			all := strings.Join(f.log, "\n")
			for _, w := range c.want {
				if !strings.Contains(all, w) {
					t.Errorf("requests lack %q:\n%.1500s", w, all)
				}
			}
		})
	}
	seen := map[string]bool{}
	for _, p := range All {
		i := p.Info()
		if seen[i.ID] {
			t.Errorf("%s is listed twice", i.ID)
		}
		seen[i.ID] = true
		_, oauth := p.(OAuther)
		_, conn := p.(Connector)
		if oauth == conn || oauth != i.OAuth {
			t.Errorf("%s must be either an OAuther or a Connector, and Info must agree", i.ID)
		}
	}
}

func TestErrorsHideTokens(t *testing.T) {
	e := &Env{HTTP: &http.Client{Transport: failing{}}, Poll: time.Millisecond}
	p, _ := Get("telegram")
	_, err := p.Publish(context.Background(), e, &Creds{Access: "123:SECRET", Extra: map[string]string{"chat": "1"}}, &Post{Text: "x"})
	if err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("got %v", err)
	}
}

type failing struct{}

func (failing) RoundTrip(*http.Request) (*http.Response, error) { return nil, io.ErrUnexpectedEOF }

func TestCount(t *testing.T) {
	for s, n := range map[string]int{"hello": 5, "see https://example.com/a/very/long/path/indeed ok": 4 + 23 + 3, "日本": 4, "é": 1} {
		if got := Count("x", s); got != n {
			t.Errorf("Count(x, %q) = %d, want %d", s, got, n)
		}
	}
	x, _ := Get("x")
	if bad := Check(x.Info(), 0, &Post{Text: strings.Repeat("a", 281)}); len(bad) != 1 {
		t.Errorf("281 characters: %v", bad)
	}
	ig, _ := Get("instagram")
	if bad := Check(ig.Info(), 0, &Post{Text: "no picture"}); len(bad) == 0 {
		t.Error("Instagram accepted a post without media")
	}
}

func TestLargeImagesAreShrunk(t *testing.T) {
	for id, rules := range map[string][][2]string{
		"x":        {{"POST /initialize", `{"data":{"id":"7"}}`}, {"POST /7/append", ""}, {"POST /7/finalize", `{"data":{"id":"7"}}`}, {"POST /2/tweets", `{"data":{"id":"5"}}`}},
		"telegram": {{"POST /sendPhoto", `{"ok":true,"result":{"message_id":4}}`}},
	} {
		e, f := env(t, rules...)
		m := &Media{Path: "/does/not/exist", Mime: "image/png", Size: 11_000_000, Shrink: func(int) ([]byte, int, int, error) { return []byte("small"), 1, 1, nil }}
		p, _ := Get(id)
		if _, err := p.Publish(context.Background(), e, &Creds{Access: "t"}, &Post{Text: "a", Media: []*Media{m}}); err != nil {
			t.Error(id, err)
		}
		if all := strings.Join(f.log, "\n"); !strings.Contains(all, "small") || !strings.Contains(all, "image/jpeg") {
			t.Error(id, "sent the original")
		}
	}
}

func TestMetaExpired(t *testing.T) {
	for b, want := range map[string]bool{`{"error":{"type":"OAuthException","code":190}}`: true, `{"error":{"type":"OAuthException","code":100}}`: false, `{"error":"no"}`: false, `[]`: false} {
		if metaExpired([]byte(b)) != want {
			t.Error(b)
		}
	}
}
