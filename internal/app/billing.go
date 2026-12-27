package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/stripe/stripe-go/v86"
	"github.com/stripe/stripe-go/v86/webhook"

	"github.com/kohanmathers/roost/internal/secret"
	"github.com/kohanmathers/roost/internal/store"
)

var errStripe = &Error{"Stripe couldn't be reached or refused the request. Try again in a moment.", 502}

func (a *App) stripe() *stripe.Client {
	return stripe.NewClient(a.Cfg.Billing.SecretKey, stripe.WithBackends(stripe.NewBackendsWithConfig(&stripe.BackendConfig{
		HTTPClient: a.HTTP, MaxNetworkRetries: stripe.Int64(1), LeveledLogger: &stripe.LeveledLogger{Level: stripe.LevelNull},
	})))
}

func (a *App) lockBilling(ctx context.Context) (func(), error) {
	select {
	case a.billing <- struct{}{}:
		return func() { <-a.billing }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func ended(status string) bool { return status == "canceled" || status == "incomplete_expired" }

func SubLive(status string) bool { return status != "" && !ended(status) }

func paying(status string) bool {
	return status == "active" || status == "trialing" || status == "past_due"
}

func (a *App) Checkout(ctx context.Context, o *store.Org, u *store.User, yearly bool, request string) (string, error) {
	if !a.Cfg.Billing.Enabled {
		return "", Fail("Billing is turned off on this server")
	}
	if request == "" || len(request) > 100 {
		return "", Fail("Reload the page and try again")
	}
	price := a.Cfg.Billing.PriceMonthly
	if yearly {
		if price = a.Cfg.Billing.PriceYearly; price == "" {
			return "", Fail("There is no yearly price on this server")
		}
	}
	unlock, err := a.lockBilling(ctx)
	if err != nil {
		return "", err
	}
	defer unlock()

	co, err := store.One[store.Checkout](ctx, a.DB, "WHERE org_id = ? AND request = ?", o.ID, request)
	if err == nil {
		if co.Price != price {
			return "", &Error{"Reload the page and try again", 409}
		}
		return a.resume(ctx, o, &co)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	now, err := store.One[store.Org](ctx, a.DB, "WHERE id = ?", o.ID)
	if err != nil {
		return "", err
	}
	if now.Plan == "pro" {
		return "", Fail("This organisation is already on Pro")
	}
	if SubLive(now.SubStatus) {
		return "", &Error{"This organisation already has a subscription. Use Manage subscription instead.", 409}
	}
	if err := a.closeCheckouts(ctx, o.ID); err != nil {
		return "", err
	}
	if now, err = store.One[store.Org](ctx, a.DB, "WHERE id = ?", o.ID); err != nil {
		return "", err
	}
	if SubLive(now.SubStatus) {
		return a.billingURL(o), nil
	}

	key, id := "roost-checkout-"+secret.Token(18), strconv.FormatInt(o.ID, 10)
	meta := map[string]string{"org": id, "checkout": key}
	p := &stripe.CheckoutSessionCreateParams{
		Mode:              stripe.String("subscription"),
		LineItems:         []*stripe.CheckoutSessionCreateLineItemParams{{Price: &price, Quantity: stripe.Int64(1)}},
		ClientReferenceID: &id, Metadata: meta,
		SubscriptionData: &stripe.CheckoutSessionCreateSubscriptionDataParams{Metadata: meta},
		SuccessURL:       stripe.String(a.billingURL(o) + "?done=1"), CancelURL: stripe.String(a.billingURL(o)),
		AllowPromotionCodes: stripe.Bool(true), Expand: []*string{stripe.String("line_items")},
	}
	if a.Cfg.Billing.ManagedPayments {
		p.ManagedPayments = &stripe.CheckoutSessionCreateManagedPaymentsParams{Enabled: stripe.Bool(true)}
	}
	if now.Customer != "" {
		p.Customer = &now.Customer
	} else {
		p.CustomerEmail = &u.Email
	}
	b, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	co = store.Checkout{OrgID: o.ID, UserID: u.ID, Key: key, Request: request, Price: price, Params: string(b), Status: "creating", CreatedAt: store.Now()}
	if err := store.Insert(ctx, a.DB, &co); err != nil {
		return "", err
	}
	return a.resume(ctx, o, &co)
}

func (a *App) billingURL(o *store.Org) string { return a.Cfg.URL + "/o/" + o.Slug + "/billing" }

func (a *App) resume(ctx context.Context, o *store.Org, co *store.Checkout) (string, error) {
	if err := a.refresh(ctx, co); err != nil {
		return "", err
	}
	switch co.Status {
	case "open":
		return co.URL, nil
	case "complete":
		return a.billingURL(o) + "?done=1", nil
	}
	return "", &Error{"That checkout has expired. Reload the page to start again.", 409}
}

func (a *App) refresh(ctx context.Context, co *store.Checkout) error {
	var s *stripe.CheckoutSession
	var err error
	if co.Session != "" {
		p := &stripe.CheckoutSessionRetrieveParams{}
		p.AddExpand("line_items")
		s, err = a.stripe().V1CheckoutSessions.Retrieve(ctx, co.Session, p)
	} else {
		if co.Status != "creating" || co.CreatedAt < store.Now()-23*3600 {
			if co.Status == "creating" {
				co.Status = "expired"
				_, err = a.DB.ExecContext(ctx, "UPDATE checkouts SET status = 'expired' WHERE id = ? AND status = 'creating'", co.ID)
			}
			return err
		}
		p := &stripe.CheckoutSessionCreateParams{}
		if err := json.Unmarshal([]byte(co.Params), p); err != nil {
			return err
		}
		p.SetIdempotencyKey(co.Key)
		if s, err = a.stripe().V1CheckoutSessions.Create(ctx, p); err != nil {
			err = a.createFailed(ctx, co, err)
		}
	}
	if err != nil {
		slog.Error("Stripe checkout failed", "checkout", co.ID, "err", err)
		return errStripe
	}
	if err := a.saveSession(ctx, "", s); err != nil {
		return err
	}
	*co, err = store.One[store.Checkout](ctx, a.DB, "WHERE id = ?", co.ID)
	return err
}

func (a *App) createFailed(ctx context.Context, co *store.Checkout, err error) error {
	var se *stripe.Error
	if !errors.As(err, &se) || se.HTTPStatusCode == 0 || se.HTTPStatusCode == 409 || se.HTTPStatusCode == 429 {
		return err
	}
	if _, e := a.DB.ExecContext(ctx, "UPDATE checkouts SET status = 'failed', request = key WHERE id = ? AND status = 'creating'", co.ID); e != nil {
		return e
	}
	if se.Code == stripe.ErrorCodeResourceMissing && se.Param == "customer" {
		if _, e := a.DB.ExecContext(ctx, "UPDATE orgs SET stripe_customer = '' WHERE id = ?", co.OrgID); e != nil {
			return e
		}
	}
	return err
}

func (a *App) closeCheckouts(ctx context.Context, org int64) error {
	list, err := store.All[store.Checkout](ctx, a.DB, "WHERE org_id = ? AND status IN ('creating', 'open')", org)
	if err != nil {
		return err
	}
	for i := range list {
		co := &list[i]
		if err := a.refresh(ctx, co); err != nil {
			return err
		}
		if co.Status != "open" {
			continue
		}
		if _, err := a.stripe().V1CheckoutSessions.Expire(ctx, co.Session, nil); err != nil {
			slog.Warn("Stripe checkout could not be closed", "checkout", co.ID, "err", err)
		}
		if err := a.refresh(ctx, co); err != nil {
			return err
		}
		if co.Status == "open" {
			return errStripe
		}
	}
	return nil
}

func (a *App) LatestCheckout(ctx context.Context, org int64, check bool) (*store.Checkout, error) {
	get := func() (*store.Checkout, error) {
		co, err := store.One[store.Checkout](ctx, a.DB, "WHERE org_id = ? AND status <> 'failed' ORDER BY id DESC", org)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return &co, err
	}
	if !check || !a.Cfg.Billing.Enabled {
		return get()
	}
	unlock, err := a.lockBilling(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	co, err := get()
	if err != nil || co == nil || co.Session == "" || co.Status == "expired" {
		return co, err
	}
	return co, a.refresh(ctx, co)
}

func (a *App) Portal(ctx context.Context, o *store.Org) (string, error) {
	if !a.Cfg.Billing.Enabled || o.Customer == "" {
		return "", Fail("There is no subscription to manage")
	}
	s, err := a.stripe().V1BillingPortalSessions.Create(ctx, &stripe.BillingPortalSessionCreateParams{Customer: &o.Customer, ReturnURL: stripe.String(a.billingURL(o))})
	if err != nil {
		slog.Error("Stripe portal failed", "org", o.ID, "err", err)
		return "", errStripe
	}
	return s.URL, nil
}

func (a *App) DeleteOrg(ctx context.Context, id int64) error {
	if a.Cfg.Billing.Enabled {
		unlock, err := a.lockBilling(ctx)
		if err != nil {
			return err
		}
		defer unlock()
		if err := a.stopBilling(ctx, id); err != nil {
			slog.Error("could not stop billing", "org", id, "err", err)
			return &Error{"The subscription could not be cancelled, so nothing was deleted. Try again in a moment.", 502}
		}
	}
	_, err := a.DB.ExecContext(ctx, "DELETE FROM orgs WHERE id = ?", id)
	return err
}

func (a *App) stopBilling(ctx context.Context, id int64) error {
	if err := a.closeCheckouts(ctx, id); err != nil {
		return err
	}
	o, err := store.One[store.Org](ctx, a.DB, "WHERE id = ?", id)
	if err != nil || !SubLive(o.SubStatus) {
		return err
	}
	_, cancelErr := a.stripe().V1Subscriptions.Cancel(ctx, o.Sub, nil)
	s, err := a.stripe().V1Subscriptions.Retrieve(ctx, o.Sub, nil)
	if err != nil {
		return errors.Join(cancelErr, err)
	}
	if !ended(string(s.Status)) {
		return errors.Join(cancelErr, fmt.Errorf("subscription is still %s", s.Status))
	}
	return a.saveSubscription(ctx, "", s)
}

func (a *App) StripeEvent(ctx context.Context, header string, body []byte) error {
	if !a.Cfg.Billing.Enabled {
		return ErrNotFound
	}
	ev, err := webhook.ConstructEventWithOptions(body, header, a.Cfg.Billing.WebhookSecret, webhook.ConstructEventOptions{IgnoreAPIVersionMismatch: true})
	if err != nil {
		return Fail("%v", err)
	}
	session := strings.HasPrefix(string(ev.Type), "checkout.session.")
	if !session && !strings.HasPrefix(string(ev.Type), "customer.subscription.") {
		return nil
	}
	var obj struct{ ID string }
	if ev.Data == nil || json.Unmarshal(ev.Data.Raw, &obj) != nil || obj.ID == "" || ev.ID == "" {
		return Fail("bad event")
	}
	unlock, err := a.lockBilling(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if n, err := store.Int(ctx, a.DB, "SELECT count(*) FROM stripe_events WHERE id = ?", ev.ID); err != nil || n > 0 {
		return err
	}
	if session {
		p := &stripe.CheckoutSessionRetrieveParams{}
		p.AddExpand("line_items")
		s, err := a.stripe().V1CheckoutSessions.Retrieve(ctx, obj.ID, p)
		if err != nil {
			return err
		}
		return a.saveSession(ctx, ev.ID, s)
	}
	s, err := a.stripe().V1Subscriptions.Retrieve(ctx, obj.ID, nil)
	if err != nil {
		return err
	}
	return a.saveSubscription(ctx, ev.ID, s)
}

func (a *App) ours(ctx context.Context, meta map[string]string, id string) (*store.Checkout, error) {
	if meta["checkout"] == "" {
		return nil, nil
	}
	co, err := store.One[store.Checkout](ctx, a.DB, "WHERE key = ?", meta["checkout"])
	if errors.Is(err, sql.ErrNoRows) {
		slog.Warn("Stripe object for an unknown checkout", "id", id)
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if meta["org"] != strconv.FormatInt(co.OrgID, 10) {
		return nil, fmt.Errorf("stripe %s names a different organisation", id)
	}
	return &co, nil
}

func (a *App) saveSession(ctx context.Context, event string, s *stripe.CheckoutSession) error {
	co, err := a.ours(ctx, s.Metadata, s.ID)
	if err != nil || co == nil {
		return err
	}
	if (co.Session != "" && co.Session != s.ID) || s.ClientReferenceID != strconv.FormatInt(co.OrgID, 10) || s.Mode != stripe.CheckoutSessionModeSubscription {
		return fmt.Errorf("stripe session %s does not match checkout %d", s.ID, co.ID)
	}
	if s.LineItems == nil || len(s.LineItems.Data) != 1 || s.LineItems.Data[0].Price == nil || s.LineItems.Data[0].Price.ID != co.Price || s.LineItems.Data[0].Quantity != 1 {
		return fmt.Errorf("stripe session %s has a different price from checkout %d", s.ID, co.ID)
	}
	var sub *stripe.Subscription
	if s.Status == stripe.CheckoutSessionStatusComplete {
		if s.Subscription == nil {
			return fmt.Errorf("stripe session %s has no subscription yet", s.ID)
		}
		if sub, err = a.stripe().V1Subscriptions.Retrieve(ctx, s.Subscription.ID, nil); err != nil {
			return err
		}
	}
	return a.DB.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE checkouts SET session_id = ?1, url = ?2, status = ?3
			WHERE id = ?4 AND status <> 'complete' AND (status <> 'expired' OR ?3 = 'complete')`, s.ID, s.URL, string(s.Status), co.ID); err != nil {
			return err
		}
		if sub != nil {
			if err := a.applySubscription(ctx, tx, co, sub); err != nil {
				return err
			}
		}
		return seen(ctx, tx, event)
	})
}

func (a *App) saveSubscription(ctx context.Context, event string, s *stripe.Subscription) error {
	co, err := a.ours(ctx, s.Metadata, s.ID)
	if err != nil || co == nil {
		return err
	}
	return a.DB.Tx(ctx, func(tx *sql.Tx) error {
		if err := a.applySubscription(ctx, tx, co, s); err != nil {
			return err
		}
		return seen(ctx, tx, event)
	})
}

func seen(ctx context.Context, tx *sql.Tx, event string) error {
	if event == "" {
		return nil
	}
	_, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO stripe_events (id, created_at) VALUES (?, ?)", event, store.Now())
	return err
}

func (a *App) applySubscription(ctx context.Context, tx *sql.Tx, co *store.Checkout, s *stripe.Subscription) error {
	status := string(s.Status)
	if s.Metadata["checkout"] != co.Key || (co.Sub != "" && co.Sub != s.ID) || s.Customer == nil {
		return fmt.Errorf("stripe subscription %s does not match checkout %d", s.ID, co.ID)
	}
	if paying(status) {
		ok := s.Items != nil && len(s.Items.Data) == 1 && s.Items.Data[0].Price != nil
		if ok {
			p := s.Items.Data[0].Price.ID
			ok = p == co.Price || p == a.Cfg.Billing.PriceMonthly || p == a.Cfg.Billing.PriceYearly
		}
		if !ok {
			return fmt.Errorf("stripe subscription %s is not for a Pro price", s.ID)
		}
	}
	o, err := store.One[store.Org](ctx, tx, "WHERE id = ?", co.OrgID)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE checkouts SET sub_id = ?, ends_at = ? WHERE id = ?", s.ID, s.CancelAt, co.ID); err != nil {
		return err
	}
	if o.Sub == s.ID {
		if ended(o.SubStatus) && !ended(status) {
			return nil
		}
	} else {
		if ended(status) {
			return nil
		}
		if SubLive(o.SubStatus) {
			slog.Error("an organisation has two subscriptions; cancel one in Stripe", "org", o.ID, "using", o.Sub, "other", s.ID)
			return nil
		}
	}
	if o.Customer != "" && o.Customer != s.Customer.ID {
		return fmt.Errorf("stripe subscription %s has a different customer from organisation %d", s.ID, o.ID)
	}
	plan := "free"
	if paying(status) || o.Comped {
		plan = "pro"
	}
	_, err = tx.ExecContext(ctx, "UPDATE orgs SET plan = ?, stripe_customer = ?, stripe_sub = ?, sub_status = ? WHERE id = ?", plan, s.Customer.ID, s.ID, status, o.ID)
	return err
}
