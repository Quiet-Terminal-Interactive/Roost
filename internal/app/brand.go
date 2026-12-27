package app

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/kohanmathers/roost/internal/platform"
	"github.com/kohanmathers/roost/internal/store"
)

type BrandRow struct {
	Account store.Account
	Info    platform.Info
	Profile store.Profile
	Auto    []string
	Manual  []string
	Name    string
	Bio     string
	EditURL string
}

func (a *App) Brand(ctx context.Context, org int64) (store.Brand, error) {
	b, err := store.One[store.Brand](ctx, a.DB, "WHERE org_id = ?", org)
	if errors.Is(err, sql.ErrNoRows) {
		return store.Brand{OrgID: org}, nil
	}
	return b, err
}

func (a *App) SaveBrand(ctx context.Context, b store.Brand) error {
	_, err := a.DB.ExecContext(ctx, `INSERT INTO brands (org_id, name, bio, website, avatar_id, banner_id, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (org_id) DO UPDATE SET name = excluded.name, bio = excluded.bio, website = excluded.website, avatar_id = excluded.avatar_id, banner_id = excluded.banner_id, updated_at = excluded.updated_at`,
		b.OrgID, b.Name, b.Bio, b.Website, b.AvatarID, b.BannerID, store.Now())
	return err
}

func (a *App) BrandRows(ctx context.Context, b store.Brand) ([]BrandRow, error) {
	accs, err := store.All[store.Account](ctx, a.DB, "WHERE org_id = ? ORDER BY platform, name", b.OrgID)
	if err != nil {
		return nil, err
	}
	profs, err := store.All[store.Profile](ctx, a.DB, "WHERE account_id IN (SELECT id FROM accounts WHERE org_id = ?)", b.OrgID)
	if err != nil {
		return nil, err
	}
	var out []BrandRow
	for _, acc := range accs {
		p, ok := platform.Get(acc.Platform)
		if !ok {
			continue
		}
		r := BrandRow{Account: acc, Info: p.Info(), EditURL: p.Info().Profile.EditURL}
		for _, x := range profs {
			if x.AccountID == acc.ID {
				r.Profile = x
			}
		}
		pi := r.Info.Profile
		r.Name = platform.Clip(orText(r.Profile.Name, b.Name), pi.NameMax)
		if pi.BioMax > 0 {
			r.Bio = platform.Clip(orText(r.Profile.Bio, b.Bio), pi.BioMax)
		}
		have := map[string]bool{"name": r.Name != "", "bio": r.Bio != "", "website": b.Website != "", "avatar": b.AvatarID > 0, "banner": b.BannerID > 0 && pi.Banner[0] > 0}
		for _, part := range []string{"name", "bio", "website", "avatar", "banner"} {
			switch {
			case !have[part]:
			case pi.Can(part):
				r.Auto = append(r.Auto, part)
			case part != "website" || pi.EditURL != "" && pi.BioMax > 0:
				r.Manual = append(r.Manual, part)
			}
		}
		if r.EditURL == "" {
			switch acc.Platform {
			case "mastodon":
				if i := strings.LastIndex(acc.Handle, "@"); i > 0 {
					r.EditURL = "https://" + acc.Handle[i+1:] + "/settings/profile"
				}
			case "wordpress":
				r.EditURL = acc.URL + "/wp-admin/profile.php"
			default:
				r.EditURL = acc.URL
			}
		}
		out = append(out, r)
	}
	return out, nil
}

func (a *App) SyncBrand(ctx context.Context, b store.Brand, account int64, parts []string) error {
	rows, err := a.BrandRows(ctx, b)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(rows, func(r BrandRow) bool { return r.Account.ID == account })
	if i < 0 {
		return ErrNotFound
	}
	r := rows[i]
	pr, _ := platform.Get(r.Account.Platform)
	up, ok := pr.(platform.Profiler)
	want := func(p string) bool { return slices.Contains(parts, p) && slices.Contains(r.Auto, p) }
	if !ok || !slices.ContainsFunc(r.Auto, want) {
		return Fail("%s has nothing that can be updated automatically", r.Info.Name)
	}
	err = func() error {
		var p platform.Profile
		if want("name") {
			p.Name = r.Name
		}
		if want("bio") {
			p.Bio = r.Bio
		}
		if want("website") {
			p.Website = b.Website
		}
		var temp []string
		image := func(id int64, size [2]int) (*platform.Image, error) {
			data, err := a.BrandImage(ctx, b.OrgID, id, size)
			if err != nil {
				return nil, err
			}
			name, err := a.Media.Put(data)
			if err != nil {
				return nil, err
			}
			temp = append(temp, name)
			return &platform.Image{Data: data, URL: a.FileURL(name)}, nil
		}
		defer func() {
			if r.Account.Platform != "lemmy" {
				a.Media.Delete(temp...)
			}
		}()
		var err error
		if want("avatar") {
			if p.Avatar, err = image(b.AvatarID, r.Info.Profile.Avatar); err != nil {
				return err
			}
		}
		if want("banner") {
			if p.Banner, err = image(b.BannerID, r.Info.Profile.Banner); err != nil {
				return err
			}
		}
		c, err := a.Creds(ctx, account)
		if err != nil {
			return err
		}
		return up.UpdateProfile(ctx, a.Env, c, &p)
	}()
	status, msg := "ok", ""
	if err != nil {
		status, msg = "failed", err.Error()
	} else if slices.Contains(parts, "name") && slices.Contains(r.Auto, "name") {
		a.DB.ExecContext(ctx, "UPDATE accounts SET name = ? WHERE id = ?", r.Name, account)
	}
	if _, derr := a.DB.ExecContext(ctx, "INSERT INTO profiles (account_id, status, error, synced_at) VALUES (?, ?, ?, ?) ON CONFLICT (account_id) DO UPDATE SET status = excluded.status, error = excluded.error, synced_at = excluded.synced_at", account, status, msg, store.Now()); derr != nil {
		return derr
	}
	return err
}

func (a *App) BrandImage(ctx context.Context, org, id int64, size [2]int) ([]byte, error) {
	m, err := store.One[store.Media](ctx, a.DB, "WHERE id = ? AND org_id = ?", id, org)
	if err != nil {
		return nil, notFound(err)
	}
	return a.Media.Crop(m.Key, size[0], size[1])
}

func (a *App) SaveProfileOverride(ctx context.Context, account int64, name, bio string) error {
	_, err := a.DB.ExecContext(ctx, "INSERT INTO profiles (account_id, name, bio) VALUES (?, ?, ?) ON CONFLICT (account_id) DO UPDATE SET name = excluded.name, bio = excluded.bio", account, name, bio)
	return err
}

func (a *App) MarkBrandDone(ctx context.Context, account int64) error {
	_, err := a.DB.ExecContext(ctx, "INSERT INTO profiles (account_id, status, synced_at) VALUES (?, 'manual', ?) ON CONFLICT (account_id) DO UPDATE SET status = 'manual', error = '', synced_at = excluded.synced_at", account, time.Now().Unix())
	return err
}
