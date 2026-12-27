---
title: Configuration
description: Every setting in config.yml and its environment variable.
order: 1
---

# Configuration

Roost works without any configuration. To change something, create a commented `config.yml` and edit it:

```sh
./roost init
```

With Docker, put `config.yml` in the data volume. Environment variables override the file. To use a different file, pass `--config` or set `ROOST_CONFIG`.

## General

The variable for each of these is `ROOST_` and the name in capitals, such as `ROOST_TRUST_PROXY`.

| Setting | Default | Meaning |
| --- | --- | --- |
| `name` | `Roost` | The name shown in the interface and emails |
| `url` | `http://localhost:8090` | The public address |
| `listen` | `:8090` | The address and port to listen on |
| `data` | `./data` | Where everything is stored |
| `secret_key` | made for you | Encrypts saved logins |
| `registration` | `open` | `open`, `invite` or `closed` |
| `trust_proxy` | `false` | Read visitor addresses from `X-Forwarded-For` |
| `allow_private_networks` | `false` | Allow requests to private addresses |

These can only be set in the file:

| Setting | Default | Meaning |
| --- | --- | --- |
| `max_upload_mb` | `1024` | The largest upload |
| `max_free_orgs` | `10` | Free organisations each person can own, when billing is on |
| `terms_url` | | Your terms, linked at sign-up and in the footer |
| `privacy_url` | | Your privacy policy, linked in the same places |
| `source_url` | The Roost repository | The source code link |
| `docs_url` | This site | The documentation links. Empty hides them |

## Email

Without SMTP, invites and password resets are links you copy by hand, and email addresses aren't confirmed.

| Setting | Variable |
| --- | --- |
| `smtp.host` | `ROOST_SMTP_HOST` |
| `smtp.port` (default `587`) | `ROOST_SMTP_PORT` |
| `smtp.user` | `ROOST_SMTP_USER` |
| `smtp.password` | `ROOST_SMTP_PASSWORD` |
| `smtp.from` | `ROOST_SMTP_FROM` |

## Developer apps

You can enter these under **Administration** instead. Values set here can't be changed there.

```yaml
platforms:
  x: { client_id: "...", client_secret: "..." }
  linkedin: { client_id: "...", client_secret: "...", version: "202611" }
```

The variables are named after the platform, such as `ROOST_X_CLIENT_ID` and `ROOST_X_CLIENT_SECRET`. The names are `x`, `facebook`, `instagram`, `threads`, `linkedin`, `tiktok`, `youtube`, `pinterest`, `reddit` and `tumblr`.

## Billing

See [Running it for other people](/hosting/public-server).
