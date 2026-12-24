package main

// Aum in the business's own currency (#1342), from the HTTP route to the
// database: the real Claude client talks to a stand-in API, so what is
// checked is the request it sends and what the app does with a given
// answer, not how a real model behaves.

import (
	"bytes"
	"context"
	"encoding/json"
	"html"
	"html/template"
	"image"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/chromedp/chromedp"
	"github.com/jackc/pgx/v5/pgxpool"

	"aumkeeper/api"
	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/assistant"
	aumtools "aumkeeper/internal/aum"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// currencyShop is one business wired to the command and photo routes.
type currencyShop struct {
	t      *testing.T
	pool   *pgxpool.Pool
	acct   domain.Account
	routes http.Handler
	answer *string // what the stand-in model says next
	sent   *string // the last request body it got
}

func (s currencyShop) do(req *http.Request) (int, map[string]any) {
	s.t.Helper()
	rec := httptest.NewRecorder()
	s.routes.ServeHTTP(rec, req.WithContext(handlers.WithAccount(req.Context(), s.acct)))
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		s.t.Fatalf("%s: %d %s", req.URL, rec.Code, rec.Body)
	}
	return rec.Code, out
}

func (s currencyShop) post(path, body string) (int, map[string]any) {
	s.t.Helper()
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if strings.HasPrefix(path, "/assistant/tools/") {
		req.Header.Set("Idempotency-Key", "currency-"+path[len("/assistant/tools/"):])
	}
	return s.do(req)
}

func (s currencyShop) photo(path string) (int, map[string]any) {
	s.t.Helper()
	return s.do(s.photoRequest(path))
}

// upload is photo for a route that answers with a page.
func (s currencyShop) upload(path string) *httptest.ResponseRecorder {
	s.t.Helper()
	req := s.photoRequest(path)
	rec := httptest.NewRecorder()
	s.routes.ServeHTTP(rec, req.WithContext(handlers.WithAccount(req.Context(), s.acct)))
	return rec
}

func (s currencyShop) photoRequest(path string) *http.Request {
	s.t.Helper()
	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	f, err := m.CreateFormFile("image", "photo.png")
	if err != nil {
		s.t.Fatal(err)
	}
	if err := png.Encode(f, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
		s.t.Fatal(err)
	}
	m.Close()
	req := httptest.NewRequest("POST", path, &b)
	req.Header.Set("Content-Type", m.FormDataContentType())
	return req
}

// records counts what a refused document must not add to.
func (s currencyShop) records() (n int) {
	s.t.Helper()
	if err := s.pool.QueryRow(context.Background(), `SELECT (SELECT COUNT(*) FROM assistant_drafts WHERE workspace_id = $1)
		+ (SELECT COUNT(*) FROM stock_receipts WHERE workspace_id = $1) + (SELECT COUNT(*) FROM products WHERE workspace_id = $1)
		+ (SELECT COUNT(*) FROM orders WHERE workspace_id = $1)`, s.acct.Workspace.ID).Scan(&n); err != nil {
		s.t.Fatal(err)
	}
	return n
}

const (
	noSale    = `"sale":{"lines":[],"customer":"","payment":""}`
	noInvoice = `"invoice":{"supplier":"","lines":[]}`
)

