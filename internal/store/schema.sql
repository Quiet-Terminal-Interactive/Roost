CREATE TABLE
  IF NOT EXISTS users (
    id INTEGER PRIMARY KEY,
    email TEXT NOT NULL UNIQUE COLLATE NOCASE,
    name TEXT NOT NULL,
    password TEXT NOT NULL,
    is_admin INTEGER NOT NULL DEFAULT 0,
    suspended INTEGER NOT NULL DEFAULT 0,
    verified INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL
  );

CREATE TABLE
  IF NOT EXISTS sessions (
    hash TEXT PRIMARY KEY,
    user_id INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    csrf TEXT NOT NULL,
    expires_at INTEGER NOT NULL
  );

CREATE TABLE
  IF NOT EXISTS links (
    hash TEXT PRIMARY KEY,
    kind TEXT NOT NULL,
    user_id INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    expires_at INTEGER NOT NULL
  );

CREATE TABLE
  IF NOT EXISTS orgs (
    id INTEGER PRIMARY KEY,
    slug TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL,
    timezone TEXT NOT NULL DEFAULT 'UTC',
    plan TEXT NOT NULL DEFAULT 'free',
    comped INTEGER NOT NULL DEFAULT 0,
    stripe_customer TEXT NOT NULL DEFAULT '',
    stripe_sub TEXT NOT NULL DEFAULT '',
    sub_status TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL
  );

CREATE TABLE
  IF NOT EXISTS members (
    org_id INTEGER NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
    user_id INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    role TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (org_id, user_id)
  );

CREATE INDEX IF NOT EXISTS members_user ON members (user_id);

CREATE TABLE
  IF NOT EXISTS invites (
    id INTEGER PRIMARY KEY,
    org_id INTEGER NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
    email TEXT NOT NULL,
    role TEXT NOT NULL,
    hash TEXT NOT NULL UNIQUE,
    expires_at INTEGER NOT NULL,
    created_at INTEGER NOT NULL
  );

CREATE TABLE
  IF NOT EXISTS accounts (
    id INTEGER PRIMARY KEY,
    org_id INTEGER NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
    platform TEXT NOT NULL,
    remote_id TEXT NOT NULL,
    name TEXT NOT NULL,
    handle TEXT NOT NULL DEFAULT '',
    avatar TEXT NOT NULL DEFAULT '',
    url TEXT NOT NULL DEFAULT '',
    creds TEXT NOT NULL,
    max_chars INTEGER NOT NULL DEFAULT 0,
    expires_at INTEGER NOT NULL DEFAULT 0,
    enabled INTEGER NOT NULL DEFAULT 1,
    error TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    UNIQUE (org_id, platform, remote_id)
  );

CREATE TABLE
  IF NOT EXISTS oauth_states (
    hash TEXT PRIMARY KEY,
    org_id INTEGER NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
    user_id INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    platform TEXT NOT NULL,
    data TEXT NOT NULL,
    expires_at INTEGER NOT NULL
  );

CREATE TABLE
  IF NOT EXISTS media (
    id INTEGER PRIMARY KEY,
    org_id INTEGER NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
    user_id INTEGER NOT NULL DEFAULT 0,
    key TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL,
    mime TEXT NOT NULL,
    size INTEGER NOT NULL,
    width INTEGER NOT NULL DEFAULT 0,
    height INTEGER NOT NULL DEFAULT 0,
    duration REAL NOT NULL DEFAULT 0,
    alt TEXT NOT NULL DEFAULT '',
    thumb TEXT NOT NULL DEFAULT '',
    jpeg TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL
  );

CREATE INDEX IF NOT EXISTS media_org ON media (org_id, id);

