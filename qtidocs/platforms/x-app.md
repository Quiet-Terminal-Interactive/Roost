---
title: Your own X app
description: Post to X without a monthly limit by using your own developer app.
order: 2
---

# Your own X app

X charges the owner of the developer app for every post. On a server with plans, posts through the server's app count towards a monthly limit. The composer warns you when a post would go over it. With your own app, X bills you directly and Roost sets no limit.

An organisation's admins can set this up:

1. Go to **Channels**, pick **X** and open **Use your own X app**.
2. Create an app in the [X developer portal](https://developer.x.com/en/portal/dashboard), with OAuth 2.0, type "Web App", read and write.
3. Add the callback URL shown in Roost to the app.
4. Paste the OAuth 2.0 client ID and secret into Roost and press **Save app**.
5. Press **Continue to X** to connect. If the channel was already connected, this moves it to your app.

## Good to know

- Each part of a thread is a separate post on X.
- Analytics for X are off until you turn them on, because X also charges for reading.
- Channels connected before you added your app keep using the server's app until you reconnect them.
- If you change or remove the app, reconnect the channels that used it.