func TestAumAnswersInTheBusinessCurrency(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "aum_currency")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	products := services.NewProductService(repository.NewProductRepository(repos))
	dash := repository.NewDashboardRepository(repos)

	open := func(email, country, code string) currencyShop {
		acct := newAccount(t, ctx, pool, email)
		if _, err := pool.Exec(ctx, `UPDATE workspaces SET country = $2, currency = $3, sales_tax_rate = 0 WHERE id = $1`, acct.Workspace.ID, country, code); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE subscriptions SET status = 'active', plan = 'intelligent' WHERE workspace_id = $1`, acct.Workspace.ID); err != nil {
			t.Fatal(err)
		}
		// As a request loads it, so the session carries the currency.
		hash := []byte("session-" + email)
		if err := accounts.CreateSession(ctx, acct.User.ID, hash, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		acct, err := accounts.AccountBySession(ctx, hash, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := products.CreateProductAs(ctx, domain.Product{WorkspaceID: acct.Workspace.ID, SKU: "TEA", Name: "Tea", Unit: "each",
			Price: 50, Cost: 20, StockQuantity: 10, Status: domain.ProductStatusActive}, acct.User); err != nil {
			t.Fatal(err)
		}
		s := currencyShop{t: t, pool: pool, acct: acct, answer: new(string), sent: new(string)}
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			*s.sent = string(raw)
			text, _ := json.Marshal(*s.answer)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":`+string(text)+`}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
		}))
		t.Cleanup(api.Close)
		model := assistant.NewClaude("test-key", "", option.WithBaseURL(api.URL))
		router := &assistant.Router{Model: model, Catalog: products, Profits: dash.(assistant.ProfitReader), Location: time.UTC}
		drafts := &services.SaleDrafts{Drafts: repository.NewAssistantDrafts(repos),
			Orders: services.NewOrderService(repository.NewOrderRepository(repos), time.UTC), Products: products}
		registry, err := newAumRegistry(drafts, products, pool, nil, aumtools.AssistantTools(router, model)...)
		if err != nil {
			t.Fatal(err)
		}
		exec := &aumtools.Executor{Tools: registry, Store: aumtools.NewPGStore(pool), Plans: services.AumPlans{
			Subs: repository.NewSubscriptionRepository(repos), Ents: services.NewEntitlementService(repository.NewEntitlementRepository(repos))}}
		h := handlers.NewAssistantHandler(router)
		h.Drafts, h.Exec = drafts, exec
		mux := http.NewServeMux()
		mux.Handle("POST /assistant/command", h)
		mux.HandleFunc("POST /assistant/drafts/{id}/{action}", h.ServeDraft)
		mux.HandleFunc("POST /assistant/tools/{tool}", (&handlers.AumToolsHandler{Exec: exec}).ServeRun)
		mux.Handle("POST "+handlers.InvoicePhotoPath, handlers.WithIdempotencyKey(handlers.InvoicePhotoHandler(handlers.ExecInvoicePhoto(exec))))
		mux.Handle("POST /assistant/product-photo", handlers.WithIdempotencyKey(handlers.ProductPhotoHandler(handlers.ExecProductPhoto(exec))))
		mux.Handle("/start/", handlers.WithIdempotencyKey(&handlers.GoOnlineHandler{DB: pool, Products: products, Draft: handlers.ExecProductPhoto(exec)}))
		s.routes = mux
		return s
	}
	np := open("owner@kathmandu.example", "NP", "NPR")
	us := open("owner@chicago.example", "US", "USD")

	invoiceAnswer := func(code string) string {
		return `{"intent":"supplier_invoice","question":"",` + noSale + `,"invoice":{"supplier":"S","lines":[{"description":"Tea","quantity":5,"unit_cost":30,"units_per_case":0}]},"period":"","currency":"` + code + `"}`
	}
	photoAnswer := func(code string) string {
		return `{"supplier":"S","invoice_number":"1","subtotal":"","total":"150.00","currency":"` + code + `","uncertain":[],
			"lines":[{"description":"Tea","quantity":5,"pack_size":0,"unit_cost":"30.00","line_total":"150.00","uncertain":[]}]}`
	}

	t.Run("sold 2 teas for 50 rupees each", func(t *testing.T) {
		*np.answer = `{"intent":"record_sale","question":"","sale":{"lines":[{"product":"tea","quantity":2}],"customer":"","payment":"cash"},` + noInvoice + `,"period":"","currency":"NPR"}`
		code, r := np.post("/assistant/command", `{"text":"Sold 2 teas for 50 rupees each, cash"}`)
		if !strings.Contains(*np.sent, "NPR (Nepalese rupee)") || strings.Contains(strings.ToLower(*np.sent), "dollar") {
			t.Errorf("model request: %s", *np.sent)
		}
		d, _ := r["draft"].(map[string]any)
		if code != 200 || r["kind"] != "sale_draft" || d["currency"] != "NPR" || d["total"] != 10000.0 {
			t.Fatalf("%d %v", code, r)
		}
		path := "/assistant/drafts/" + itoa(int(d["id"].(float64))) + "/confirm"
		// An approval of other figures is told today's total in rupees.
		if code, r := np.post(path, `{"version":1,"quote":"old"}`); code != 409 || !strings.Contains(r["message"].(string), "The total is now Rs 100.00.") {
			t.Errorf("stale confirm: %d %v", code, r)
		}
		quote, _ := json.Marshal(d["quote"])
		if code, r := np.post(path, `{"version":1,"quote":`+string(quote)+`}`); code != 200 || r["message"] != "Sale recorded." {
			t.Fatalf("confirm: %d %v", code, r)
		}
	})

	t.Run("profit matches the dashboard", func(t *testing.T) {
		*np.answer = `{"intent":"gross_profit","question":"",` + noSale + `,` + noInvoice + `,"period":"this_month","currency":""}`
		_, r := np.post("/assistant/command", `{"text":"How much profit did I make this month?"}`)
		p, _ := r["profit"].(map[string]any)
		ov, err := services.NewDashboardService(dash, services.NewTimeClockService(repository.NewStaffRepository(repos), repository.NewTimeEntryRepository(repos)), time.UTC).
			Overview(ctx, np.acct.Workspace.ID, true)
		if err != nil || ov.Profit == nil {
			t.Fatalf("dashboard: %+v %v", ov, err)
		}
		want, ok := ov.Profit.GrossProfit()
		if !ok || want != 6000 || p["gross_profit"] != float64(want) || p["currency"] != "NPR" {
			t.Fatalf("dashboard %d (%v), Aum %v", want, ok, r)
		}
		if msg := r["message"].(string); !strings.Contains(msg, "Rs 60.00 on Rs 100.00 of net sales") {
			t.Errorf("message %q", msg)
		}
	})

	t.Run("a document in another currency is a question and saves nothing", func(t *testing.T) {
		for _, c := range []struct {
			shop       currencyShop
			own, other string
		}{{np, "NPR", "USD"}, {us, "USD", "NPR"}} {
			before := c.shop.records()
			asked := func(what string, r map[string]any) {
				t.Helper()
				msg, _ := r["message"].(string)
				if !strings.Contains(msg, " is in "+c.other+" (") || !strings.HasSuffix(msg, "What are the amounts in "+c.own+"?") || r["draft"] != nil || r["invoice"] != nil {
					t.Errorf("%s in a %s business: %v", what, c.own, r)
				}
			}
			*c.shop.answer = invoiceAnswer(c.other)
			_, r := c.shop.post("/assistant/command", `{"text":"","invoice_text":"Tea x5 at 30"}`)
			if r["kind"] != "clarify" {
				t.Errorf("kind %v", r["kind"])
			}
			asked("typed invoice", r)
			*c.shop.answer = photoAnswer(c.other)
			code, r := c.shop.photo(handlers.InvoicePhotoPath)
			if code != http.StatusUnprocessableEntity {
				t.Errorf("photo status %d", code)
			}
			asked("invoice photo", r)
			*c.shop.answer = `{"name":"Biscuits","price":"30","price_currency":"` + c.other + `"}`
			if _, r := c.shop.photo("/assistant/product-photo"); r["price"] != nil || r["name"] != "Biscuits" || !strings.Contains(r["question"].(string), "is in "+c.other) {
				t.Errorf("price tag: %v", r)
			}
			// The tool called directly refuses it too.
			_, res := c.shop.post("/assistant/tools/supplier_invoice", `{"supplier":"S","lines":[{"description":"Tea","quantity":1,"unit_cost_cents":3000}],"currency":"`+c.other+`"}`)
			out, _ := res["output"].(map[string]any)
			result, _ := out["result"].(map[string]any)
			asked("tool", result)
			if n := c.shop.records(); n != before {
				t.Errorf("%s business: %d records, were %d", c.own, n, before)
			}
		}
	})

	t.Run("a document in its own currency, marked or not, is read", func(t *testing.T) {
		for _, c := range []struct {
			shop       currencyShop
			own, price string
		}{{np, "NPR", "Rs 50.00"}, {us, "USD", "$50.00"}} {
			for _, code := range []string{"", c.own} {
				*c.shop.answer = invoiceAnswer(code)
				_, r := c.shop.post("/assistant/command", `{"text":"","invoice_text":"Tea x5 at 30"}`)
				inv, _ := r["invoice"].(map[string]any)
				if r["kind"] != "invoice_draft" || inv["currency"] != c.own || !strings.Contains(inv["lines"].([]any)[0].(map[string]any)["check"].(string), c.price) {
					t.Errorf("typed %q: %v", code, r)
				}
				*c.shop.answer = photoAnswer(code)
				status, r := c.shop.photo(handlers.InvoicePhotoPath)
				if d, _ := r["draft"].(map[string]any); status != 200 || d["currency"] != c.own {
					t.Errorf("photo %q: %d %v", code, status, r)
				}
			}
		}
	})

	// The model says every amount is in the business's currency, or names
	// none; the owner's own words say otherwise.
	t.Run("another currency in the owner's words is a question whatever the model says", func(t *testing.T) {
		sale := `{"intent":"record_sale","question":"","sale":{"lines":[{"product":"tea","quantity":2}],"customer":"","payment":"cash"},` + noInvoice + `,"period":"","currency":""}`
		for _, c := range []struct {
			shop             currencyShop
			answer, own, cmd string
			asks             bool
		}{
			{np, sale, "NPR", `{"text":"Sold 2 teas for $50"}`, true},
			{np, invoiceAnswer("NPR"), "NPR", `{"text":"","invoice_text":"Tea x5 $30.00"}`, true},
			{us, sale, "USD", `{"text":"Sold 2 teas for Rs 50"}`, true},
			{us, invoiceAnswer("USD"), "USD", `{"text":"","invoice_text":"Tea x5 C$30"}`, true},
			{np, sale, "NPR", `{"text":"Sold 2 teas for Rs 50"}`, false},
			{us, sale, "USD", `{"text":"Sold 2 teas for $50"}`, false},
		} {
			before := c.shop.records()
			*c.shop.answer = c.answer
			_, r := c.shop.post("/assistant/command", c.cmd)
			if msg, _ := r["message"].(string); c.asks && (r["kind"] != "clarify" || !strings.HasSuffix(msg, "What are the amounts in "+c.own+"?") || c.shop.records() != before) {
				t.Errorf("%s: %v", c.cmd, r)
			}
			if !c.asks && r["kind"] != "sale_draft" {
				t.Errorf("%s: %v", c.cmd, r)
			}
		}
	})

	t.Run("going online asks about a price tag in another currency", func(t *testing.T) {
		page := func(s currencyShop, method, target string, form url.Values) (int, string) {
			t.Helper()
			req := httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
			if form != nil {
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			}
			rec := httptest.NewRecorder()
			s.routes.ServeHTTP(rec, req.WithContext(handlers.WithAccount(req.Context(), s.acct)))
			return rec.Code, html.UnescapeString(rec.Body.String())
		}
		for _, c := range []struct {
			shop       currencyShop
			code, asks string
		}{
			{np, "USD", "That price tag is in USD (US dollar), but your business works in NPR (Nepalese rupee). The price is left blank, and Aum does not convert money. What is the price in NPR?"},
			{us, "NPR", "That price tag is in NPR (Nepalese rupee), but your business works in USD (US dollar). The price is left blank, and Aum does not convert money. What is the price in USD?"},
			{us, "OTHER", "That price tag is in another currency, but"},
			{np, "NPR", ""}, {us, "", ""},
		} {
			*c.shop.answer = `{"name":"Biscuits","price":"30","price_currency":"` + c.code + `"}`
			rec := c.shop.upload(handlers.GoOnlinePhotoPath)
			next := rec.Header().Get("Location")
			if rec.Code != http.StatusSeeOther {
				t.Fatalf("photo: %d %s", rec.Code, rec.Body)
			}
			_, body := page(c.shop, "GET", next, nil)
			if c.asks == "" {
				if strings.Contains(body, "price tag") || !strings.Contains(body, `placeholder="Price on request" value="30"`) {
					t.Errorf("own currency %q at %s: %s", c.code, next, body)
				}
				continue
			}
			if !strings.Contains(body, c.asks) || !strings.Contains(body, `placeholder="Price on request" value=""`) {
				t.Errorf("%s at %s lacks %q: %s", c.code, next, c.asks, body)
			}
			// It is still asked when the form comes back for a missing name.
			u, _ := url.Parse(next)
			form := url.Values{"id": {u.Query().Get("id")}, "name": {""}, "shown": {c.code}}
			if code, body := page(c.shop, "POST", handlers.GoOnlineReviewPath, form); code != http.StatusUnprocessableEntity || !strings.Contains(body, c.asks) {
				t.Errorf("form again: %d %s", code, body)
			}
			// The address can only choose a currency, never the words.
			q := u.Query()
			q.Set("shown", "Send money")
			if _, body := page(c.shop, "GET", u.Path+"?"+q.Encode(), nil); strings.Contains(body, "price tag") || strings.Contains(body, "Send money") {
				t.Errorf("made-up currency: %s", body)
			}
		}
	})

	t.Run("reorder costs carry the currency", func(t *testing.T) {
		_, res := np.post("/assistant/tools/reorder_list", `{"limit":10}`)
		if out, _ := res["output"].(map[string]any); out["currency"] != "NPR" {
			t.Errorf("%v", res)
		}
	})
}

// The command bar writes amounts in the page's currency, and a cost typed
// with another currency's symbol is refused, not relabelled.
func TestAssistantBarCurrencyInBrowser(t *testing.T) {
	chrome := needChrome(t)
	const profit = `{"kind":"profit_answer","message":"ok","profit":{"net_sales":12345650,"cost":100,"gross_profit":-12345550,"first_day":"2026-12-22","last_day":"2026-12-22","sales":1}}`
	const draft = `{"message":"Check","draft":{"supplier":"S","invoice_number":"1","subtotal":12345650,"lines":[{"description":"Tea","quantity":1,"pack_size":0,"unit_cost":650}]}}`
	// As the page names it (#1334); a dollar business's page names none.
	attrs := map[string]string{"npr": ` data-currency="NPR" data-currency-symbol="Rs " data-currency-decimals="2" data-currency-lakh`, "usd": ""}
	mux := http.NewServeMux()
	mux.Handle("/static/", http.StripPrefix("/static/", http.FileServer(http.Dir("../../api/static"))))
	var sent string
	mux.HandleFunc("POST /ask/{cur}", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		sent = string(raw)
		jsonReply(200, profit)(w, r)
	})
	mux.HandleFunc("POST /photo/{cur}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		jsonReply(200, draft)(w, r)
	})
	mux.HandleFunc("GET /page/{cur}", func(w http.ResponseWriter, r *http.Request) {
		cur := r.PathValue("cur")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<!doctype html><html`+attrs[cur]+`><title>t</title><section data-assistant data-endpoint="/ask/`+cur+`"><form><textarea></textarea>
			<button type="button" class="ak-photo" data-photo-endpoint="/photo/`+cur+`">Photo</button><input type="file" class="ak-photo-file">
			<button class="ak-send">Send</button></form><div class="ak-result" tabindex="-1"></div></section><script src="/static/js/assistant.js"></script>`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	allocCtx, cancelAlloc := chromeAllocator(t.Context(), chrome)
	defer cancelAlloc()
	bctx, cancel := newChrome(t, allocCtx)
	defer cancel()

	for _, c := range []struct{ cur, sales, loss, own, line, foreign string }{
		{"npr", "Rs 1,23,456.50", "-Rs 1,23,455.50", "Rs. 1,250.50", "unit cost Rs 1250.50", "$6.50"},
		{"usd", "$123,456.50", "-$123,455.50", "$1,250.50", "unit cost $1250.50", "Rs 6.50"},
	} {
		const text = `document.querySelector(".ak-result").textContent`
		run := func(js string) {
			t.Helper()
			if err := chromedp.Run(bctx, chromedp.Evaluate(js+`; true`, nil)); err != nil {
				t.Fatal(err)
			}
		}
		wait := func(what string) {
			t.Helper()
			if err := waitTrue(bctx, text+`.includes(`+what+`)`, 10*time.Second); err != nil {
				var got string
				_ = chromedp.Run(bctx, chromedp.Evaluate(text, &got))
				t.Fatalf("%s: want %s in %q: %v", c.cur, what, got, err)
			}
		}
		if err := chromedp.Run(bctx, chromedp.Navigate(srv.URL+"/page/"+c.cur), chromedp.WaitVisible("textarea")); err != nil {
			t.Fatal(err)
		}
		run(`(() => { const d = new DataTransfer(); d.items.add(new File(["x"], "i.png", {type: "image/png"}));
			const f = document.querySelector(".ak-photo-file"); f.files = d.files; f.dispatchEvent(new Event("change")); })()`)
		wait(`"Subtotal ` + c.sales + `"`)
		cost := func(v string) {
			t.Helper()
			run(`document.querySelector('[aria-label^="Line 1 unit cost"]').value = "` + v + `"; document.querySelector(".ak-photo-form").requestSubmit()`)
		}
		sent = ""
		cost(c.foreign)
		wait(`"Line 1 needs"`)
		if sent != "" {
			t.Fatalf("%s: a cost of %s was sent: %s", c.cur, c.foreign, sent)
		}
		cost(c.own)
		wait(`"Net sales` + c.sales + `"`)
		wait(`"Gross profit` + c.loss + `"`)
		if !strings.Contains(sent, c.line) {
			t.Errorf("%s: sent %s, want %q", c.cur, sent, c.line)
		}
	}
}

