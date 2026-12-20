package handlers

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

var inquiryKey = bytes.Repeat([]byte("k"), 32)

func TestInquiryTicket(t *testing.T) {
	now := time.Now()
	ticket := inquiryTicket(inquiryKey, 7, "glass", 3, now)
	nonce, ok := verifyInquiryTicket(inquiryKey, ticket, 7, "glass", 3, now)
	if !ok || len(nonce) < 16 || !strings.HasPrefix(ticket, nonce+".") {
		t.Fatalf("fresh ticket refused: %q", ticket)
	}
	if other := inquiryTicket(inquiryKey, 7, "glass", 3, now); other == ticket {
		t.Fatal("two forms got the same ticket, so two real requests would be merged")
	}
	for name, check := range map[string]func() bool{
		"other store": func() bool { _, ok := verifyInquiryTicket(inquiryKey, ticket, 8, "glass", 3, now); return ok },
		"other slug":  func() bool { _, ok := verifyInquiryTicket(inquiryKey, ticket, 7, "glass2", 3, now); return ok },
		"other item":  func() bool { _, ok := verifyInquiryTicket(inquiryKey, ticket, 7, "glass", 4, now); return ok },
		"expired": func() bool {
			_, ok := verifyInquiryTicket(inquiryKey, ticket, 7, "glass", 3, now.Add(inquiryTicketTTL+time.Minute))
			return ok
		},
		"other key": func() bool {
			_, ok := verifyInquiryTicket(bytes.Repeat([]byte("x"), 32), ticket, 7, "glass", 3, now)
			return ok
		},
		"tampered nonce": func() bool { _, ok := verifyInquiryTicket(inquiryKey, "Z"+ticket[1:], 7, "glass", 3, now); return ok },
		"garbage":        func() bool { _, ok := verifyInquiryTicket(inquiryKey, "a.b", 7, "glass", 3, now); return ok },
	} {
		if check() {
			t.Errorf("%s: ticket accepted", name)
		}
	}
}

