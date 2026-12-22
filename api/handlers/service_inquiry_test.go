package handlers

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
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
		"tampered nonce": func() bool {
			// Change the first character to a different one. Always writing "Z"
			// left the ticket unchanged whenever the random nonce already began
			// with "Z" (1 run in 64), which made this test flaky.
			swap := "Z"
			if ticket[0] == 'Z' {
				swap = "Y"
			}
			_, ok := verifyInquiryTicket(inquiryKey, swap+ticket[1:], 7, "glass", 3, now)
			return ok
		},
		"garbage": func() bool { _, ok := verifyInquiryTicket(inquiryKey, "a.b", 7, "glass", 3, now); return ok },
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

// recordingMailer keeps what it was asked to send; err makes every send fail.
type recordingMailer struct {
	sent []mail.Message
	err  error
}

func (m *recordingMailer) Send(_ context.Context, msg mail.Message) error {
	m.sent = append(m.sent, msg)
	return m.err
}

// TestInquiryAlertEmail (privacy hold on #1221): the alert is a fixed
// subject and a sign-in link to the inbox, with none of the customer's
// details and no Reply-To, for email and phone-only requests alike.
func TestInquiryAlertEmail(t *testing.T) {
	m := composeInquiryAlert("owner@example.test", "https://aumkeeper.test")
	if m.To != "owner@example.test" || m.ReplyTo != "" || m.Subject != "New quote request" {
		t.Fatalf("to %q reply-to %q subject %q", m.To, m.ReplyTo, m.Subject)
	}
	for _, want := range []string{"Sign in", "https://aumkeeper.test/online-store/inquiries", "Nothing was ordered or charged"} {
		if !strings.Contains(m.Body, want) {
			t.Errorf("alert missing %q", want)
		}
	}
}

// TestInquiryAlertSend: the alert goes only to the address the recipient
// lookup returns (the owner's verified sign-in email, tested against a
// public contact in internal/repository); with no
// verified owner email nothing is sent; a failed send is reported, and the
// customer's details appear in neither the email nor the logs.
func TestInquiryAlertSend(t *testing.T) {
	customer := []string{"Ana Customer", "ana.customer@example.test", "555-010-0199", "cracked storefront window"}
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)

	owner := func(context.Context, int) (string, error) { return "owner@example.test", nil }
	m := &recordingMailer{}
	if !sendInquiryAlert(context.Background(), owner, m, "https://aumkeeper.test", 7, 41) {
		t.Fatal("alert not sent to a verified owner")
	}
	if len(m.sent) != 1 || m.sent[0].To != "owner@example.test" || m.sent[0].ReplyTo != "" {
		t.Fatalf("sent %+v", m.sent)
	}
	for _, msg := range m.sent {
		for _, c := range customer {
			if strings.Contains(msg.Subject+msg.Body+msg.ReplyTo, c) {
				t.Errorf("alert carries customer detail %q", c)
			}
		}
	}

	none := func(context.Context, int) (string, error) { return "", nil }
	m = &recordingMailer{}
	if sendInquiryAlert(context.Background(), none, m, "", 7, 42) || len(m.sent) != 0 {
		t.Fatalf("no verified owner email, but sent %+v", m.sent)
	}

	m = &recordingMailer{err: errors.New("smtp down")}
	if sendInquiryAlert(context.Background(), owner, m, "", 7, 43) {
		t.Fatal("failed send reported as sent")
	}
	for _, c := range append(customer, "owner@example.test") {
		if strings.Contains(logs.String(), c) {
			t.Errorf("logs carry %q", c)
		}
	}
}
