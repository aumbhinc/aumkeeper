package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

// #1192 WP05: the receipt rings only on the sale signal from checkout, for a
// handed-over and paid counter sale, never on a repeat submit, a refund or
// void, or an online order.
func TestJustSold(t *testing.T) {
	sale := domain.Order{Channel: domain.OrderChannelCounter, Status: domain.OrderStatusFulfilled}
	if !justSold(sale, "paid", true, false, false) {
		t.Fatal("a sale just rung up should ring")
	}
	online := sale
	online.Channel = domain.OrderChannelOnlinePickup
	open := sale
	open.Status = domain.OrderStatusOpen
	reversed := sale
	reversed.Reversals = []domain.SaleReversal{{}}
	for name, c := range map[string]struct {
		o                         domain.Order
		state                     string
		signalled, again, reverse bool
	}{
		"history view":  {sale, "paid", false, false, false},
		"repeat submit": {sale, "paid", true, true, false},
		"refund view":   {sale, "paid", true, false, true},
		"partly paid":   {sale, "partial", true, false, false},
		"unpaid":        {sale, "unpaid", true, false, false},
		"online order":  {online, "paid", true, false, false},
		"not fulfilled": {open, "paid", true, false, false},
		"reversed sale": {reversed, "paid", true, false, false},
	} {
		if justSold(c.o, c.state, c.signalled, c.again, c.reverse) {
			t.Errorf("%s: rang", name)
		}
	}
}

// The signal counts once, and only for the sign-in, workspace, person and
// order checkout named, while it is fresh.
func TestSaleSignal(t *testing.T) {
	now := time.Date(2026, 12, 22, 16, 0, 0, 0, time.UTC)
	request := func(session string, signal *http.Cookie) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/orders/9/receipt", nil)
		if session != "" {
			r.AddCookie(&http.Cookie{Name: SessionCookie, Value: session})
		}
		if signal != nil {
			r.AddCookie(&http.Cookie{Name: signal.Name, Value: signal.Value})
		}
		return r
	}
	rec := httptest.NewRecorder()
	setSaleSignal(rec, request("cashier-a", nil), 1, 2, 9, now)
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("checkout set %d cookies, want 1", len(cookies))
	}
	signal := cookies[0]
	if !signal.HttpOnly || signal.SameSite != http.SameSiteLaxMode || signal.Path != "/orders/9/receipt" || signal.MaxAge <= 0 {
		t.Errorf("signal cookie: %+v", signal)
	}

	take := func(r *http.Request, workspace, user, order int, at time.Time) (bool, []*http.Cookie) {
		rec := httptest.NewRecorder()
		ok := takeSaleSignal(rec, r, workspace, user, order, at)
		return ok, rec.Result().Cookies()
	}
	ok, cleared := take(request("cashier-a", signal), 1, 2, 9, now.Add(time.Second))
	if !ok {
		t.Fatal("the sale's own signal was refused")
	}
	if len(cleared) != 1 || cleared[0].Name != signal.Name || cleared[0].Path != signal.Path || cleared[0].MaxAge >= 0 {
		t.Fatalf("signal not cleared, so it could count twice: %+v", cleared)
	}
	if ok, _ := take(request("cashier-a", nil), 1, 2, 9, now.Add(time.Second)); ok {
		t.Error("rang with no signal")
	}

	forged := *signal
	forged.Value = "9999999999" + forged.Value[10:] // a later expiry, same signature
	for name, c := range map[string]struct {
		r                      *http.Request
		workspace, user, order int
		at                     time.Time
	}{
		"other session":   {request("cashier-b", signal), 1, 2, 9, now},
		"no session":      {request("", signal), 1, 2, 9, now},
		"other workspace": {request("cashier-a", signal), 3, 2, 9, now},
		"other person":    {request("cashier-a", signal), 1, 4, 9, now},
		"other order":     {request("cashier-a", signal), 1, 2, 10, now},
		"expired":         {request("cashier-a", signal), 1, 2, 9, now.Add(justSoldWindow)},
		"changed expiry":  {request("cashier-a", &forged), 1, 2, 9, now},
	} {
		if ok, _ := take(c.r, c.workspace, c.user, c.order, c.at); ok {
			t.Errorf("%s: accepted", name)
		}
	}
}