CREATE TABLE
  IF NOT EXISTS posts (
    id INTEGER PRIMARY KEY,
    org_id INTEGER NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
    user_id INTEGER NOT NULL DEFAULT 0,
    body TEXT NOT NULL,
    status TEXT NOT NULL,
    scheduled_at INTEGER NOT NULL DEFAULT 0,
    published_at INTEGER NOT NULL DEFAULT 0,
    recur TEXT NOT NULL DEFAULT '',
    recur_day INTEGER NOT NULL DEFAULT 0,
    source TEXT NOT NULL DEFAULT 'web',
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
  );

CREATE INDEX IF NOT EXISTS posts_org ON posts (org_id, status, scheduled_at);

CREATE INDEX IF NOT EXISTS posts_due ON posts (status, scheduled_at);

CREATE TABLE
  IF NOT EXISTS targets (
    id INTEGER PRIMARY KEY,
    post_id INTEGER NOT NULL REFERENCES posts (id) ON DELETE CASCADE,
    account_id INTEGER NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    body TEXT NOT NULL DEFAULT '',
    options TEXT NOT NULL DEFAULT '{}',
    status TEXT NOT NULL DEFAULT 'pending',
    remote_id TEXT NOT NULL DEFAULT '',
    url TEXT NOT NULL DEFAULT '',
    error TEXT NOT NULL DEFAULT '',
    attempts INTEGER NOT NULL DEFAULT 0,
    next_at INTEGER NOT NULL DEFAULT 0,
    published_at INTEGER NOT NULL DEFAULT 0,
    likes INTEGER NOT NULL DEFAULT 0,
    comments INTEGER NOT NULL DEFAULT 0,
    shares INTEGER NOT NULL DEFAULT 0,
    views INTEGER NOT NULL DEFAULT 0,
    metrics_at INTEGER NOT NULL DEFAULT 0,
    UNIQUE (post_id, account_id)
  );

CREATE INDEX IF NOT EXISTS targets_status ON targets (status, next_at);

CREATE INDEX IF NOT EXISTS targets_account ON targets (account_id);

CREATE TABLE
  IF NOT EXISTS post_media (
    post_id INTEGER NOT NULL REFERENCES posts (id) ON DELETE CASCADE,
    media_id INTEGER NOT NULL REFERENCES media (id) ON DELETE CASCADE,
    pos INTEGER NOT NULL,
    PRIMARY KEY (post_id, media_id)
  );

CREATE INDEX IF NOT EXISTS post_media_media ON post_media (media_id);

CREATE TABLE
  IF NOT EXISTS slots (
    id INTEGER PRIMARY KEY,
    org_id INTEGER NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
    weekday INTEGER NOT NULL,
    minute INTEGER NOT NULL,
    UNIQUE (org_id, weekday, minute)
  );

CREATE TABLE
  IF NOT EXISTS webhooks (
    id INTEGER PRIMARY KEY,
    org_id INTEGER NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    kind TEXT NOT NULL,
    url TEXT NOT NULL,
    secret TEXT NOT NULL,
    events TEXT NOT NULL,
    account_id INTEGER NOT NULL DEFAULT 0,
    template TEXT NOT NULL DEFAULT '',
    enabled INTEGER NOT NULL DEFAULT 1,
    created_at INTEGER NOT NULL
  );

CREATE TABLE
  IF NOT EXISTS deliveries (
    id INTEGER PRIMARY KEY,
    webhook_id INTEGER NOT NULL REFERENCES webhooks (id) ON DELETE CASCADE,
    event TEXT NOT NULL,
    payload TEXT NOT NULL,
    status TEXT NOT NULL,
    code INTEGER NOT NULL DEFAULT 0,
    error TEXT NOT NULL DEFAULT '',
    attempts INTEGER NOT NULL DEFAULT 0,
    next_at INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL
  );

CREATE INDEX IF NOT EXISTS deliveries_due ON deliveries (status, next_at);

CREATE INDEX IF NOT EXISTS deliveries_hook ON deliveries (webhook_id, id);

