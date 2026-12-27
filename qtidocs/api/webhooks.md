---
title: Webhook payloads
description: The JSON Roost sends, and how to check its signature.
order: 1
---

# Webhook payloads

This is what a JSON webhook receives. To set one up, see [Webhooks](/guides/webhooks).

```json
{
  "event": "post.published",
  "sent_at": "2027-01-15T09:00:04Z",
  "organisation": {"slug": "acme", "name": "Acme"},
  "post": {
    "id": 42,
    "status": "published",
    "text": "Version 2 is out!",
    "scheduled_at": "2027-01-15T09:00:00Z",
    "published_at": "2027-01-15T09:00:03Z",
    "author": "Sam",
    "channels": [
      {
        "id": 1,
        "platform": "bluesky",
        "name": "Acme",
        "handle": "@acme.example",
        "status": "published",
        "url": "https://bsky.app/profile/acme.example/post/abc",
        "likes": 0,
        "comments": 0,
        "shares": 0,
        "views": 0
      }
    ],
    "media": [
      {
        "id": 10,
        "url": "https://social.example.com/media/abc.jpg",
        "type": "image/jpeg",
        "name": "bird.jpg",
        "alt": "A bird on a wire"
      }
    ]
  }
}
```

A channel that failed has `"status": "failed"` and an `error`. One with its own text has a `text` too.

## Headers

| Header | Contents |
| --- | --- |
| `X-Roost-Event` | The event, such as `post.published` |
| `X-Roost-Delivery` | An ID that stays the same when a delivery is retried |
| `X-Roost-Timestamp` | When it was sent, in Unix seconds |
| `X-Roost-Signature` | `sha256=` and the signature |

## Check the signature

The signature is an HMAC-SHA256 of the timestamp, a dot and the raw body. The key is the webhook's signing secret, shown on the **Webhooks** page.

```js
import crypto from "node:crypto";

function isFromRoost(headers, rawBody, secret) {
  const sent = Buffer.from(headers["x-roost-signature"] ?? "");
  const expected = Buffer.from(
    "sha256=" +
      crypto
        .createHmac("sha256", secret)
        .update(headers["x-roost-timestamp"] + "." + rawBody)
        .digest("hex"),
  );
  return sent.length === expected.length && crypto.timingSafeEqual(sent, expected);
}
```

Use the body exactly as it arrived, before parsing it. To stop old requests being replayed, also refuse timestamps more than a few minutes old.

## Answering

Answer with any 2xx status within 20 seconds. Anything else is retried, so use `X-Roost-Delivery` to ignore one you've already handled.
