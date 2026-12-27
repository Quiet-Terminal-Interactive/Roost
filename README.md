# Roost

A social media manager you can host yourself. Write a post once, adjust it for each network, put it on a calendar, and have webhooks fire when it's live.

Roost is one Go program with a SQLite database. It needs no Redis, Node or queue server.

**[Documentation](https://roost.qtidocs.dev)**

## Features

- **Posting:** a calendar, a queue with weekly times, repeating posts, threads, images and video
- **Brand:** change your name, bio, link, picture and banner once, for every channel
- **Webhooks:** tell Discord, Slack or your own app when a post goes out
- **Feeds:** turn a blog, podcast or YouTube feed into posts
- **Analytics:** likes, comments, shares and views from the platforms
- **Teams:** an organisation for each brand or client, with roles
- **REST API:** create and manage posts from your own code

## Platforms

| Works straight away                                                | Needs a [developer app](https://roost.qtidocs.dev/platforms/developer-apps)                 |
| ------------------------------------------------------------------ | ------------------------------------------------------------------------------------------- |
| Bluesky, Mastodon, Lemmy, Telegram, Discord, Slack, DEV, WordPress | X, Instagram, Facebook Pages, Threads, TikTok, YouTube, LinkedIn, Pinterest, Reddit, Tumblr |

Some platforms, including Instagram and Threads, fetch media from your server, so they need Roost to be on a public HTTPS address.

## Quick start

With Docker, from a copy of this repository:

```sh
docker compose up -d
```

Or with Go 1.27.3 or newer:

```sh
make build
./roost serve
```

Then open <http://localhost:8090> and sign up. The first account becomes the server's administrator.

Outside Docker, install `ffmpeg` if you want video thumbnails and dimensions. The Docker image includes it.

## Configuration

Roost works without any configuration. To change something, write a commented `config.yml` and edit it:

```sh
./roost init
```

Most settings also have a `ROOST_*` environment variable, which overrides the file. To run on a domain behind a reverse proxy, set:

```sh
ROOST_URL=https://social.example.com
ROOST_TRUST_PROXY=true
```

With Docker Compose, put these two in a `.env` file. Other variables have to be added to `docker-compose.yml`, or set in a `config.yml` in the data volume.

See [Hosting](https://roost.qtidocs.dev/hosting) for proxy examples and updates, and [Configuration](https://roost.qtidocs.dev/hosting/configuration) for every setting.

## Backups

Stop the server and copy the whole data folder: `./data`, or the `roost` volume with Docker. It includes `secret.key`, which decrypts the saved social logins. Without that key, every channel has to be reconnected.

## Development

```sh
make dev    # run the server, reading web/ from disk on every request
make test   # go vet, then the tests with the race detector
```

| Path                | Contents                                               |
| ------------------- | ------------------------------------------------------ |
| `cmd/roost`         | The command line and server startup                    |
| `internal/app`      | Publishing, feeds, webhooks, brand changes and billing |
| `internal/platform` | The code for each social platform                      |
| `internal/server`   | Web pages, sign-in and the REST API                    |
| `internal/store`    | The SQLite schema and queries                          |
| `internal/config`   | Settings and their defaults                            |
| `web`               | Templates, styles and scripts, built into the binary   |
| `qtidocs`           | The documentation site                                 |
