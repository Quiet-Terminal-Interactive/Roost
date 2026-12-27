---
title: Developer apps
description: Register an app for each platform that needs one.
order: 1
---

# Developer apps

Ten platforms only accept registered apps. The server's administrator makes one app for each, and then everyone on the server can connect.

1. Open **Administration** and find the platform under **Developer apps**.
2. Create the app on the platform's developer site, which is linked there.
3. Copy the callback URL from Roost into the app. It looks like `https://social.example.com/oauth/x/callback`.
4. Paste the app's client ID and secret into Roost.

On X, an organisation can also use [its own app](/platforms/x-app).

You can also set them in the [configuration](/hosting/configuration).

## What each platform asks for

Many platforms limit an app until they've reviewed it. Reviews take time, so start early if other people will use your server.

| Platform | Setup | Before other people can use it |
| --- | --- | --- |
| X | OAuth 2.0, type "Web App", read and write | Paid API access. X bills you for each post |
| Instagram | "API setup with Instagram login". Use the Instagram app ID, not the Facebook one | Meta app review |
| Facebook | A Business app with Facebook Login | Meta app review |
| Threads | The "Access the Threads API" use case. Use the Threads app ID | Meta app review |
| TikTok | Login Kit, and the Content Posting API with Direct Post | An audit. Until then, posts are private |
| YouTube | YouTube Data API v3, and an OAuth client of type "Web application" | Google's review. Until then, uploads stay private |
| LinkedIn | "Sign In with LinkedIn using OpenID Connect" and "Share on LinkedIn" | Nothing more for personal profiles |
| Pinterest | An app with the callback URL | Standard access. With trial access, only you see the Pins |
| Reddit | A "web app" | Reddit may ask you to request API access |
| Tumblr | An application, with the callback URL under OAuth2 redirect URLs | Nothing more |

Until Meta's review is done, only people with a role on your app can connect.

## LinkedIn company pages

Company pages also need LinkedIn's Community Management API. Once you have it, set the scopes for LinkedIn to:

```
openid profile w_member_social w_organization_social r_organization_admin
```

## TikTok photos

TikTok fetches photos from your server, so your domain has to be verified in the TikTok app. Videos are uploaded directly and don't need this.