func TestInquiryProblems(t *testing.T) {
	ok := inquiryForm{Name: "Ana", Phone: "555-010-0100", Message: "Replace a cracked window"}
	if p := inquiryProblems(ok); len(p) != 0 {
		t.Fatalf("valid request refused: %+v", p)
	}
	ok.Phone, ok.Email = "", "ana@example.test"
	if p := inquiryProblems(ok); len(p) != 0 {
		t.Fatalf("email only refused: %+v", p)
	}
	for name, f := range map[string]inquiryForm{
		"no contact":  {Name: "Ana", Message: "x"},
		"no message":  {Name: "Ana", Email: "ana@example.test"},
		"no name":     {Email: "ana@example.test", Message: "x"},
		"bad email":   {Name: "Ana", Email: "ana@", Message: "x"},
		"bad phone":   {Name: "Ana", Phone: "12", Message: "x"},
		"name breaks": {Name: "Ana\nBcc: x", Email: "ana@example.test", Message: "x"},
		"too long":    {Name: "Ana", Email: "ana@example.test", Message: strings.Repeat("a", 2001)},
	} {
		if len(inquiryProblems(f)) == 0 {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestStorefrontShowsQuoteItems(t *testing.T) {
	view := storefrontView{
		Store:    repository.Storefront{Slug: "kramer", DisplayName: "Kramer Glass"},
		Theme:    domain.StoreTheme{}.Resolved(),
		Ordering: false, // a service business has no pickup address
		Asking:   true,
		Products: []repository.PublicProduct{{ID: 9, Name: "Window repair", Inquiry: true}},
	}
	var buf bytes.Buffer
	if err := commercePages.ExecuteTemplate(&buf, "storefront.html", view); err != nil {
		t.Fatal(err)
	}
	page := buf.String()
	for _, want := range []string{`href="/shop/kramer/ask?product=9"`, "Request a quote", "Price on request", "Ask for a quote"} {
		if !strings.Contains(page, want) {
			t.Errorf("store page missing %q", want)
		}
	}
	for _, bad := range []string{"Sold out", `id="add-to-cart"`, `name="qty_9"`} {
		if strings.Contains(page, bad) {
			t.Errorf("store page shows %q for a service", bad)
		}
	}
	if view.CartItems() {
		t.Error("a quote-only store has cart items")
	}

	// The owner's preview shows the button without a working link.
	view.Preview = true
	buf.Reset()
	if err := commercePages.ExecuteTemplate(&buf, "storefront.html", view); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "/ask?product=9") || !strings.Contains(buf.String(), "Request a quote") {
		t.Error("preview must show the button but not link to the live form")
	}
}

func TestQuoteItemsAreNotBlocked(t *testing.T) {
	for _, issue := range catalogIssues(catalogCheck{ID: 1, Published: true, Inquiry: true, HasPhoto: true}) {
		t.Errorf("quote-only service flagged: %s", issue.Message)
	}
	issues := catalogIssues(catalogCheck{ID: 2, Published: true, PriceCents: 500, Stock: 1, HasPhoto: true})
	if len(issues) != 1 || !issues[0].Blocking {
		t.Fatalf("a product with no pickup or quotes must stay blocked: %+v", issues)
	}
}

func TestInquiryPages(t *testing.T) {
	store := repository.Storefront{Slug: "kramer", DisplayName: "Kramer Glass", PublicPhone: "555-010-0199"}
	view := inquiryView{Store: store, Product: repository.InquiryProduct{ID: 9, Name: "Window repair"}, Ticket: "t.1.m",
		Form:   inquiryForm{Name: "<Ana>", Message: "4x6 ft"},
		Errors: []checkoutFieldError{{"email", "Enter an email address or a phone number so the business can reply."}}}
	w := httptest.NewRecorder()
	renderInquiry(w, http.StatusBadRequest, view)
	page := w.Body.String()
	for _, want := range []string{`action="/shop/kramer/ask"`, `name="ticket" value="t.1.m"`, `name="product" value="9"`, "&lt;Ana&gt;", "Nothing was sent", `name="website"`} {
		if !strings.Contains(page, want) {
			t.Errorf("form missing %q", want)
		}
	}
	if w.Code != http.StatusBadRequest || w.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("status %d, referrer %q", w.Code, w.Header().Get("Referrer-Policy"))
	}

	view.Sent, view.Repeat = true, true
	w = httptest.NewRecorder()
	renderInquiry(w, http.StatusOK, view)
	page = w.Body.String()
	for _, want := range []string{"Request sent", "about Window repair", "wasn't sent twice", "Nothing was ordered or charged", `href="tel:555-010-0199"`} {
		if !strings.Contains(page, want) {
			t.Errorf("thank-you page missing %q", want)
		}
	}

	var inbox bytes.Buffer
	data := struct {
		Account   render.AccountBar
		Inquiries []repository.ServiceInquiry
		Closed    bool
	}{Inquiries: []repository.ServiceInquiry{{ID: 4, ProductName: "Window repair", Name: "Ana", Phone: "555-010-0100", Message: "line 1\nline 2", Status: "new", CreatedAt: time.Now()}}}
	if err := commercePages.ExecuteTemplate(&inbox, "inquiries.html", data); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Quote requests", "About Window repair", `href="tel:555-010-0100"`, `value="answered"`, `value="closed"`, `action="/online-store/inquiries"`} {
		if !strings.Contains(inbox.String(), want) {
			t.Errorf("inbox missing %q", want)
		}
	}
}

func TestInquiryHandlerRefusesCrossSitePosts(t *testing.T) {
	h := NewServiceInquiryHandler(nil, inquiryKey, true)
	r := httptest.NewRequest(http.MethodPost, "/shop/kramer/ask", strings.NewReader("product=9"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	// No database is wired: 503 would mean the origin check came too late.
	if w.Code != http.StatusForbidden {
		t.Fatalf("got %d", w.Code)
	}
}

func TestInquiryAlertEmail(t *testing.T) {
	m := composeInquiryAlert("owner@example.test", "https://aumkeeper.test",
		repository.InquiryProduct{ID: 9, Name: "Window\nrepair", Variant: "Large"},
		inquiryForm{Name: "Ana", Email: "ana@example.test", Phone: "555-010-0100", Message: "4x6 ft, cracked"})
	if m.To != "owner@example.test" || m.ReplyTo != "ana@example.test" {
		t.Fatalf("to %q reply-to %q", m.To, m.ReplyTo)
	}
	if strings.ContainsAny(m.Subject, "\r\n") || !strings.Contains(m.Subject, "New quote request: Window repair (Large)") {
		t.Fatalf("subject %q", m.Subject)
	}
	for _, want := range []string{"Ana asked for a quote", "4x6 ft, cracked", "Phone: 555-010-0100", "Email: ana@example.test", "https://aumkeeper.test/online-store/inquiries", "Nothing was ordered or charged"} {
		if !strings.Contains(m.Body, want) {
			t.Errorf("alert missing %q", want)
		}
	}
	// Phone only: no reply-to, so replies don't go to an empty address.
	if m := composeInquiryAlert("o@example.test", "", repository.InquiryProduct{Name: "Repair"}, inquiryForm{Name: "Bo", Phone: "5550100100", Message: "x"}); m.ReplyTo != "" || strings.Contains(m.Body, "Email:") {
		t.Fatalf("phone-only alert: %+v", m)
	}
}
