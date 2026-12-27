package server

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"html/template"
	"io/fs"
	"strings"
	"time"

	"github.com/kohanmathers/roost/internal/media"
	"github.com/kohanmathers/roost/internal/platform"
)

func (s *Server) funcs() template.FuncMap {
	icons := map[string]string{}
	if b, err := fs.ReadFile(s.web, "icons.json"); err == nil {
		json.Unmarshal(b, &icons)
	}
	hashes := map[string]string{}
	fs.WalkDir(s.web, "static", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := fs.ReadFile(s.web, p)
			h := fnv.New32a()
			h.Write(b)
			hashes[p] = fmt.Sprintf("%x", h.Sum32())
		}
		return nil
	})
	return template.FuncMap{
		"asset": func(p string) string {
			if s.dev {
				return "/" + p
			}
			return "/" + p + "?v=" + hashes[p]
		},
		"dict": func(kv ...any) map[string]any {
			m := map[string]any{}
			for i := 0; i+1 < len(kv); i += 2 {
				m[kv[i].(string)] = kv[i+1]
			}
			return m
		},
		"platform": func(id string) platform.Info {
			if p, ok := platform.Get(id); ok {
				return p.Info()
			}
			return platform.Info{ID: id, Name: id, Color: "#626f86"}
		},
		"picon": func(id string) template.HTML {
			if d := icons[id]; d != "" {
				return template.HTML(`<svg viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><path d="` + template.HTMLEscapeString(d) + `"/></svg>`)
			}
			n := "?"
			if p, ok := platform.Get(id); ok {
				n = p.Info().Name[:1]
			}
			return template.HTML("<b>" + n + "</b>")
		},
		"human": media.Human,
		"clip":  func(n int, s string) string { return platform.Clip(strings.Join(strings.Fields(s), " "), n) },
		"ago":   ago,
		"num":   num,
		"file":  s.app.FileURL,
		"join":  strings.Join,
		"split": strings.Split,
		"has": func(list, x string) bool {
			for _, v := range strings.Split(list, ",") {
				if v == x {
					return true
				}
			}
			return false
		},
		"initial": func(s string) string {
			for _, r := range strings.TrimLeft(s, "@") {
				return strings.ToUpper(string(r))
			}
			return "?"
		},
		"hue": func(s string) int {
			h := fnv.New32a()
			h.Write([]byte(s))
			return int(h.Sum32() % 360)
		},
		"hm":       func(m int) string { return fmt.Sprintf("%02d:%02d", m/60, m%60) },
		"isvideo":  func(m string) bool { return strings.HasPrefix(m, "video/") },
		"add":      func(a, b int) int { return a + b },
		"css":      func(s string) template.CSS { return template.CSS(s) },
		"jsonattr": func(v any) (string, error) { b, err := json.Marshal(v); return string(b), err },
		"allplatforms": func() []platform.Info {
			var out []platform.Info
			for _, p := range platform.All {
				out = append(out, p.Info())
			}
			return out
		},
		"days":  func() []int { return []int{7, 30, 90} },
		"half":  func(f float64) float64 { return f / 2 },
		"deref": func(b *bool) bool { return b != nil && *b },
		"gb": func(mb int64) string {
			if mb < 0 {
				return "Unlimited"
			}
			return media.Human(mb << 20)
		},
		"pagetab": func(d map[string]any) any {
			if t, ok := d["Tab"]; ok {
				return t
			}
			return ""
		},
		"barpath": func(x, y, w, h float64) string {
			r := min(4, w/2, h)
			return fmt.Sprintf("M%.1f %.1fv%.1fq0 %.1f %.1f %.1fh%.1fq%.1f 0 %.1f %.1fv%.1fz", x, y+h, -(h - r), -r, r, -r, w-2*r, r, r, r, h-r)
		},
		"host": func(u string) string {
			_, u, _ = strings.Cut(u, "://")
			u, _, _ = strings.Cut(u, "/")
			return u
		},
	}
}

func num(n int64) string {
	switch {
	case n >= 1_000_000:
		return strings.Replace(fmt.Sprintf("%.1fM", float64(n)/1e6), ".0", "", 1)
	case n >= 10_000:
		return strings.Replace(fmt.Sprintf("%.1fK", float64(n)/1e3), ".0", "", 1)
	}
	s := fmt.Sprint(n)
	if len(s) > 3 {
		s = s[:len(s)-3] + "," + s[len(s)-3:]
	}
	return s
}

func ago(n int64) string {
	if n == 0 {
		return "never"
	}
	d, suffix, prefix := time.Since(time.Unix(n, 0)), " ago", ""
	if d < 0 {
		d, suffix, prefix = -d, "", "in "
	}
	unit := func(k int, s string) string {
		if k != 1 {
			s += "s"
		}
		return fmt.Sprintf("%s%d %s%s", prefix, k, s, suffix)
	}
	switch {
	case d < time.Minute:
		if prefix != "" {
			return "in a moment"
		}
		return "just now"
	case d < time.Hour:
		return unit(int(d.Minutes()), "minute")
	case d < 24*time.Hour:
		return unit(int(d.Hours()), "hour")
	case d < 60*24*time.Hour:
		return unit(int(d.Hours()/24), "day")
	}
	return unit(int(d.Hours()/24/30), "month")
}
