---
title: Webhooks
description: Announce new posts in Discord, Slack or your own app.
order: 3
---

# Webhooks

After a post goes out, Roost can announce it somewhere else, with links to it on every channel. Admins add webhooks under **Webhooks**.

Paste the URL and Roost works out the format. Discord and Slack get a message, and anything else gets [signed JSON](/api/webhooks). Use **Send test** to check it.

## Events

| Event            | When                         |
| ---------------- | ---------------------------- |
| `post.published` | It went out on every channel |
| `post.partial`   | It went out on some channels |
| `post.failed`    | It failed on every channel   |
| `post.scheduled` | It was scheduled or queued   |

A webhook can also be limited to posts that include one channel.

## Changing the message

Discord and Slack messages use a template. The default is the text followed by the links.

| Variable   | Becomes                      |
| ---------- | ---------------------------- |
| `{text}`   | The main text                |
| `{links}`  | A link for each channel      |
| `{url}`    | The first link               |
| `{author}` | Who wrote it                 |
| `{time}`   | When it was scheduled for    |
| `{status}` | The post's status            |
| `{errors}` | What went wrong, if anything |

When a post fails on any channel, the errors are added to the end even if the template leaves them out.

To ping a Discord role, put `<@&ROLE_ID>` in the template. Mentions in the post's own text don't ping anyone.

## Retries

If the other side doesn't answer with a 2xx status, Roost tries five more times over about three hours. The latest deliveries are listed under each webhook. Tests are sent once.

## Webhook or channel?

Discord and Slack are also available as [channels](/platforms). Use a channel to post there as part of your schedule. Use a webhook to announce posts that went out somewhere else.
