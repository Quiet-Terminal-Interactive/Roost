// Package platform talks to the social networks.
package platform

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kohanmathers/roost/internal/config"
)

type Info struct {
	ID            string        `json:"id"`
	Name          string        `json:"name"`
	Color         string        `json:"color"`
	MaxChars      int           `json:"max_chars"`
	MaxImages     int           `json:"max_images"`
	MaxVideos     int           `json:"max_videos"`
	Mixed         bool          `json:"mixed"`
	NeedMedia     bool          `json:"need_media"`
	NeedVideo     bool          `json:"need_video"`
	Threads       bool          `json:"threads"`
	OAuth         bool          `json:"oauth"`
	NeedsApp      bool          `json:"needs_app"`
	Fields        []Field       `json:"-"`
	Options       []Field       `json:"options"`
	Help          string        `json:"-"`
	AppHelp       string        `json:"-"`
	AppURL        string        `json:"-"`
	Profile       ProfileInfo   `json:"-"`
	RefreshBefore time.Duration `json:"-"`
}

type Field struct {
	Name     string      `json:"name"`
	Label    string      `json:"label"`
	Type     string      `json:"type"`
	Help     string      `json:"help,omitempty"`
	Default  string      `json:"default,omitempty"`
	Required bool        `json:"required,omitempty"`
	Choices  [][2]string `json:"choices,omitempty"`
}

type ProfileInfo struct {
	NameMax, BioMax int
	Auto            []string
	EditURL         string
	Avatar, Banner  [2]int
}

func (p ProfileInfo) Can(part string) bool {
	for _, a := range p.Auto {
		if a == part {
			return true
		}
	}
	return false
}

type Creds struct {
	Access  string            `json:"access,omitempty"`
	Refresh string            `json:"refresh,omitempty"`
	Expires int64             `json:"expires,omitempty"`
	Extra   map[string]string `json:"extra,omitempty"`
}

func (c *Creds) Get(k string) string { return c.Extra[k] }
func (c *Creds) Set(k, v string) {
	if c.Extra == nil {
		c.Extra = map[string]string{}
	}
	c.Extra[k] = v
}

type Account struct {
	RemoteID, Name, Handle, Avatar, URL string
	MaxChars                            int
	Creds                               Creds
}

type Media struct {
	Path, Name, Mime, Alt string
	URL, JPEGURL          string
	ThumbURL              string
	Size                  int64
	Width, Height         int
	Duration              float64
	Shrink                func(max int) ([]byte, int, int, error)
}

func (m *Media) Video() bool { return strings.HasPrefix(m.Mime, "video/") }

type Post struct {
	Text    string
	Media   []*Media
	Options map[string]string
	Key     string
}

func (p *Post) Opt(name, def string) string {
	if v := strings.TrimSpace(p.Options[name]); v != "" {
		return v
	}
	return def
}

func (p *Post) Title(max int) string {
	t := p.Opt("title", "")
	if t == "" {
		t, _, _ = strings.Cut(strings.TrimSpace(p.Text), "\n")
	}
	return Clip(t, max)
}

func (p *Post) split() (images []*Media, video *Media) {
	for _, m := range p.Media {
		if m.Video() {
			if video == nil {
				video = m
			}
		} else {
			images = append(images, m)
		}
	}
	return
}

type Result struct {
	ID, URL string
	Warning string
}

type Metrics struct{ Likes, Comments, Shares, Views int64 }

type Profile struct {
	Name, Bio, Website string
	Avatar, Banner     *Image
}

type Image struct {
	Data []byte
	URL  string
}

type Provider interface {
	Info() Info
	Publish(context.Context, *Env, *Creds, *Post) (Result, error)
}

type AuthRequest struct {
	Redirect, State, Verifier string
	Fields                    map[string]string
	Extra                     map[string]string
}

type OAuther interface {
	AuthURL(context.Context, *Env, *AuthRequest) (string, error)
	Exchange(ctx context.Context, e *Env, r *AuthRequest, code string) ([]Account, error)
}
type Connector interface {
	Connect(ctx context.Context, e *Env, fields map[string]string) (Account, error)
}
type Refresher interface {
	RefreshToken(context.Context, *Env, *Creds) error
}
type Metricser interface {
	Metrics(ctx context.Context, e *Env, c *Creds, id string) (Metrics, error)
}
type Chooser interface {
	Choices(ctx context.Context, e *Env, c *Creds, field string) ([][2]string, error)
}
type Creatorer interface {
	Creator(context.Context, *Env, *Creds) (Creator, error)
}

type Creator struct {
	Name       string      `json:"name"`
	Handle     string      `json:"handle"`
	Privacy    [][2]string `json:"privacy"`
	NoComments bool        `json:"no_comments"`
	NoDuet     bool        `json:"no_duet"`
	NoStitch   bool        `json:"no_stitch"`
	MaxSeconds int         `json:"max_seconds"`
}