CREATE TABLE
  IF NOT EXISTS feeds (
    id INTEGER PRIMARY KEY,
    org_id INTEGER NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
    user_id INTEGER NOT NULL DEFAULT 0,
    url TEXT NOT NULL,
    title TEXT NOT NULL,
    template TEXT NOT NULL,
    mode TEXT NOT NULL,
    accounts TEXT NOT NULL,
    enabled INTEGER NOT NULL DEFAULT 1,
    checked_at INTEGER NOT NULL DEFAULT 0,
    error TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL
  );

CREATE TABLE
  IF NOT EXISTS feed_items (
    feed_id INTEGER NOT NULL REFERENCES feeds (id) ON DELETE CASCADE,
    guid TEXT NOT NULL,
    seen_at INTEGER NOT NULL,
    PRIMARY KEY (feed_id, guid)
  );

CREATE TABLE
  IF NOT EXISTS api_tokens (
    id INTEGER PRIMARY KEY,
    org_id INTEGER NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
    user_id INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    prefix TEXT NOT NULL,
    hash TEXT NOT NULL UNIQUE,
    last_used INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL
  );

CREATE TABLE
  IF NOT EXISTS metrics_daily (
    target_id INTEGER NOT NULL REFERENCES targets (id) ON DELETE CASCADE,
    day TEXT NOT NULL,
    likes INTEGER NOT NULL,
    comments INTEGER NOT NULL,
    shares INTEGER NOT NULL,
    views INTEGER NOT NULL,
    PRIMARY KEY (target_id, day)
  );

CREATE TABLE
  IF NOT EXISTS usage (
    org_id INTEGER NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
    month TEXT NOT NULL,
    kind TEXT NOT NULL,
    n INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (org_id, month, kind)
  );

CREATE TABLE
  IF NOT EXISTS settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);

CREATE TABLE
  IF NOT EXISTS brands (
    org_id INTEGER PRIMARY KEY REFERENCES orgs (id) ON DELETE CASCADE,
    name TEXT NOT NULL DEFAULT '',
    bio TEXT NOT NULL DEFAULT '',
    website TEXT NOT NULL DEFAULT '',
    avatar_id INTEGER NOT NULL DEFAULT 0,
    banner_id INTEGER NOT NULL DEFAULT 0,
    updated_at INTEGER NOT NULL DEFAULT 0
  );

CREATE TABLE
  IF NOT EXISTS profiles (
    account_id INTEGER PRIMARY KEY REFERENCES accounts (id) ON DELETE CASCADE,
    name TEXT NOT NULL DEFAULT '',
    bio TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT '',
    error TEXT NOT NULL DEFAULT '',
    synced_at INTEGER NOT NULL DEFAULT 0
  );

CREATE TABLE
  IF NOT EXISTS checkouts (
    id INTEGER PRIMARY KEY,
    org_id INTEGER NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
    user_id INTEGER NOT NULL,
    key TEXT NOT NULL UNIQUE,
    request TEXT NOT NULL,
    price TEXT NOT NULL,
    params TEXT NOT NULL,
    status TEXT NOT NULL,
    session_id TEXT NOT NULL DEFAULT '',
    url TEXT NOT NULL DEFAULT '',
    sub_id TEXT NOT NULL DEFAULT '',
    ends_at INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL,
    UNIQUE (org_id, request)
  );

CREATE UNIQUE INDEX IF NOT EXISTS checkouts_one_open ON checkouts (org_id)
WHERE
  status IN ('creating', 'open');

CREATE TABLE
  IF NOT EXISTS stripe_events (id TEXT PRIMARY KEY, created_at INTEGER NOT NULL);

CREATE TABLE
  IF NOT EXISTS org_apps (
    org_id INTEGER NOT NULL REFERENCES orgs (id) ON DELETE CASCADE,
    platform TEXT NOT NULL,
    data TEXT NOT NULL,
    PRIMARY KEY (org_id, platform)
  );