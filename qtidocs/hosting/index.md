---
title: Hosting
description: Run Roost on a domain, back it up and update it.
order: 4
---

# Hosting

## Put it on a domain

Set the public address, and tell Roost it's behind a proxy:

```sh
ROOST_URL=https://social.example.com
ROOST_TRUST_PROXY=true
```

With Docker Compose, put these in a `.env` file next to `docker-compose.yml`. Then point a reverse proxy at port 8090. With Caddy:

```
social.example.com {
	reverse_proxy 127.0.0.1:8090
}
```

With nginx, also raise `client_max_body_size` so that videos can be uploaded.

**Note:** only turn on `ROOST_TRUST_PROXY` behind a proxy that sets `X-Forwarded-For`. Without one, visitors could fake their address and get around the login limits.

Instagram, Threads, TikTok and Pinterest fetch some or all media from your server, and so does Facebook for video. They need a public HTTPS address.

## Back it up

Back up the whole data folder. It holds:

- `roost.db`, the database
- `media/`, the uploaded files
- `secret.key`, which decrypts the saved social logins. Without it, every channel has to be reconnected

Stop the server first, or use SQLite's own backup command, so the copy of the database is complete.

With Docker the folder is the `roost` volume. Otherwise it's `./data`.

## Update

Back up, get the new version, then rebuild:

```sh
docker compose up -d --build
```

When it stops, Roost finishes posts that are being sent. The Compose file gives it a minute for that. Anything still unfinished is marked as failed rather than sent twice.

## Good to know

- Run only one copy of Roost for each data folder.
- `/healthz` answers `ok` when the server and database are up.
- Webhooks, feeds and server addresses on private networks are blocked. To use ones on your own network, set `allow_private_networks`. Leave it off if strangers can sign up.

## Next

- [Every setting](/hosting/configuration)
- [Running it for other people](/hosting/public-server)
