---
title: Writing and scheduling
description: The composer, calendar, queue, threads and repeating posts.
order: 1
---

# Writing and scheduling

## Text for each channel

Every channel uses the main text unless you change it. Open a channel under **Adjust per channel** to give it its own text, or to set options such as a subreddit, a Pinterest board or who can reply.

## Threads

A line containing only `---` splits the text into a thread:

```
We're open late this Friday.
---
The kitchen closes at nine.
```

This makes replies on X, Bluesky, Mastodon and Threads. Other platforms get the parts as one post with a blank line between them.

## Images and video

Upload, drag or paste files into the composer, or pick them from **Media**. JPEG, PNG, GIF, WebP, MP4, MOV and WebM are accepted. Drag attachments to reorder them, and add alt text to describe them.

Roost converts and shrinks images where a platform needs it. Videos are sent as they are.

## When it goes out

| Choice | What happens |
| --- | --- |
| **Add to queue** | It takes the next free time from your weekly posting times |
| **Pick a time** | It goes out then, in the organisation's timezone |
| **Publish now** | It goes out within a few seconds |
| **Save draft** | Nothing is sent |

Set the weekly posting times under **Queue**. New organisations start with weekdays at 09:00, 12:30 and 17:00.

## Repeating posts

A post can repeat every day, weekday, week or month. The next one is scheduled when the current one goes out, so it can be edited or deleted like any other. It keeps the same local time when the clocks change, and a monthly post on the 31st uses the last day of shorter months.

## The calendar

Drag a scheduled post to another day to move it. In the week view you can also change the hour.

## When a post fails

The post's page shows the reason for each channel. **Retry failed channels** sends only to the ones that failed.

Roost retries by itself only when a platform says it's busy or rate limited. After any other error, such as a timeout, the post may already be live, and trying again could publish it twice.

**Note:** if a channel says to check it before retrying, look at the platform first.
