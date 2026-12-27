package store

type User struct {
	ID        int64  `db:"id"`
	Email     string `db:"email"`
	Name      string `db:"name"`
	Password  string `db:"password"`
	IsAdmin   bool   `db:"is_admin"`
	Suspended bool   `db:"suspended"`
	Verified  bool   `db:"verified"`
	CreatedAt int64  `db:"created_at"`
}

type Session struct {
	Hash      string `db:"hash"`
	UserID    int64  `db:"user_id"`
	CSRF      string `db:"csrf"`
	ExpiresAt int64  `db:"expires_at"`
}

type Link struct {
	Hash      string `db:"hash"`
	Kind      string `db:"kind"`
	UserID    int64  `db:"user_id"`
	ExpiresAt int64  `db:"expires_at"`
}

type Org struct {
	ID        int64  `db:"id"`
	Slug      string `db:"slug"`
	Name      string `db:"name"`
	Timezone  string `db:"timezone"`
	Plan      string `db:"plan"`
	Comped    bool   `db:"comped"`
	Customer  string `db:"stripe_customer"`
	Sub       string `db:"stripe_sub"`
	SubStatus string `db:"sub_status"`
	CreatedAt int64  `db:"created_at"`
}

type Member struct {
	OrgID     int64  `db:"org_id"`
	UserID    int64  `db:"user_id"`
	Role      string `db:"role"`
	CreatedAt int64  `db:"created_at"`
}

type Invite struct {
	ID        int64  `db:"id"`
	OrgID     int64  `db:"org_id"`
	Email     string `db:"email"`
	Role      string `db:"role"`
	Hash      string `db:"hash"`
	ExpiresAt int64  `db:"expires_at"`
	CreatedAt int64  `db:"created_at"`
}

type Account struct {
	ID        int64  `db:"id"`
	OrgID     int64  `db:"org_id"`
	Platform  string `db:"platform"`
	RemoteID  string `db:"remote_id"`
	Name      string `db:"name"`
	Handle    string `db:"handle"`
	Avatar    string `db:"avatar"`
	URL       string `db:"url"`
	Creds     string `db:"creds"`
	MaxChars  int    `db:"max_chars"`
	ExpiresAt int64  `db:"expires_at"`
	Enabled   bool   `db:"enabled"`
	Error     string `db:"error"`
	CreatedAt int64  `db:"created_at"`
}

type OAuthState struct {
	Hash      string `db:"hash"`
	OrgID     int64  `db:"org_id"`
	UserID    int64  `db:"user_id"`
	Platform  string `db:"platform"`
	Data      string `db:"data"`
	ExpiresAt int64  `db:"expires_at"`
}

type Media struct {
	ID        int64   `db:"id"`
	OrgID     int64   `db:"org_id"`
	UserID    int64   `db:"user_id"`
	Key       string  `db:"key"`
	Name      string  `db:"name"`
	Mime      string  `db:"mime"`
	Size      int64   `db:"size"`
	Width     int     `db:"width"`
	Height    int     `db:"height"`
	Duration  float64 `db:"duration"`
	Alt       string  `db:"alt"`
	Thumb     string  `db:"thumb"`
	JPEG      string  `db:"jpeg"`
	CreatedAt int64   `db:"created_at"`
}

type Post struct {
	ID          int64  `db:"id"`
	OrgID       int64  `db:"org_id"`
	UserID      int64  `db:"user_id"`
	Body        string `db:"body"`
	Status      string `db:"status"`
	ScheduledAt int64  `db:"scheduled_at"`
	PublishedAt int64  `db:"published_at"`
	Recur       string `db:"recur"`
	RecurDay    int    `db:"recur_day"`
	Source      string `db:"source"`
	CreatedAt   int64  `db:"created_at"`
	UpdatedAt   int64  `db:"updated_at"`
}

type Target struct {
	ID          int64  `db:"id"`
	PostID      int64  `db:"post_id"`
	AccountID   int64  `db:"account_id"`
	Body        string `db:"body"`
	Options     string `db:"options"`
	Status      string `db:"status"`
	RemoteID    string `db:"remote_id"`
	URL         string `db:"url"`
	Error       string `db:"error"`
	Attempts    int    `db:"attempts"`
	NextAt      int64  `db:"next_at"`
	PublishedAt int64  `db:"published_at"`
	Likes       int64  `db:"likes"`
	Comments    int64  `db:"comments"`
	Shares      int64  `db:"shares"`
	Views       int64  `db:"views"`
	MetricsAt   int64  `db:"metrics_at"`
}

