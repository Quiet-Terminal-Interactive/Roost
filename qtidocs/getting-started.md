---
title: Getting started
description: Install Roost and publish a first post.
order: 1
---

# Getting started

## Install

With Docker, from a copy of the repository:

```sh
docker compose up -d
```

Or with Go 1.27 or newer:

```sh
make build
./roost serve
```

Installing `ffmpeg` is optional. It adds thumbnails and dimensions for videos, and the Docker image already includes it.

## Create your account

Open `http://localhost:8090` and sign up. The first account on a new server becomes its administrator.

Next, create an organisation. It holds one brand or client: its channels, posts, media and people. Pick the timezone you plan in, because the calendar uses it for everyone in the organisation.

## Connect a channel

Go to **Channels** and pick a platform. These work straight away:

- Bluesky, Mastodon and Lemmy
- Telegram, Discord and Slack
- DEV and WordPress

The others need a [developer app](/platforms/developer-apps) first, which the server's administrator sets up once.

## Publish something

1. Press **Create**, or the <kbd>C</kbd> key.
2. Pick your channels and write the post. The previews show anything a platform won't accept.
3. Choose **Add to queue**, **Pick a time** or **Publish now**.

The post's page links to it on each platform once it's out.

## Next

- [Put Roost on a domain](/hosting) so that Instagram and others can reach it
- [Writing and scheduling](/guides/posting)