// The sale card adds tax as a line, or says it is included when the prices
// already hold it, so what is shown always adds up to the total. It works
// with and without the server's tax_included and tax_name (#1339).
func TestSaleCardTaxInBrowser(t *testing.T) {
	chrome := needChrome(t)
	extra := map[string]string{"plain": ``, "named": `,"tax_name":"VAT"`, "included": `,"tax_included":true,"tax_name":"VAT"`, "unnamed": `,"tax_included":true`, "none": `,"tax_included":true`}
	mux := http.NewServeMux()
	mux.Handle("/static/", http.StripPrefix("/static/", http.FileServer(http.Dir("../../api/static"))))
	mux.HandleFunc("POST /ask/{case}", func(w http.ResponseWriter, r *http.Request) {
		c, tax, total := r.PathValue("case"), "1300", "11300"
		if strings.Contains(extra[c], "included") {
			total = "10000"
		}
		if c == "none" {
			tax = "0"
		}
		jsonReply(200, `{"kind":"sale_draft","message":"Check","draft":{"id":1,"version":1,"status":"open","payments":["cash"],"payment":"cash","quote":"q","can_confirm":true,
			"lines":[{"product_id":1,"name":"Tea","quantity":2,"unit":5000,"net":10000,"stock_before":5,"stock_after":3}],"subtotal":10000,"tax":`+tax+`,"total":`+total+extra[c]+`}}`)(w, r)
	})
	mux.HandleFunc("GET /page/{case}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<!doctype html><html><title>t</title><section data-assistant data-endpoint="/ask/`+r.PathValue("case")+`"><form><textarea></textarea>
			<button class="ak-send">Send</button></form><div class="ak-result" tabindex="-1"></div></section><script src="/static/js/assistant.js"></script>`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	allocCtx, cancelAlloc := chromeAllocator(t.Context(), chrome)
	defer cancelAlloc()
	bctx, cancel := newChrome(t, allocCtx)
	defer cancel()
	for c, want := range map[string]string{
		"plain":    "Subtotal $100.00|Sales tax $13.00|Total $113.00|",
		"named":    "Subtotal $100.00|VAT $13.00|Total $113.00|",
		"included": "Subtotal $100.00|Total $100.00|Includes VAT $13.00",
		"unnamed":  "Subtotal $100.00|Total $100.00|Includes sales tax $13.00",
		"none":     "Subtotal $100.00|Total $100.00|",
	} {
		var got string
		if err := chromedp.Run(bctx, chromedp.Navigate(srv.URL+"/page/"+c), chromedp.WaitVisible("textarea"),
			chromedp.Evaluate(`document.querySelector("textarea").value = "sell 2 teas"; document.querySelector("form").requestSubmit(); true`, nil),
			chromedp.WaitVisible(".ak-totals"),
			chromedp.Evaluate(`(() => { const u = document.querySelector(".ak-totals"), n = u.nextElementSibling;
				return [...u.children].map(l => [...l.children].map(x => x.textContent).join(" ")).join("|") + "|" + (n.matches("p") ? n.textContent : ""); })()`, &got)); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s: %q, want %q", c, got, want)
		}
	}
}

// The delivery example names a price in the business's own currency.
func TestAssistantBarExampleCurrency(t *testing.T) {
	tmpl := loadTemplates(t)
	byCurrency, err := api.CurrencyTemplates(tmpl)
	if err != nil {
		t.Fatal(err)
	}
	for price, set := range map[string]*template.Template{"$6.50": tmpl, "Rs 6.50": byCurrency["NPR"]} {
		var b strings.Builder
		if err := set.ExecuteTemplate(&b, "assistant_bar", map[string]any{"CanManage": true}); err != nil {
			t.Fatal(err)
		}
		if want := `data-example="Received 12 boxes of coffee beans from Rivera Wholesale at ` + price + ` each"`; !strings.Contains(b.String(), want) {
			t.Errorf("no %s in %s", want, b.String())
		}
	}
}