type PostMedia struct {
	PostID  int64 `db:"post_id"`
	MediaID int64 `db:"media_id"`
	Pos     int   `db:"pos"`
}

type Slot struct {
	ID      int64 `db:"id"`
	OrgID   int64 `db:"org_id"`
	Weekday int   `db:"weekday"`
	Minute  int   `db:"minute"`
}

type Webhook struct {
	ID        int64  `db:"id"`
	OrgID     int64  `db:"org_id"`
	Name      string `db:"name"`
	Kind      string `db:"kind"`
	URL       string `db:"url"`
	Secret    string `db:"secret"`
	Events    string `db:"events"`
	AccountID int64  `db:"account_id"`
	Template  string `db:"template"`
	Enabled   bool   `db:"enabled"`
	CreatedAt int64  `db:"created_at"`
}

type Delivery struct {
	ID        int64  `db:"id"`
	WebhookID int64  `db:"webhook_id"`
	Event     string `db:"event"`
	Payload   string `db:"payload"`
	Status    string `db:"status"`
	Code      int    `db:"code"`
	Error     string `db:"error"`
	Attempts  int    `db:"attempts"`
	NextAt    int64  `db:"next_at"`
	CreatedAt int64  `db:"created_at"`
}

type Feed struct {
	ID        int64  `db:"id"`
	OrgID     int64  `db:"org_id"`
	UserID    int64  `db:"user_id"`
	URL       string `db:"url"`
	Title     string `db:"title"`
	Template  string `db:"template"`
	Mode      string `db:"mode"`
	Accounts  string `db:"accounts"`
	Enabled   bool   `db:"enabled"`
	CheckedAt int64  `db:"checked_at"`
	Error     string `db:"error"`
	CreatedAt int64  `db:"created_at"`
}

type APIToken struct {
	ID        int64  `db:"id"`
	OrgID     int64  `db:"org_id"`
	UserID    int64  `db:"user_id"`
	Name      string `db:"name"`
	Prefix    string `db:"prefix"`
	Hash      string `db:"hash"`
	LastUsed  int64  `db:"last_used"`
	CreatedAt int64  `db:"created_at"`
}

func (User) table() string       { return "users" }
func (Session) table() string    { return "sessions" }
func (Link) table() string       { return "links" }
func (Org) table() string        { return "orgs" }
func (Member) table() string     { return "members" }
func (Invite) table() string     { return "invites" }
func (Account) table() string    { return "accounts" }
func (OAuthState) table() string { return "oauth_states" }
func (Media) table() string      { return "media" }
func (Post) table() string       { return "posts" }
func (Target) table() string     { return "targets" }
func (PostMedia) table() string  { return "post_media" }
func (Slot) table() string       { return "slots" }
func (Webhook) table() string    { return "webhooks" }
func (Delivery) table() string   { return "deliveries" }
func (Feed) table() string       { return "feeds" }
func (APIToken) table() string   { return "api_tokens" }

type Brand struct {
	OrgID     int64  `db:"org_id"`
	Name      string `db:"name"`
	Bio       string `db:"bio"`
	Website   string `db:"website"`
	AvatarID  int64  `db:"avatar_id"`
	BannerID  int64  `db:"banner_id"`
	UpdatedAt int64  `db:"updated_at"`
}

type Profile struct {
	AccountID int64  `db:"account_id"`
	Name      string `db:"name"`
	Bio       string `db:"bio"`
	Status    string `db:"status"`
	Error     string `db:"error"`
	SyncedAt  int64  `db:"synced_at"`
}

func (Brand) table() string   { return "brands" }
func (Profile) table() string { return "profiles" }

type Checkout struct {
	ID        int64  `db:"id"`
	OrgID     int64  `db:"org_id"`
	UserID    int64  `db:"user_id"`
	Key       string `db:"key"`
	Request   string `db:"request"`
	Price     string `db:"price"`
	Params    string `db:"params"`
	Status    string `db:"status"`
	Session   string `db:"session_id"`
	URL       string `db:"url"`
	Sub       string `db:"sub_id"`
	EndsAt    int64  `db:"ends_at"`
	CreatedAt int64  `db:"created_at"`
}

func (Checkout) table() string { return "checkouts" }
