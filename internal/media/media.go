// Package media stores uploads on disk and makes the variants platforms need.
package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"

	"github.com/kohanmathers/roost/internal/secret"
)

const maxPixels = 60_000_000
const maxJPEG = 8_000_000

var ErrType = errors.New("only JPEG, PNG, GIF, WebP, MP4, MOV and WebM files are supported")
var ErrSize = errors.New("the file is too large")

type Store struct{ Dir string }

type Info struct {
	Key, Mime, Thumb, JPEG string
	Size                   int64
	Width, Height          int
	Duration               float64
}

var exts = map[string]string{"image/jpeg": ".jpg", "image/png": ".png", "image/gif": ".gif", "image/webp": ".webp", "video/mp4": ".mp4", "video/quicktime": ".mov", "video/webm": ".webm"}

func (s *Store) Path(name string) string { return filepath.Join(s.Dir, name[:2], name) }

var nameRe = regexp.MustCompile(`^[A-Za-z0-9_-]{24,40}\.(jpg|png|gif|webp|mp4|mov|webm)$`)

func Valid(name string) bool { return nameRe.MatchString(name) }

func sniff(b []byte) string {
	if len(b) >= 12 && string(b[4:8]) == "ftyp" {
		if string(b[8:10]) == "qt" {
			return "video/quicktime"
		}
		switch string(b[8:12]) {
		case "heic", "heix", "mif1", "avif", "heif", "msf1":
			return ""
		}
		return "video/mp4"
	}
	m := http.DetectContentType(b)
	if exts[m] == "" {
		return ""
	}
	return m
}

func (s *Store) Save(ctx context.Context, r io.Reader, max int64) (*Info, error) {
	head := make([]byte, 512)
	n, err := io.ReadFull(r, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("the file is empty")
		}
		return nil, err
	}
	in := &Info{Mime: sniff(head[:n])}
	if in.Mime == "" {
		return nil, ErrType
	}
	id := secret.Token(18)
	in.Key = id + exts[in.Mime]
	path := s.Path(in.Key)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			s.Delete(in.Key, in.Thumb, in.JPEG)
		}
	}()
	in.Size, err = io.Copy(f, io.LimitReader(io.MultiReader(bytes.NewReader(head[:n]), r), max+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, err
	}
	if in.Size > max {
		return nil, ErrSize
	}
	if strings.HasPrefix(in.Mime, "video/") {
		s.video(ctx, in, id)
	} else if err := s.image(in, id); err != nil {
		return nil, err
	}
	ok = true
	return in, nil
}

func decode(path string) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	c, _, err := image.DecodeConfig(f)
	if err != nil {
		return nil, errors.New("the image is damaged or not supported")
	}
	if c.Width <= 0 || c.Height <= 0 || c.Width > maxPixels/c.Height {
		return nil, errors.New("the image has too many pixels")
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	img, _, err := image.Decode(f)
	if err != nil {
		return nil, errors.New("the image is damaged or not supported")
	}
	return orient(img, orientation(path)), nil
}

func (s *Store) image(in *Info, id string) error {
	img, err := decode(s.Path(in.Key))
	if err != nil {
		return err
	}
	in.Width, in.Height = img.Bounds().Dx(), img.Bounds().Dy()
	if in.Mime != "image/jpeg" || in.Size > maxJPEG {
		in.JPEG = id + "_full.jpg"
		full := fit(img, 4096)
		for _, q := range []int{92, 80, 60} {
			if err := s.write(in.JPEG, full, q); err != nil {
				return err
			}
			if f, err := os.Stat(s.Path(in.JPEG)); err != nil {
				return err
			} else if f.Size() <= maxJPEG {
				break
			}
		}
	}
	in.Thumb = id + "_thumb.jpg"
	return s.write(in.Thumb, fit(img, 640), 80)
}

func (s *Store) write(name string, img image.Image, q int) error {
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: q}); err != nil {
		return err
	}
	return os.WriteFile(s.Path(name), b.Bytes(), 0o644)
}

func fit(img image.Image, max int) image.Image {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if m := maxInt(w, h); m > max {
		w, h = maxInt(1, w*max/m), maxInt(1, h*max/m)
	}
	return render(img, b, w, h)
}

