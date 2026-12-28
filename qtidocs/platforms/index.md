---
title: Platforms
description: What each platform supports and how to connect it.
order: 3
---

# Platforms

## Limits

Roost checks these before anything is sent.

| Platform      | Characters                     | Images | Videos | Needs an app |
| ------------- | ------------------------------ | ------ | ------ | ------------ |
| X             | 280                            | 4      | 1      | Yes          |
| Instagram     | 2,200                          | 10     | 10     | Yes          |
| Facebook Page | 63,206                         | 10     | 1      | Yes          |
| Threads       | 500                            | 20     | 20     | Yes          |
| TikTok        | 2,200                          | 35     | 1      | Yes          |
| YouTube       | 5,000                          |        | 1      | Yes          |
| LinkedIn      | 3,000                          | 20     | 1      | Yes          |
| Bluesky       | 300                            | 4      | 1      |              |
| Mastodon      | 500, or the server's own limit | 4      | 1      |              |
| Pinterest     | 800                            | 5      | 1      | Yes          |
| Reddit        | 40,000                         | 1      |        | Yes          |
| Tumblr        | 4,096                          | 10     | 1      | Yes          |
| Telegram      | 4,096                          | 10     | 10     |              |
| Discord       | 2,000                          | 10     | 10     |              |
| Slack         | 12,000                         | 10     |        |              |
| Lemmy         | 10,000                         | 1      |        |              |
| DEV           | 100,000                        | 10     |        |              |
| WordPress     | 200,000                        | 20     | 5      |              |

Instagram, TikTok and Pinterest need an image or video. YouTube needs a video. Instagram, Threads, Tumblr, Telegram, Discord and WordPress can mix images and video in one post.

## Connecting without an app

| Platform  | What you need                                                                       |
| --------- | ----------------------------------------------------------------------------------- |
| Bluesky   | Your handle and an app password, from Settings, Privacy and security, App passwords |
| Mastodon  | Your server's address. Compatible servers such as Pleroma and Akkoma work too       |
| Lemmy     | Your server, username and password. The password is used once and not stored        |
| Telegram  | A bot token from @BotFather, with the bot made an admin of your channel or group    |
| Discord   | A webhook URL, from the channel's settings under Integrations                       |
| Slack     | An incoming webhook URL from a Slack app                                            |
| DEV       | An API key from `dev.to/settings/extensions`                                        |
| WordPress | Your username and an application password, from your WordPress profile              |

## Things to know

- **Instagram** needs a creator or business account, and Roost must be on a [public HTTPS address](/hosting).
- **Facebook** lets apps post to Pages, not personal profiles.
- **TikTok** needs you to pick who can view each post. Comments, duets and stitches are off until you turn them on, and Roost follows the limits set on your TikTok account.
- **YouTube** uses the first line as the title. Vertical videos up to 3 minutes become Shorts.
- **DEV** posts are Markdown articles, and the first image becomes the cover.

The rest need a [developer app](/platforms/developer-apps).
