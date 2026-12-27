package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kohanmathers/roost/internal/app"
	"github.com/kohanmathers/roost/internal/secret"
	"github.com/kohanmathers/roost/internal/store"
)

type fakeStripe struct {
	mu       sync.Mutex
	t        *testing.T
	sessions map[string]map[string]any
	subs     map[string]map[string]any
	keys     map[string][2]string
	forms    []url.Values
	lose     int
	refuse   int
	down     bool
	during   func(id string)
}

type obj = map[string]any

func (f *fakeStripe) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != "api.stripe.com" {
		return nil, errors.New("unexpected host " + r.URL.Host)
	}
	var body string
	if r.Body != nil {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return nil, errors.New("connection reset")
	}
	form, _ := url.ParseQuery(body)
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/v1/"), "/")
	code, out := 404, obj{"error": obj{"message": "no such object", "type": "invalid_request_error"}}
	switch p := strings.Join(parts[:min(2, len(parts))], "/"); {
	case p == "checkout/sessions" && len(parts) == 2:
		key := r.Header.Get("Idempotency-Key")
		if old, ok := f.keys[key]; ok {
			if old[0] != body {
				f.t.Errorf("key reused with different parameters:\n%s\n%s", old[0], body)
			}
			code, out = 200, f.sessions[old[1]]
			break
		}
		if f.refuse != 0 {
			code, out = f.refuse, obj{"error": obj{"message": "refused", "type": "invalid_request_error"}}
			break
		}
		id := fmt.Sprint("cs_", len(f.sessions)+1)
		f.sessions[id] = obj{"id": id, "object": "checkout.session", "mode": form.Get("mode"), "status": "open", "url": "https://checkout.stripe.com/" + id, "client_reference_id": form.Get("client_reference_id"),
			"metadata":   obj{"org": form.Get("metadata[org]"), "checkout": form.Get("metadata[checkout]")},
			"line_items": obj{"data": []any{obj{"quantity": 1, "price": obj{"id": form.Get("line_items[0][price]")}}}}}
		f.keys[key] = [2]string{body, id}
		f.forms = append(f.forms, form)
		if f.during != nil {
			f.mu.Unlock()
			f.during(id)
			f.mu.Lock()
		}
		code, out = 200, f.sessions[id]
		if f.lose > 0 {
			f.lose--
			return nil, errors.New("timeout")
		}
	case p == "checkout/sessions" && f.sessions[parts[2]] != nil:
		s := f.sessions[parts[2]]
		if len(parts) == 4 && s["status"] == "open" {
			s["status"] = "expired"
		}
		code, out = 200, s
	case parts[0] == "subscriptions" && f.subs[parts[1]] != nil:
		if r.Method == "DELETE" {
			f.subs[parts[1]]["status"] = "canceled"
		}
		code, out = 200, f.subs[parts[1]]
	case p == "billing_portal/sessions":
		code, out = 200, obj{"id": "bps_1", "url": "https://billing.stripe.com/" + form.Get("customer")}
	}
	b, _ := json.Marshal(out)
	return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(string(b))), Request: r}, nil
}

func (f *fakeStripe) pay(id, status string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, sub := f.sessions[id], strings.Replace(id, "cs_", "sub_", 1)
	price := s["line_items"].(obj)["data"].([]any)[0].(obj)["price"]
	f.subs[sub] = obj{"id": sub, "object": "subscription", "status": status, "customer": "cus_1", "metadata": s["metadata"], "items": obj{"data": []any{obj{"id": "si_1", "price": price}}}}
	s["status"], s["subscription"], s["url"] = "complete", sub, nil
	return sub
}

func (f *fakeStripe) set(sub, k string, v any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.subs[sub][k] = v
}

type billing struct {
	*testing.T
	a    *app.App
	f    *fakeStripe
	anon *client
	ann  *client
	as   func(string) *client
}