type Profiler interface {
	UpdateProfile(context.Context, *Env, *Creds, *Profile) error
}

type Env struct {
	HTTP *http.Client
	App  func(platform string) config.App
	Site string
	Poll time.Duration
}

func (e *Env) poll(ctx context.Context, tries int, check func() (bool, error)) error {
	for range tries {
		if ok, err := check(); ok || err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(e.Poll):
		}
	}
	return errors.New("the platform took too long to process the media")
}

var All = []Provider{
	x{}, instagram{}, facebook{}, threads{}, tiktok{}, youtube{}, linkedin{}, bluesky{}, mastodon{}, pinterest{}, reddit{},
	tumblr{}, telegram{}, discord{}, slack{}, lemmy{}, devto{}, wordpress{},
}

var byID = func() map[string]Provider {
	m := map[string]Provider{}
	for _, p := range All {
		m[p.Info().ID] = p
	}
	return m
}()

func Get(id string) (Provider, bool) { p, ok := byID[id]; return p, ok }

var urlRe = regexp.MustCompile(`https?://[^\s<>"]+[^\s<>".,;:!?)\]'}]`)

func Count(platform, text string) int {
	if platform != "x" {
		return utf8.RuneCountInString(text)
	}
	n := 0
	text = urlRe.ReplaceAllStringFunc(text, func(string) string { n += 23; return "" })
	for _, r := range text {
		if r <= 4351 || (r >= 8192 && r <= 8205) || (r >= 8208 && r <= 8223) || (r >= 8242 && r <= 8247) {
			n++
		} else {
			n += 2
		}
	}
	return n
}

var threadRe = regexp.MustCompile(`(?m)^[ \t]*---[ \t]*$`)

func Parts(i Info, text string) []string {
	var out []string
	for _, s := range threadRe.Split(strings.ReplaceAll(text, "\r\n", "\n"), -1) {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return []string{""}
	}
	if !i.Threads {
		return []string{strings.Join(out, "\n\n")}
	}
	return out
}

func Check(i Info, max int, p *Post) []string {
	var out []string
	if max == 0 {
		max = i.MaxChars
	}
	parts := Parts(i, p.Text)
	for n, s := range parts {
		if c := Count(i.ID, s); max > 0 && c > max {
			where := "The text"
			if len(parts) > 1 {
				where = fmt.Sprintf("Part %d", n+1)
			}
			out = append(out, fmt.Sprintf("%s is %d characters over the limit of %d", where, c-max, max))
		}
	}
	images, videos := 0, 0
	for _, m := range p.Media {
		if m.Video() {
			videos++
		} else {
			images++
		}
	}
	switch {
	case i.NeedVideo && videos == 0:
		out = append(out, "A video is required")
	case i.NeedMedia && images+videos == 0:
		out = append(out, "An image or video is required")
	case images+videos == 0 && strings.TrimSpace(p.Text) == "":
		out = append(out, "The post is empty")
	}
	if images > i.MaxImages {
		if i.MaxImages == 0 {
			out = append(out, "Images are not supported")
		} else {
			out = append(out, fmt.Sprintf("At most %d images are allowed", i.MaxImages))
		}
	}
	if videos > i.MaxVideos {
		if i.MaxVideos == 0 {
			out = append(out, "Videos are not supported")
		} else {
			out = append(out, fmt.Sprintf("At most %d video is allowed", i.MaxVideos))
		}
	}
	if images > 0 && videos > 0 && !i.Mixed {
		out = append(out, "Images and video can't be mixed in one post")
	}
	if i.Mixed && images > 0 && videos > 0 && images+videos > i.MaxImages {
		out = append(out, fmt.Sprintf("At most %d attachments are allowed", i.MaxImages))
	}
	for _, o := range i.Options {
		if o.Required && p.Opt(o.Name, "") == "" {
			out = append(out, o.Label+" is required")
		}
	}
	if i.ID == "tiktok" {
		out = append(out, checkTikTok(p)...)
	}
	return out
}

func Clip(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return strings.TrimSpace(string(r[:max-1])) + "…"
}

func firstURL(s string) string { return urlRe.FindString(s) }

func readAt(path string, off, n int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b := make([]byte, n)
	k, err := f.ReadAt(b, off)
	if err != nil && !(errors.Is(err, io.EOF) && int64(k) == n) {
		return nil, err
	}
	return b, nil
}

func chain(parts []string, send func(i int, text string, prev Result) (Result, error)) (Result, error) {
	var first, prev Result
	for i, s := range parts {
		r, err := send(i, s, prev)
		if err != nil {
			if i == 0 {
				return r, err
			}
			first.Warning = fmt.Sprintf("Only %d of %d parts were posted: %v", i, len(parts), err)
			return first, nil
		}
		if i == 0 {
			first = r
		}
		prev = r
	}
	return first, nil
}
