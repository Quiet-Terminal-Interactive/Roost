---
title: REST API
description: Create and manage posts from your own code.
order: 5
---

# REST API

Create a token under **Settings** in your organisation, and send it with every request. A token belongs to one organisation and can do what you can do there.

```sh
curl https://social.example.com/api/v1/channels \
  -H "Authorization: Bearer roost_..."
```

The limit is 300 requests a minute for each token.

## Endpoints

All paths start with `/api/v1`.

| Request              | What it does                                              |
| -------------------- | --------------------------------------------------------- |
| `GET /me`            | The token's organisation, timezone and role               |
| `GET /channels`      | Channels, with their limits and options under `rules`     |
| `GET /posts`         | Posts, newest first, 30 a page. Takes `status` and `page` |
| `POST /posts`        | Create a post                                             |
| `GET /posts/{id}`    | One post, with links and numbers                          |
| `PUT /posts/{id}`    | Replace a draft or scheduled post                         |
| `DELETE /posts/{id}` | Delete it from Roost, but not from the platforms          |
| `GET /media`         | The media library, 30 a page. Takes `page`                |
| `POST /media`        | Upload a file                                             |
| `DELETE /media/{id}` | Delete a file                                             |
| `GET /queue/next`    | The next free posting time                                |

## Create a post

```sh
curl https://social.example.com/api/v1/posts \
  -H "Authorization: Bearer roost_..." \
  -H "Content-Type: application/json" \
  -d '{
    "text": "Version 2 is out! https://example.com",
    "channels": [1, 2],
    "targets": [
      {
        "channel": 3,
        "text": "Different text here",
        "options": {"subreddit": "selfhosted", "title": "Version 2 is out"}
      }
    ],
    "media": [10],
    "action": "schedule",
    "at": "2027-01-15T09:00:00Z"
  }'
```

| Field      | Meaning                                                                                     |
| ---------- | ------------------------------------------------------------------------------------------- |
| `text`     | The main text. A line with only `---` starts [a new part of the thread](/guides/posting)    |
| `channels` | IDs of channels that use the main text                                                      |
| `targets`  | Channels with their own `text` or `options`                                                 |
| `media`    | IDs from the media library                                                                  |
| `action`   | `draft` (the default), `schedule`, `queue` or `now`                                         |
| `at`       | A time such as `2027-01-15T09:00:00Z`, or `2027-01-15T09:00` in the organisation's timezone |
| `repeat`   | `daily`, `weekdays`, `weekly` or `monthly`                                                  |

The answer is the saved post, in the shape shown under [Webhook payloads](/api/webhooks). Publishing happens in the background, so read the post again or use a webhook to find out how it went.

## Upload media

Send the file as a form, with optional alt text before it:

```sh
curl https://social.example.com/api/v1/media \
  -H "Authorization: Bearer roost_..." \
  -F alt="A bird on a wire" \
  -F file=@bird.jpg
```

Use the `id` from the answer in a post's `media`.

## Errors

Errors have a matching status code and a message:

```json
{"error": "Channel 999 was not found"}
```

| Status | Meaning                                                                 |
| ------ | ----------------------------------------------------------------------- |
| `400`  | Something in the request is wrong                                       |
| `401`  | The token is missing or not valid                                       |
| `402`  | The plan's limit is reached                                             |
| `403`  | Your role doesn't allow it                                              |
| `404`  | It doesn't exist in this organisation                                   |
| `409`  | It can't be done in the current state, such as editing a published post |
| `413`  | The file is too large                                                   |
| `429`  | Too many requests                                                       |
