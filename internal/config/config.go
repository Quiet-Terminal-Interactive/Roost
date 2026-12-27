// Package config loads config.yml and applies ROOST_* environment overrides.
package config

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

//go:embed starter.yml
var Starter []byte

type Config struct {
	Name                 string         `yaml:"name"`
	URL                  string         `yaml:"url"`
	Listen               string         `yaml:"listen"`
	Data                 string         `yaml:"data"`
	SecretKey            string         `yaml:"secret_key"`
	Registration         string         `yaml:"registration"`
	TrustProxy           bool           `yaml:"trust_proxy"`
	AllowPrivateNetworks bool           `yaml:"allow_private_networks"`
	MaxUploadMB          int64          `yaml:"max_upload_mb"`
	MaxFreeOrgs          int            `yaml:"max_free_orgs"`
	Terms                string         `yaml:"terms_url"`
	Privacy              string         `yaml:"privacy_url"`
	Source               string         `yaml:"source_url"`
	Docs                 string         `yaml:"docs_url"`
	SMTP                 SMTP           `yaml:"smtp"`
	Billing              Billing        `yaml:"billing"`
	Plans                Plans          `yaml:"plans"`
	Platforms            map[string]App `yaml:"platforms"`
}

type SMTP struct {
	Host     string `yaml:"host"`
	Port     int    `yaml:"port"`
	User     string `yaml:"user"`
	Password string `yaml:"password"`
	From     string `yaml:"from"`
}

type Billing struct {
	Enabled         bool   `yaml:"enabled"`
	SecretKey       string `yaml:"stripe_secret_key"`
	WebhookSecret   string `yaml:"stripe_webhook_secret"`
	PriceMonthly    string `yaml:"stripe_price_monthly"`
	PriceYearly     string `yaml:"stripe_price_yearly"`
	ManagedPayments bool   `yaml:"managed_payments"`
	LabelMonthly    string `yaml:"label_monthly"`
	LabelYearly     string `yaml:"label_yearly"`
}

type Plan struct {
	Channels  int64 `yaml:"channels"`
	Members   int64 `yaml:"members"`
	StorageMB int64 `yaml:"storage_mb"`
	Webhooks  int64 `yaml:"webhooks"`
	Feeds     int64 `yaml:"feeds"`
	X         int64 `yaml:"x_posts_per_month"`
}

type Plans struct {
	Free Plan `yaml:"free"`
	Pro  Plan `yaml:"pro"`
}

var Unlimited = Plan{-1, -1, -1, -1, -1, -1}

type App struct {
	ClientID     string `yaml:"client_id" json:"client_id"`
	ClientSecret string `yaml:"client_secret" json:"client_secret"`
	Scopes       string `yaml:"scopes" json:"scopes"`
	Version      string `yaml:"version" json:"version"`
	Metrics      *bool  `yaml:"metrics" json:"metrics"`
}

func Load(path string) (*Config, error) {
	c := &Config{}
	if err := yaml.Unmarshal(Starter, c); err != nil {
		return nil, fmt.Errorf("starter config: %w", err)
	}
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if len(bytes.TrimSpace(b)) > 0 {
		d := yaml.NewDecoder(bytes.NewReader(b))
		d.KnownFields(true)
		if err := d.Decode(c); err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	if c.Platforms == nil {
		c.Platforms = map[string]App{}
	}
	if err := c.env(); err != nil {
		return nil, err
	}
	c.URL = strings.TrimRight(c.URL, "/")
	return c, c.validate()
}

func (c *Config) env() error {
	str := func(p *string, names ...string) {
		for _, n := range names {
			if v := os.Getenv(n); v != "" {
				*p = v
				return
			}
		}
	}
	str(&c.Name, "ROOST_NAME")
	str(&c.URL, "ROOST_URL")
	str(&c.Listen, "ROOST_LISTEN")
	str(&c.Data, "ROOST_DATA")
	str(&c.SecretKey, "ROOST_SECRET_KEY")
	str(&c.Registration, "ROOST_REGISTRATION")
	str(&c.SMTP.Host, "ROOST_SMTP_HOST")
	str(&c.SMTP.User, "ROOST_SMTP_USER")
	str(&c.SMTP.Password, "ROOST_SMTP_PASSWORD")
	str(&c.SMTP.From, "ROOST_SMTP_FROM")
	str(&c.Billing.SecretKey, "ROOST_STRIPE_SECRET_KEY")
	str(&c.Billing.WebhookSecret, "ROOST_STRIPE_WEBHOOK_SECRET")
	str(&c.Billing.PriceMonthly, "ROOST_STRIPE_PRICE_MONTHLY")
	str(&c.Billing.PriceYearly, "ROOST_STRIPE_PRICE_YEARLY")
	for name, p := range map[string]*bool{"ROOST_BILLING": &c.Billing.Enabled, "ROOST_STRIPE_MANAGED_PAYMENTS": &c.Billing.ManagedPayments, "ROOST_TRUST_PROXY": &c.TrustProxy, "ROOST_ALLOW_PRIVATE_NETWORKS": &c.AllowPrivateNetworks} {
		if v := os.Getenv(name); v != "" {
			b, err := strconv.ParseBool(v)
			if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			*p = b
		}
	}
	if v := os.Getenv("ROOST_SMTP_PORT"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("ROOST_SMTP_PORT: %w", err)
		}
		c.SMTP.Port = n
	}
	for _, p := range []string{"x", "facebook", "instagram", "threads", "linkedin", "tiktok", "youtube", "pinterest", "reddit", "tumblr"} {
		a := c.Platforms[p]
		up := "ROOST_" + strings.ToUpper(p)
		str(&a.ClientID, up+"_CLIENT_ID")
		str(&a.ClientSecret, up+"_CLIENT_SECRET")
		if a != (App{}) {
			c.Platforms[p] = a
		}
	}
	return nil
}

func (c *Config) validate() error {
	u, err := url.Parse(c.URL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("url: %q must be a full URL such as https://roost.example.com", c.URL)
	}
	switch c.Registration {
	case "open", "invite", "closed":
	default:
		return fmt.Errorf("registration: %q must be open, invite or closed", c.Registration)
	}
	if c.Billing.Enabled && (c.Billing.SecretKey == "" || c.Billing.WebhookSecret == "" || c.Billing.PriceMonthly == "") {
		return errors.New("billing is enabled but stripe_secret_key, stripe_webhook_secret or stripe_price_monthly is missing")
	}
	return nil
}

func (c *Config) Secure() bool { return strings.HasPrefix(c.URL, "https://") }

func (c *Config) PlanFor(plan string) Plan {
	switch {
	case !c.Billing.Enabled:
		return Unlimited
	case plan == "pro":
		return c.Plans.Pro
	}
	return c.Plans.Free
}