func bootBilling(t *testing.T) *billing {
	a, as := boot(t)
	f := &fakeStripe{t: t, sessions: map[string]map[string]any{}, subs: map[string]map[string]any{}, keys: map[string][2]string{}}
	a.HTTP.Transport = f
	b := &a.Cfg.Billing
	b.Enabled, b.ManagedPayments, b.SecretKey, b.WebhookSecret, b.PriceMonthly, b.PriceYearly = true, true, "sk_test_x", "whsec_x", "price_m", "price_y"
	x := &billing{T: t, a: a, f: f, anon: as(""), ann: as("ann"), as: as}
	x.ann.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return x
}

func (x *billing) buy(request, every string) (int, string) {
	x.Helper()
	req, _ := http.NewRequest("POST", x.ann.base+"/o/ann-org/billing/checkout", strings.NewReader(url.Values{"request": {request}, "every": {every}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-CSRF-Token", x.ann.csrf)
	res, err := x.ann.Do(req)
	if err != nil {
		x.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode, res.Header.Get("Location")
}

func (x *billing) event(evID, typ, id string) int {
	x.Helper()
	body := fmt.Sprintf(`{"id":"%s","object":"event","api_version":"2020-01-01","type":"%s","data":{"object":{"id":"%s","status":"active"}}}`, evID, typ, id)
	ts := fmt.Sprint(time.Now().Unix())
	return x.send(body, "t="+ts+",v1="+secret.Sign("whsec_x", []byte(ts+"."+body)))
}

func (x *billing) send(body, sig string) int {
	req, _ := http.NewRequest("POST", x.anon.base+"/stripe/webhook", strings.NewReader(body))
	req.Header.Set("Stripe-Signature", sig)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		x.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode
}

func (x *billing) org() store.Org {
	x.Helper()
	o, err := store.One[store.Org](context.Background(), x.a.DB, "WHERE slug = 'ann-org'")
	if err != nil {
		x.Fatal(err)
	}
	return o
}

func (x *billing) want(plan, status string) {
	x.Helper()
	if o := x.org(); o.Plan != plan || o.SubStatus != status {
		x.Errorf("plan %s, subscription %q; want %s, %q", o.Plan, o.SubStatus, plan, status)
	}
}

func TestCheckoutAndWebhooks(t *testing.T) {
	x := bootBilling(t)
	code, to := x.buy("r1", "month")
	if code != 303 || to != "https://checkout.stripe.com/cs_1" {
		t.Fatal(code, to)
	}
	v := x.f.forms[0]
	for k, w := range map[string]string{"mode": "subscription", "managed_payments[enabled]": "true", "line_items[0][price]": "price_m", "customer_email": "ann@x.test", "subscription_data[metadata][checkout]": v.Get("metadata[checkout]")} {
		if v.Get(k) != w {
			t.Errorf("%s = %q, want %q", k, v.Get(k), w)
		}
	}
	if _, again := x.buy("r1", "month"); again != to || len(x.f.sessions) != 1 {
		t.Error("a repeated request made another session", again)
	}
	if _, b := x.ann.get("/o/ann-org/billing?done=1"); !strings.Contains(b, "isn&#39;t finished") && !strings.Contains(b, "isn't finished") {
		t.Error("unpaid checkout not explained")
	}
	x.want("free", "")

	sub := x.f.pay("cs_1", "active")
	for range 2 {
		if c := x.event("evt_1", "checkout.session.completed", "cs_1"); c != 204 {
			t.Fatal(c)
		}
	}
	x.want("pro", "active")
	if n, _ := store.Int(context.Background(), x.a.DB, "SELECT count(*) FROM stripe_events"); n != 1 {
		t.Error("events recorded:", n)
	}
	if _, to := x.buy("r1", "month"); !strings.HasSuffix(to, "/billing?done=1") || len(x.f.sessions) != 1 {
		t.Error("completed request repeated:", to)
	}
	if c, _ := x.buy("r2", "month"); c < 400 || len(x.f.sessions) != 1 {
		t.Error("a Pro organisation could buy again")
	}

	x.f.set(sub, "status", "past_due")
	x.event("evt_2", "customer.subscription.updated", sub)
	x.want("pro", "past_due")
	x.f.set(sub, "status", "unpaid")
	x.event("evt_3", "customer.subscription.updated", sub)
	x.want("free", "unpaid")
	if c, _ := x.buy("r3", "month"); c != 409 {
		t.Error("a second subscription was offered next to an unpaid one", c)
	}
	x.f.set(sub, "status", "active")
	x.f.set(sub, "cancel_at", 1800000000)
	x.event("evt_4", "customer.subscription.updated", sub)
	if _, b := x.ann.get("/o/ann-org/billing"); !strings.Contains(b, "ends on 15 January 2027") {
		t.Error("planned end not shown")
	}
	x.f.set(sub, "status", "canceled")
	x.event("evt_6", "customer.subscription.deleted", sub)
	x.want("free", "canceled")
	x.event("evt_5", "customer.subscription.updated", sub)
	x.want("free", "canceled")
	x.f.set(sub, "status", "active")
	x.event("evt_5b", "customer.subscription.updated", sub)
	x.want("free", "canceled")

	x.f.set(sub, "status", "canceled")
	if _, to := x.buy("r4", "year"); to != "https://checkout.stripe.com/cs_2" || x.f.forms[1].Get("customer") != "cus_1" || x.f.forms[1].Get("line_items[0][price]") != "price_y" {
		t.Error("resubscribing", to, x.f.forms[1])
	}
	x.f.pay("cs_2", "active")
	x.event("evt_7", "checkout.session.completed", "cs_2")
	x.event("evt_8", "customer.subscription.deleted", sub)
	x.want("pro", "active")
}

func TestWebhookRejects(t *testing.T) {
	x := bootBilling(t)
	x.buy("r1", "month")
	sub := x.f.pay("cs_1", "active")
	body := `{"id":"evt_1","object":"event","type":"checkout.session.completed","data":{"object":{"id":"cs_1"}}}`
	old, now := fmt.Sprint(time.Now().Add(-time.Hour).Unix()), fmt.Sprint(time.Now().Unix())
	for _, sig := range []string{"", "t=" + now + ",v1=" + secret.Sign("wrong", []byte(now+"."+body)), "t=" + old + ",v1=" + secret.Sign("whsec_x", []byte(old+"."+body))} {
		if c := x.send(body, sig); c != 400 {
			t.Errorf("signature %q got %d", sig, c)
		}
	}
	price := func(p string) { x.f.set(sub, "items", obj{"data": []any{obj{"price": obj{"id": p}}}}) }
	price("price_other")
	if c := x.event("evt_2", "customer.subscription.updated", sub); c != 500 {
		t.Error("wrong price accepted", c)
	}
	price("price_m")
	meta := x.f.subs[sub]["metadata"].(obj)
	x.f.set(sub, "metadata", obj{"org": "999", "checkout": meta["checkout"]})
	if c := x.event("evt_3", "customer.subscription.updated", sub); c != 500 {
		t.Error("wrong organisation accepted", c)
	}
	x.f.set(sub, "metadata", obj{})
	if c := x.event("evt_4", "customer.subscription.updated", sub); c != 204 {
		t.Error("another app's subscription should be ignored", c)
	}
	x.want("free", "")
	x.f.set(sub, "metadata", meta)
	x.f.down = true
	if c := x.event("evt_5", "customer.subscription.updated", sub); c != 500 {
		t.Error(c)
	}
	x.f.down = false
	if c := x.event("evt_5", "customer.subscription.updated", sub); c != 204 {
		t.Error(c)
	}
	x.want("pro", "active")
}

func TestCheckoutUnknownOutcome(t *testing.T) {
	x := bootBilling(t)
	x.f.lose = 2
	x.f.down = false
	first := true
	x.f.during = func(string) {
		if first {
			first = false
			x.f.mu.Lock()
			x.f.down = true
			x.f.mu.Unlock()
		}
	}
	if c, _ := x.buy("r1", "month"); c != 502 {
		t.Fatal("reported success without an answer", c)
	}
	x.f.down, x.f.lose = false, 0
	if _, to := x.buy("r1", "month"); to != "https://checkout.stripe.com/cs_1" || len(x.f.sessions) != 1 {
		t.Error("retry did not find the lost session", to, len(x.f.sessions))
	}
	if _, to := x.buy("r2", "year"); to != "https://checkout.stripe.com/cs_2" || x.f.sessions["cs_1"]["status"] != "expired" {
		t.Error("two checkouts open", to)
	}
	if c, _ := x.buy("r1", "month"); c != 409 {
		t.Error("expired checkout", c)
	}
	x.f.refuse = 400
	if c, _ := x.buy("r3", "month"); c != 502 {
		t.Error(c)
	}
	x.f.refuse = 0
	if _, to := x.buy("r3", "month"); to != "https://checkout.stripe.com/cs_3" {
		t.Error("after a refusal", to)
	}
}

func TestWebhookBeforeSave(t *testing.T) {
	x := bootBilling(t)
	got := make(chan int, 1)
	x.f.during = func(id string) {
		x.f.pay(id, "active")
		go func() { got <- x.event("evt_1", "checkout.session.completed", id) }()
		time.Sleep(50 * time.Millisecond)
	}
	if _, to := x.buy("r1", "month"); !strings.HasSuffix(to, "/billing?done=1") {
		t.Error(to)
	}
	if c := <-got; c != 204 {
		t.Error(c)
	}
	x.want("pro", "active")

	y := x
	x.f.during = nil
	if _, err := y.a.DB.Exec("DELETE FROM checkouts; DELETE FROM stripe_events; UPDATE orgs SET plan = 'free', stripe_customer = '', stripe_sub = '', sub_status = ''"); err != nil {
		t.Fatal(err)
	}
	y.buy("r1", "month")
	y.f.pay("cs_2", "active")
	if _, err := y.a.DB.Exec("UPDATE checkouts SET session_id = '', url = '', status = 'creating'"); err != nil {
		t.Fatal(err)
	}
	if c := y.event("evt_1", "checkout.session.completed", "cs_2"); c != 204 {
		t.Error(c)
	}
	y.want("pro", "active")
}

func TestReturnWithoutWebhook(t *testing.T) {
	x := bootBilling(t)
	x.buy("r1", "month")
	x.f.pay("cs_1", "active")
	x.f.down = true
	if _, b := x.ann.get("/o/ann-org/billing?done=1"); !strings.Contains(b, "check your payment") || strings.Contains(b, "on Pro") {
		t.Error("Stripe was down, but the page doesn't say so")
	}
	x.f.down = false
	if _, b := x.ann.get("/o/ann-org/billing?done=1"); !strings.Contains(b, "on Pro") {
		t.Error("payment not picked up on return")
	}
	bob := x.as("bob")
	for _, p := range []string{"/billing/checkout", "/billing/portal"} {
		if c, _ := bob.post("/o/ann-org"+p, "request", "r9"); c != 404 {
			t.Errorf("outsider got %d for %s", c, p)
		}
	}
	if c, _ := bob.get("/o/ann-org/billing?done=1"); c != 404 {
		t.Error(c)
	}
	if c, _ := x.anon.get("/o/ann-org/billing?done=1"); c == 200 && x.anon.csrf == x.ann.csrf {
		t.Error("signed-out visitor saw billing")
	}
}

func TestDeleteOrgStopsBilling(t *testing.T) {
	x := bootBilling(t)
	x.buy("r1", "month")
	sub := x.f.pay("cs_1", "active")
	x.f.down = true
	if c, _ := x.ann.post("/o/ann-org/delete", "confirm", "ann-org"); c != 502 {
		t.Error("deleted without stopping billing", c)
	}
	x.f.down = false
	x.org()
	if c, b := x.ann.post("/o/ann-org/delete", "confirm", "ann-org"); c != 200 && c != 303 {
		t.Error(c, b)
	}
	if x.f.subs[sub]["status"] != "canceled" {
		t.Error("still charging a deleted organisation")
	}
	if c := x.event("evt_1", "customer.subscription.deleted", sub); c != 204 {
		t.Error("event for a deleted organisation", c)
	}
}