func render(img image.Image, src image.Rectangle, w, h int) image.Image {
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(dst, dst.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.CatmullRom.Scale(dst, dst.Bounds(), img, src, draw.Over, nil)
	return dst
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func (s *Store) Shrink(key string, max int) ([]byte, int, int, error) {
	img, err := decode(s.Path(key))
	if err != nil {
		return nil, 0, 0, err
	}
	for _, side := range []int{2400, 2000, 1600, 1200, 900, 600} {
		out := fit(img, side)
		for _, q := range []int{90, 80, 68} {
			var b bytes.Buffer
			if err := jpeg.Encode(&b, out, &jpeg.Options{Quality: q}); err != nil {
				return nil, 0, 0, err
			}
			if b.Len() <= max {
				return b.Bytes(), out.Bounds().Dx(), out.Bounds().Dy(), nil
			}
		}
	}
	return nil, 0, 0, errors.New("the image could not be made small enough")
}

func (s *Store) Crop(key string, w, h int) ([]byte, error) {
	img, err := decode(s.Path(key))
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	cw, ch := b.Dx(), b.Dx()*h/w
	if ch > b.Dy() {
		cw, ch = b.Dy()*w/h, b.Dy()
	}
	cw, ch = maxInt(cw, 1), maxInt(ch, 1)
	x, y := b.Min.X+(b.Dx()-cw)/2, b.Min.Y+(b.Dy()-ch)/2
	var out bytes.Buffer
	err = jpeg.Encode(&out, render(img, image.Rect(x, y, x+cw, y+ch), w, h), &jpeg.Options{Quality: 90})
	return out.Bytes(), err
}

func (s *Store) Put(b []byte) (string, error) {
	name := secret.Token(18) + ".jpg"
	if err := os.MkdirAll(filepath.Dir(s.Path(name)), 0o755); err != nil {
		return "", err
	}
	return name, os.WriteFile(s.Path(name), b, 0o644)
}

func (s *Store) video(ctx context.Context, in *Info, id string) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	path := s.Path(in.Key)
	out, err := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-protocol_whitelist", "file", "-select_streams", "v:0", "-show_entries",
		"stream=width,height:stream_side_data=rotation:format=duration", "-of", "default=noprint_wrappers=1", path).Output()
	if err != nil {
		return
	}
	for _, l := range strings.Split(string(out), "\n") {
		k, v, _ := strings.Cut(strings.TrimSpace(l), "=")
		switch k {
		case "width":
			in.Width, _ = strconv.Atoi(v)
		case "height":
			in.Height, _ = strconv.Atoi(v)
		case "duration":
			in.Duration, _ = strconv.ParseFloat(v, 64)
		case "rotation":
			if v == "90" || v == "-90" || v == "270" || v == "-270" {
				in.Width, in.Height = in.Height, in.Width
			}
		}
	}
	at := "0"
	if in.Duration > 2 {
		at = "1"
	}
	thumb := id + "_thumb.jpg"
	if exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-protocol_whitelist", "file", "-ss", at, "-i", path, "-frames:v", "1", "-vf", "scale='min(640,iw)':-2", "-y", s.Path(thumb)).Run() == nil {
		in.Thumb = thumb
	} else {
		os.Remove(s.Path(thumb))
	}
}

func (s *Store) Delete(names ...string) {
	for _, n := range names {
		if len(n) > 2 {
			os.Remove(s.Path(n))
		}
	}
}

func orientation(path string) int {
	f, err := os.Open(path)
	if err != nil {
		return 1
	}
	defer f.Close()
	b := make([]byte, 128<<10)
	n, _ := io.ReadFull(f, b)
	b = b[:n]
	if len(b) < 4 || b[0] != 0xff || b[1] != 0xd8 {
		return 1
	}
	for i := 2; i+4 < len(b) && b[i] == 0xff; {
		size := int(b[i+2])<<8 | int(b[i+3])
		if b[i+1] == 0xe1 && size >= 8 && i+10 < len(b) && string(b[i+4:i+8]) == "Exif" {
			return exif(b[i+10 : min(len(b), i+2+size)])
		}
		i += 2 + size
	}
	return 1
}

func exif(t []byte) int {
	if len(t) < 8 {
		return 1
	}
	le := t[0] == 'I'
	u16 := func(o int) int {
		if o < 0 || o+2 > len(t) {
			return 0
		}
		if le {
			return int(t[o]) | int(t[o+1])<<8
		}
		return int(t[o])<<8 | int(t[o+1])
	}
	off := u16(4) | u16(6)<<16
	if !le {
		off = u16(4)<<16 | u16(6)
	}
	for i := range min(u16(off), 200) {
		if e := off + 2 + i*12; u16(e) == 0x0112 {
			if v := u16(e + 8); v >= 1 && v <= 8 {
				return v
			}
		}
	}
	return 1
}

func orient(img image.Image, o int) image.Image {
	if o <= 1 {
		return img
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	dw, dh := w, h
	if o >= 5 {
		dw, dh = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := range h {
		for x := range w {
			var nx, ny int
			switch o {
			case 2:
				nx, ny = w-1-x, y
			case 3:
				nx, ny = w-1-x, h-1-y
			case 4:
				nx, ny = x, h-1-y
			case 5:
				nx, ny = y, x
			case 6:
				nx, ny = h-1-y, x
			case 7:
				nx, ny = h-1-y, w-1-x
			case 8:
				nx, ny = y, w-1-x
			}
			dst.Set(nx, ny, img.At(b.Min.X+x, b.Min.Y+y))
		}
	}
	return dst
}

func Human(n int64) string {
	f, units := float64(n), []string{"B", "KB", "MB", "GB", "TB"}
	i := 0
	for f >= 1024 && i < len(units)-1 {
		f, i = f/1024, i+1
	}
	if i < 2 {
		return fmt.Sprintf("%.0f %s", f, units[i])
	}
	return strings.Replace(fmt.Sprintf("%.1f %s", f, units[i]), ".0 ", " ", 1)
}
