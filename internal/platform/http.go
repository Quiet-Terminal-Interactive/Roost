package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

type Error struct {
	Status    int
	Message   string
	Retryable bool
	After     time.Duration
	Auth      bool
}

func (e *Error) Error() string {
	if e.Status == 0 {
		return e.Message
	}
	return fmt.Sprintf("%s (HTTP %d)", e.Message, e.Status)
}

type H map[string]string

func bearer(t string) H { return H{"Authorization": "Bearer " + t} }

func (h H) with(k, v string) H {
	out := H{k: v}
	for a, b := range h {
		if a != k {
			out[a] = b
		}
	}
	return out
}

type raw struct {
	r    io.Reader
	size int64
	mime string
}

func (e *Env) do(ctx context.Context, method, u string, h H, body, out any) (http.Header, error) {
	var r io.Reader
	ct, size := "", int64(-1)
	switch b := body.(type) {
	case nil:
	case url.Values:
		r, ct = strings.NewReader(b.Encode()), "application/x-www-form-urlencoded"
	case raw:
		r, ct, size = b.r, b.mime, b.size
	case *form:
		r, ct = b.reader()
		defer b.stop()
	default:
		j, err := json.Marshal(b)
		if err != nil {
			return nil, err
		}
		r, ct = bytes.NewReader(j), "application/json; charset=UTF-8"
	}
	req, err := http.NewRequestWithContext(ctx, method, u, r)
	if err != nil {
		return nil, errors.New("invalid address")
	}
	if size >= 0 {
		req.ContentLength = size
	}
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "web:roost:v1 (self-hosted social scheduler)")
	for k, v := range h {
		req.Header.Set(k, v)
	}
	res, err := e.HTTP.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("could not reach %s: %w", req.URL.Hostname(), err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if res.StatusCode >= 300 {
		after, _ := strconv.Atoi(res.Header.Get("Retry-After"))
		return res.Header, &Error{
			Status: res.StatusCode, Message: message(b, req.URL.Hostname()), After: time.Duration(after) * time.Second,
			Retryable: res.StatusCode == 429 || res.StatusCode == 503, Auth: res.StatusCode == 401 || metaExpired(b),
		}
	}
	if err != nil {
		return res.Header, fmt.Errorf("reading the reply from %s: %w", req.URL.Hostname(), err)
	}
	if out != nil && len(b) > 0 {
		if err := json.Unmarshal(b, out); err != nil {
			return res.Header, fmt.Errorf("%s sent an unexpected reply", req.URL.Hostname())
		}
	}
	return res.Header, nil
}

func (e *Env) get(ctx context.Context, u string, h H, out any) error {
	_, err := e.do(ctx, "GET", u, h, nil, out)
	return err
}

func (e *Env) post(ctx context.Context, u string, h H, body, out any) error {
	_, err := e.do(ctx, "POST", u, h, body, out)
	return err
}

func metaExpired(b []byte) bool {
	var v struct {
		Error struct {
			Type string
			Code int
		}
	}
	_ = json.Unmarshal(b, &v)
	return v.Error.Type == "OAuthException" && v.Error.Code == 190
}

func message(b []byte, host string) string {
	var v any
	if json.Unmarshal(b, &v) == nil {
		if s := dig(v); s != "" {
			return Clip(s, 300)
		}
	}
	return host + " refused the request"
}

func dig(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case []any:
		for _, x := range t {
			if s := dig(x); s != "" {
				return s
			}
		}
	case map[string]any:
		for _, k := range []string{"error_user_msg", "detail", "error_description", "message", "description", "errors", "error", "title", "reason"} {
			if s := dig(t[k]); s != "" {
				return s
			}
		}
	}
	return ""
}

type form struct {
	parts []formPart
	pr    *io.PipeReader
}
type formPart struct {
	name, value, file, mime, path string
	data                          []byte
}

func (f *form) field(name, value string) *form {
	f.parts = append(f.parts, formPart{name: name, value: value})
	return f
}
func (f *form) json(name string, v any) *form {
	b, _ := json.Marshal(v)
	f.parts = append(f.parts, formPart{name: name, value: string(b), mime: "application/json"})
	return f
}
func (f *form) media(name string, m *Media) *form {
	f.parts = append(f.parts, formPart{name: name, file: fileName(m), mime: m.Mime, path: m.Path})
	return f
}
func (f *form) bytes(name, file, mime string, b []byte) *form {
	f.parts = append(f.parts, formPart{name: name, file: file, mime: mime, data: b})
	return f
}

func fileName(m *Media) string {
	ext := map[string]string{"image/jpeg": ".jpg", "image/png": ".png", "image/gif": ".gif", "image/webp": ".webp", "video/mp4": ".mp4", "video/quicktime": ".mov", "video/webm": ".webm"}[m.Mime]
	return "media" + ext
}

func (f *form) reader() (io.Reader, string) {
	pr, pw := io.Pipe()
	f.pr = pr
	w := multipart.NewWriter(pw)
	go func() {
		err := func() error {
			for _, p := range f.parts {
				h := textproto.MIMEHeader{}
				cd := fmt.Sprintf(`form-data; name="%s"`, p.name)
				if p.file != "" {
					cd += fmt.Sprintf(`; filename="%s"`, p.file)
				}
				h.Set("Content-Disposition", cd)
				if p.mime != "" {
					h.Set("Content-Type", p.mime)
				}
				pw, err := w.CreatePart(h)
				if err != nil {
					return err
				}
				var src io.Reader = strings.NewReader(p.value)
				if p.data != nil {
					src = bytes.NewReader(p.data)
				} else if p.path != "" {
					file, err := os.Open(p.path)
					if err != nil {
						return err
					}
					_, err = io.Copy(pw, file)
					file.Close()
					if err != nil {
						return err
					}
					continue
				}
				if _, err := io.Copy(pw, src); err != nil {
					return err
				}
			}
			return w.Close()
		}()
		pw.CloseWithError(err)
	}()
	return pr, w.FormDataContentType()
}

func (f *form) stop() {
	if f.pr != nil {
		f.pr.Close()
	}
}

func file(m *Media) (raw, func(), error) {
	f, err := os.Open(m.Path)
	if err != nil {
		return raw{}, nil, err
	}
	return raw{f, m.Size, m.Mime}, func() { f.Close() }, nil
}

type token struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
	Expires int64  `json:"expires_in"`
	Scope   any    `json:"scope"`
	OpenID  string `json:"open_id"`
	Error   string `json:"error"`
	Detail  string `json:"error_description"`
}

func (t *token) apply(c *Creds) error {
	if t.Access == "" {
		msg := t.Detail
		if msg == "" {
			msg = "the platform did not return an access token"
		}
		return &Error{Message: msg, Auth: true}
	}
	c.Access = t.Access
	if t.Refresh != "" {
		c.Refresh = t.Refresh
	}
	c.Expires = 0
	if t.Expires > 0 {
		c.Expires = time.Now().Unix() + t.Expires
	}
	return nil
}

func q(base string, kv ...string) string {
	v := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		v.Set(kv[i], kv[i+1])
	}
	return base + "?" + v.Encode()
}

func vals(kv ...string) url.Values {
	v := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		v.Set(kv[i], kv[i+1])
	}
	return v
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
