package main

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The receipt's warning about a sale sent again names only things the person
// reading it can do from there (#1413). For every state a recorded sale can be
// in, every way the second one can differ and both kinds of viewer, this reads
// the warning and does what each of its sentences says; a sentence it doesn't
// know, a missing form or link, or a refusal by the server fails.
// RECEIPT_WARNINGS=file writes the wording out as a table.
func TestReceiptWarningActions(t *testing.T) {
	ctx := context.Background()
	s := newLargeCatalog(t, ctx, largeCatalogDB(t), "receipt_actions", 5)
	if _, err := s.pool.Exec(ctx, `UPDATE products SET stock_quantity = 100000`); err != nil {
		t.Fatal(err)
	}
	var third int // $9.99
	if err := s.pool.QueryRow(ctx, `SELECT id FROM products WHERE workspace_id = $1 AND sku = 'S-1'`, s.ws).Scan(&third); err != nil {
		t.Fatal(err)
	}
	n := 0
	key := func() string { n++; return fmt.Sprintf("receipt-action-%06d", n) }
	post := func(c shopClient, path string, form url.Values) string {
		t.Helper()
		rec := c.do(http.MethodPost, path, form)
		if rec.Code != http.StatusSeeOther {
			t.Errorf("POST %s: status %d", path, rec.Code)
		}
		return rec.Header().Get("Location")
	}
	sell := func(c shopClient, key, action, disc, method, amount string, items ...int) string {
		t.Helper()
		form := url.Values{"customer": {"walkin"}, "token": {key}, "action": {action}, "orderDiscount": {disc}, "payMethod": {method}, "payAmount": {amount}}
		for _, id := range items {
			form.Add("product", strconv.Itoa(id))
			form.Add("quantity", "1")
		}
		return post(c, "/addorder", form)
	}
	orderID := func(key string) string {
		t.Helper()
		var id int
		if err := s.pool.QueryRow(ctx, `SELECT id FROM orders WHERE workspace_id = $1 AND client_token = $2`, s.ws, key).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return strconv.Itoa(id)
	}
	invoiceID := func(order string) string {
		t.Helper()
		var id int
		if err := s.pool.QueryRow(ctx, `SELECT id FROM invoices WHERE order_id = $1`, order).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return strconv.Itoa(id)
	}
	want := func(what, got, part string) {
		t.Helper()
		if !strings.Contains(got, part) {
			t.Errorf("%s: %q lacks %q", what, got, part)
		}
	}
	setStatus := func(c shopClient, order, status string) {
		t.Helper()
		want("order to "+status, post(c, "/orders/"+order+"/status", url.Values{"status": {status}}), "done="+status)
	}
	invoice := func(c shopClient, order string) string {
		t.Helper()
		want("create invoice", post(c, "/invoices", url.Values{"order": {order}}), "done=created")
		return invoiceID(order)
	}
	pay := func(c shopClient, invoice, method, amount string) {
		t.Helper()
		want("record payment", post(c, "/invoices/"+invoice+"/payments", url.Values{"amount": {amount}, "method": {method}, "requestKey": {key()}}), "done=payment")
	}
	// refund gives items back with the form on a receipt page: the first that
	// can be returned, or all of them.
	quantity := regexp.MustCompile(`name="quantity-(\d+)" type="number"`)
	refund := func(c shopClient, page, order string, all bool) {
		t.Helper()
		token := regexp.MustCompile(`name="token" value="([^"]+)"`).FindStringSubmatch(page)
		items := quantity.FindAllStringSubmatch(page, -1)
		if token == nil || len(items) == 0 || !strings.Contains(page, "<summary>Refund or void</summary>") {
			t.Error("Refund or void is not on the page")
			return
		}
		form := url.Values{"token": {token[1]}, "kind": {"refund"}, "reason": {"Test"}}
		for i, it := range items {
			if all || i == 0 {
				form.Set("quantity-"+it[1], "1")
			}
		}
		path := "/orders/" + order + "/receipt"
		quote := c.do(http.MethodPost, path, form).Body.String()
		confirm := regexp.MustCompile(`name="confirmation" value="([a-f0-9]{64})"`).FindStringSubmatch(quote)
		if confirm == nil {
			t.Error("the refund can't be reviewed")
			return
		}
		form.Set("confirmation", confirm[1])
		want("refund", post(c, path, form), "reversed=1")
	}

	// Every sale starts with two items at $32.50, paid by card if at all.
	save := func(k string) string { sell(s.owner, k, "save", "", "", "", s.zinnia, s.zebra); return orderID(k) }
	charge := func(k string) string {
		sell(s.owner, k, "charge", "", "card", "32.50", s.zinnia, s.zebra)
		return orderID(k)
	}
	billed := func(k string) (order, inv string) { order = save(k); return order, invoice(s.owner, order) }
	receipt := func(order string) string { return s.owner.page("/orders/" + order + "/receipt") }
	states := []struct {
		name string
		make func(key string)
	}{
		{"cancelled", func(k string) { setStatus(s.owner, save(k), "cancelled") }},
		{"voided", func(k string) {
			o := charge(k)
			token := regexp.MustCompile(`name="token" value="([^"]+)"`).FindStringSubmatch(receipt(o))[1]
			form := url.Values{"token": {token}, "kind": {"void"}, "reason": {"Test"}}
			quote := s.owner.do(http.MethodPost, "/orders/"+o+"/receipt", form).Body.String()
			form.Set("confirmation", regexp.MustCompile(`name="confirmation" value="([a-f0-9]{64})"`).FindStringSubmatch(quote)[1])
			want("void", post(s.owner, "/orders/"+o+"/receipt", form), "reversed=1")
		}},
		{"refunded in full", func(k string) { o := charge(k); refund(s.owner, receipt(o), o, true) }},
		{"not paid, no invoice", func(k string) { save(k) }},
		{"not paid, with an invoice", func(k string) { billed(k) }},
		{"partly paid", func(k string) { _, i := billed(k); pay(s.owner, i, "card", "5.00") }},
		{"not paid, invoice voided", func(k string) {
			_, i := billed(k)
			post(s.owner, "/invoices/"+i+"/status", url.Values{"status": {"void"}})
		}},
		{"not paid, invoice voided, fulfilled", func(k string) {
			o, i := billed(k)
			post(s.owner, "/invoices/"+i+"/status", url.Values{"status": {"void"}})
			setStatus(s.owner, o, "fulfilled")
		}},
		{"charged", func(k string) { charge(k) }},
		{"charged, partly refunded", func(k string) { o := charge(k); refund(s.owner, receipt(o), o, false) }},
		{"paid on its invoice, open", func(k string) { _, i := billed(k); pay(s.owner, i, "card", "32.50") }},
		{"paid on its invoice, fulfilled", func(k string) {
			o, i := billed(k)
			pay(s.owner, i, "card", "32.50")
			setStatus(s.owner, o, "fulfilled")
		}},
		{"paid on its invoice, partly refunded", func(k string) {
			o, i := billed(k)
			pay(s.owner, i, "card", "32.50")
			setStatus(s.owner, o, "fulfilled")
			refund(s.owner, receipt(o), o, false)
		}},
	}
	// What the other tab sends, charged with the same key.
	differs := []struct {
		name string
		send func(c shopClient, key string) string
	}{
		{"more items", func(c shopClient, k string) string {
			return sell(c, k, "charge", "", "card", "42.49", s.zinnia, s.zebra, third)
		}},
		{"fewer items", func(c shopClient, k string) string { return sell(c, k, "charge", "", "card", "20.00", s.zinnia) }},
		{"other items", func(c shopClient, k string) string { return sell(c, k, "charge", "", "card", "29.99", s.zinnia, third) }},
		{"paid another way", func(c shopClient, k string) string {
			return sell(c, k, "charge", "", "cash", "32.50", s.zinnia, s.zebra)
		}},
		{"a discount added", func(c shopClient, k string) string {
			return sell(c, k, "charge", "2.00", "card", "30.50", s.zinnia, s.zebra)
		}},
		{"not compared", func(_ shopClient, k string) string { return "/orders/" + orderID(k) + "/receipt?again=check" }},
	}

	warning := regexp.MustCompile(`(?s)id="not-recorded"[^>]*>(.*?)</div>`)
	type read struct {
		title string
		text  []string
		href  string
	}
	parse := func(page string) (w read) {
		m := warning.FindStringSubmatch(page)
		if m == nil {
			return w
		}
		w.title = html.UnescapeString(regexp.MustCompile(`<strong>(.*?)</strong>`).FindStringSubmatch(m[1])[1])
		for _, p := range regexp.MustCompile(`<p>(.*?)</p>`).FindAllStringSubmatch(m[1], -1) {
			w.text = append(w.text, html.UnescapeString(p[1]))
		}
		if h := regexp.MustCompile(`href="([^"]*)"`).FindStringSubmatch(m[1]); h != nil {
			w.href = html.UnescapeString(h[1])
		}
		return w
	}

	// Sentences that only state something, or ask for a look or for money to
	// change hands.
	states0 := regexp.MustCompile(`^(Recorded as .*|Recorded with nothing to pay\.|\$[\d.]+ of \$[\d.]+ is recorded as paid\.|Don’t ring it up again\.|Its invoice was voided, so no payment can be recorded on it\.|Check .*|If the customer paid twice, give the second payment back\.)$`)
	done := map[string]int{} // how often each kind of action was done
	var do func(t *testing.T, c shopClient, order, at string, w read)
	do = func(t *testing.T, c shopClient, order, at string, w read) {
		t.Helper()
		ringUp := func() {
			t.Helper()
			want("new sale", sell(c, key(), "charge", "", "card", "20.00", s.zinnia), "/receipt")
		}
		linked := func(to, offers string) {
			t.Helper()
			if w.href != to {
				t.Errorf("the link goes to %q, want %q", w.href, to)
			}
			if page := c.page(to); !strings.Contains(page, offers) {
				t.Errorf("%s doesn't offer %s", to, offers)
			}
		}
		orderPage := "/orders?id=" + order
		for _, line := range w.text {
			has := func(part string) bool { return strings.Contains(line, part) }
			var did string
			switch {
			case has("sk an owner or admin"): // Ask or ask: an owner is really offered it
				did = "ask an owner or admin"
				if c.token != s.member.token {
					t.Errorf("an owner is told %q", line)
					continue
				}
				theirs := parse(s.owner.page(at))
				do(t, s.owner, order, at, theirs)
				if has("ring") {
					ringUp()
				}
			case has("Cancel the order, then ring it up as a new sale"):
				did = "cancel the order"
				linked(orderPage, `value="cancelled"`)
				setStatus(c, order, "cancelled")
				ringUp()
			case has("mark the order fulfilled, then use Refund or void on its receipt"):
				did = "fulfil, then refund"
				linked(orderPage, `value="fulfilled"`)
				setStatus(c, order, "fulfilled")
				refund(c, c.page("/orders/"+order+"/receipt"), order, false)
			case has("mark the order fulfilled, use Refund or void on its receipt, then ring it up again"):
				did = "fulfil, refund all, ring up again"
				linked(orderPage, `value="fulfilled"`)
				setStatus(c, order, "fulfilled")
				refund(c, c.page("/orders/"+order+"/receipt"), order, true)
				ringUp()
			case has("Refund what they are not taking with Refund or void below"):
				did = "refund an item"
				refund(c, c.page(at), order, false)
			case has("Refund or void below, then ring"):
				did = "refund all, ring up again"
				refund(c, c.page(at), order, true)
				ringUp()
			case has("open the order, create its invoice and record the payment there"):
				did = "invoice, then payment"
				linked(orderPage, "Create invoice")
				pay(c, invoice(c, order), "cash", "32.50")
			case has("record the payment on its invoice"):
				did = "record payment"
				i := invoiceID(order)
				linked("/invoices?id="+i, `action="/invoices/`+i+`/payments"`)
				pay(c, i, "cash", "5.00")
			case has("correct the payment on its invoice"):
				did = "correct payment"
				i := invoiceID(order)
				linked("/invoices?id="+i, `/payments/`)
				del := regexp.MustCompile(`action="(/invoices/` + i + `/payments/\d+/delete)"`).FindStringSubmatch(c.page("/invoices?id=" + i))
				if del == nil {
					t.Fatal("the payment can't be removed on its invoice")
				}
				want("remove payment", post(c, del[1], nil), "done=payment_removed")
				pay(c, i, "cash", "32.50")
			case has("as a new sale"):
				did = "ring up"
				ringUp()
			case states0.MatchString(line):
				did = ""
			default:
				t.Errorf("not a sentence this test knows: %q", line)
			}
			if did != "" {
				done[did]++
			}
		}
	}

	var table strings.Builder
	table.WriteString("| Recorded sale | Sent again with | Viewer | Title | Text | Button |\n|---|---|---|---|---|---|\n")
	for _, state := range states {
		for _, diff := range differs {
			for _, viewer := range []struct {
				name string
				c    shopClient
			}{{"owner", s.owner}, {"member", s.member}} {
				name := state.name + "/" + diff.name + "/" + viewer.name
				if diff.name == "a discount added" && viewer.name == "member" {
					continue // members can't give discounts: the form is refused
				}
				t.Run(name, func(t *testing.T) {
					k := key()
					state.make(k)
					order := orderID(k)
					at := diff.send(viewer.c, k)
					w := parse(viewer.c.page(at))
					if w.title == "" {
						t.Fatalf("no warning at %s", at)
					}
					code := regexp.MustCompile(`ORD-\d+`)
					fmt.Fprintf(&table, "| %s | %s | %s | %s | %s | %s |\n", state.name, diff.name, viewer.name, code.ReplaceAllString(w.title, "ORD-x"),
						code.ReplaceAllString(strings.Join(w.text, " "), "ORD-x"), regexp.MustCompile(`\?id=\d+`).ReplaceAllString(w.href, ""))
					all := strings.Join(w.text, " ")
					switch state.name {
					case "cancelled", "voided", "refunded in full":
						if all != "If the customer is taking it, ring it up as a new sale." {
							t.Errorf("a sale that is gone says %q", all)
						}
					}
					if strings.Contains(all, "what is missing") != (diff.name == "more items" || diff.name == "other items") && state.name[0] != 'c' && !strings.Contains(w.title, "can’t be paid") &&
						!slices.Contains([]string{"voided", "refunded in full"}, state.name) {
						t.Errorf("%s: %q", diff.name, all)
					}
					do(t, viewer.c, order, at, w)
				})
			}
		}
	}
	for _, what := range []string{"ask an owner or admin", "cancel the order", "fulfil, then refund", "fulfil, refund all, ring up again", "refund an item", "refund all, ring up again",
		"invoice, then payment", "record payment", "correct payment", "ring up"} {
		if done[what] == 0 {
			t.Errorf("nothing said to %s, so it was not tried", what)
		}
	}
	t.Logf("done: %v", done)
	if f := os.Getenv("RECEIPT_WARNINGS"); f != "" {
		if err := os.WriteFile(f, []byte(table.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
