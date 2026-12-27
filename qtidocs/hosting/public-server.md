---
title: Running it for other people
description: Open sign-ups, plans and Stripe billing.
order: 2
---

# Running it for other people

## Before you open sign-ups

- **Set up email**, so that new accounts have to confirm their address before they can connect channels or publish.
- **Get your developer apps reviewed.** See [Developer apps](/platforms/developer-apps).
- **Add your terms and privacy policy** with `terms_url` and `privacy_url`.
- **Keep `allow_private_networks` off.**

```yaml
url: https://social.example.com
trust_proxy: true
smtp:
  host: smtp.example.com
  port: 587
  user: "..."
  password: "..."
  from: "Roost <hello@example.com>"
```

Set `registration: invite` to let in only people who were invited to an organisation.

## Plans

Billing is off by default, and then nothing is limited. When it's on, each organisation is on Free or Pro:

| | Free | Pro |
| --- | --- | --- |
| Scheduled posts | Unlimited | Unlimited |
| Channels | 30 | Unlimited |
| Members | 10 | Unlimited |
| Media storage | 10 GB | 250 GB |
| Webhooks | 20 | Unlimited |
| RSS feeds | 20 | Unlimited |
| Posts to X a month | 10 | 100 |

Change the limits under `plans` in `config.yml`, where `-1` means unlimited. X has its own limit because X bills you for each post. Organisations that use [their own X app](/platforms/x-app) pay X themselves and have no limit.

An administrator can give an organisation Pro for free under **Administration**.

## Stripe

1. In Stripe, create a product with a **recurring** monthly price and, if you like, a yearly one. For Managed Payments, give it a tax code marked as eligible, such as "Software as a service (SaaS) - business use".
2. Activate the [customer portal](https://dashboard.stripe.com/settings/billing/portal), where people change cards and cancel.
3. Add a webhook to `https://social.example.com/stripe/webhook` with these events:
   - `checkout.session.completed`
   - `checkout.session.expired`
   - `checkout.session.async_payment_succeeded`
   - `checkout.session.async_payment_failed`
   - `customer.subscription.created`
   - `customer.subscription.updated`
   - `customer.subscription.deleted`
   - `customer.subscription.paused`
   - `customer.subscription.resumed`
4. Add the keys and turn billing on:

```yaml
billing:
  enabled: true
  stripe_secret_key: sk_live_...
  stripe_webhook_secret: whsec_...
  stripe_price_monthly: price_...
  stripe_price_yearly: price_...
  managed_payments: false
  label_monthly: $5
  label_yearly: $50
```

The labels are only the text shown to people. Stripe charges whatever the price is set to there.

| Setting | Variable |
| --- | --- |
| `billing.enabled` | `ROOST_BILLING` |
| `billing.stripe_secret_key` | `ROOST_STRIPE_SECRET_KEY` |
| `billing.stripe_webhook_secret` | `ROOST_STRIPE_WEBHOOK_SECRET` |
| `billing.stripe_price_monthly` | `ROOST_STRIPE_PRICE_MONTHLY` |
| `billing.stripe_price_yearly` | `ROOST_STRIPE_PRICE_YEARLY` |
| `billing.managed_payments` | `ROOST_STRIPE_MANAGED_PAYMENTS` |

If a payment fails, the organisation keeps Pro while Stripe tries the card again.

### Managed Payments

With `managed_payments: true`, [Stripe sells the plan for you](https://docs.stripe.com/payments/managed-payments) as the merchant of record, and handles sales tax, VAT and disputes. Activate it in Stripe first. Your business has to be in a supported country.

### Testing on your own computer

Use a Stripe sandbox. Its webhooks can't reach `localhost`, so forward them with the Stripe CLI, and use the signing secret it prints:

```sh
stripe listen --forward-to localhost:8090/stripe/webhook
```

A customer coming back from the payment page is also checked with Stripe directly, so Pro turns on even if the webhook is late.
