package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"aumkeeper/internal/domain"
)

var (
	nepal = Business{Country: "NP", Currency: "NPR"}
	usa   = Business{Country: "US", Currency: "USD"}
)

// recordingClaude is the real client against a stand-in API that gives
// answer. prompts holds the system and message text of each request.
func recordingClaude(t *testing.T, answer string) (c *Claude, prompts *[]string) {
	t.Helper()
	prompts = &[]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		type block struct {
			Text string `json:"text"`
		}
		var req struct {
			System   []block `json:"system"`
			Messages []struct {
				Content []block `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Errorf("request not JSON: %v", err)
		}
		var b strings.Builder
		for _, s := range req.System {
			b.WriteString(s.Text + "\n")
		}
		for _, m := range req.Messages {
			for _, s := range m.Content {
				b.WriteString(s.Text + "\n")
			}
		}
		*prompts = append(*prompts, b.String())
		text, _ := json.Marshal(answer)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":`+string(text)+`}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	t.Cleanup(srv.Close)
	return &Claude{client: anthropic.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("test-key"), option.WithMaxRetries(0)), model: DefaultModel}, prompts
}

// Every signed-in request says which currency the amounts are in, and only
// a dollar business is told dollars (#1342).
func TestEveryRequestCarriesTheCurrency(t *testing.T) {
	img := domain.ProductImage{ContentType: "image/png", Data: []byte("x")}
	for name, call := range map[string]func(*Claude, Business) error{
		"command": func(c *Claude, b Business) error {
			_, err := c.Interpret(context.Background(), Input{Command: "sold 2 teas", Today: "2026-12-22", Business: b})
			return err
		},
		"invoice photo": func(c *Claude, b Business) error {
			_, err := c.InvoicePhoto(context.Background(), b, img)
			if errors.Is(err, ErrUnreadable) {
				return nil
			}
			return err
		},
		"product photo": func(c *Claude, b Business) error {
			_, err := c.ProductPhoto(context.Background(), b, img)
			return err
		},
		"question": func(c *Claude, b Business) error {
			_, err := c.Guide(WithWorkspaceContext(context.Background(), WorkspaceContext{WorkspaceID: 1, Business: b}), "price?", false)
			return err
		},
		"field draft": func(c *Claude, b Business) error {
			_, err := c.Guide(WithWorkspaceContext(context.Background(), WorkspaceContext{WorkspaceID: 1, Business: b}), "price?", true)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			c, prompts := recordingClaude(t, `{}`)
			if err := call(c, nepal); err != nil {
				t.Fatal(err)
			}
			if err := call(c, usa); err != nil {
				t.Fatal(err)
			}
			np, us := (*prompts)[0], (*prompts)[1]
			for _, want := range []string{"Nepal", "NPR (Nepalese rupee)", "Rs 12,34,567.50", "Never convert", "benchmarks from another country"} {
				if !strings.Contains(np, want) {
					t.Errorf("NPR prompt lacks %q:\n%s", want, np)
				}
			}
			if l := strings.ToLower(np); strings.Contains(l, "dollar") || strings.Contains(np, "USD") || strings.Contains(np, "United States") {
				t.Errorf("NPR prompt speaks of dollars:\n%s", np)
			}
			if !strings.Contains(us, "USD (US dollar)") || !strings.Contains(us, "$1,234,567.50") ||
				strings.Contains(us, "NPR") || strings.Contains(us, "benchmarks") {
				t.Errorf("USD prompt:\n%s", us)
			}
		})
	}
}

// The sentences about dollars read for a US business as they always did.
func TestDollarPromptsKeepTheirWords(t *testing.T) {
	for prompt, want := range map[string]string{
		systemPrompt(usa):       "unit_cost, the cost in dollars of one counted item.",
		invoicePhotoPrompt(usa): "cost of one quantity as printed, in dollars without a currency sign, like 6.50.",
		photoPrompt(usa):        "a clearly marked USD retail price (decimal without currency).",
	} {
		if !strings.Contains(prompt, want) || strings.Contains(prompt, "%!") {
			t.Errorf("prompt lacks %q:\n%s", want, prompt)
		}
	}
}

func TestForeignCurrency(t *testing.T) {
	for _, c := range []struct {
		b        Business
		reported string
		amount   string
		want     string
	}{
		{nepal, "", "50.00", ""}, {nepal, "NPR", "50", ""}, {nepal, "npr", "Rs. 50", ""}, {nepal, "Rs", "₨50", ""},
		{nepal, "USD", "50", "USD"}, {nepal, "", "$6.50", "USD"}, {nepal, "", "USD 6.50", "USD"},
		{nepal, "OTHER", "50", "OTHER"}, {nepal, "INR", "50", "INR"}, {nepal, "", "₹50", "OTHER"},
		{usa, "", "$6.50", ""}, {usa, "USD", "6.50", ""}, {usa, "$", "6.50", ""}, {Business{}, "USD", "$6.50", ""},
		{usa, "NPR", "50", "NPR"}, {usa, "", "Rs 50", "NPR"}, {usa, "", "€5", "OTHER"},
		{usa, "", "12,5O", ""}, {usa, "", "abc", ""}, // unreadable, not foreign
		{Business{Country: "XX", Currency: "XYZ"}, "XYZ", "5", ""}, {Business{Country: "XX", Currency: "XYZ"}, "USD", "5", "USD"},
	} {
		if got := c.b.foreignCurrency(c.reported, "1", c.amount); got != c.want {
			t.Errorf("%s: reported %q, amount %q = %q, want %q", c.b.Currency, c.reported, c.amount, got, c.want)
		}
	}
}

func TestInvoicePhotoCurrency(t *testing.T) {
	photo := func(code, cost, total string) []byte {
		return []byte(`{"supplier":"S","invoice_number":"1","subtotal":"","total":"` + total + `","currency":"` + code + `","uncertain":[],
			"lines":[{"description":"Rice","quantity":2,"pack_size":0,"unit_cost":"` + cost + `","line_total":"","uncertain":[]}]}`)
	}
	for name, c := range map[string]struct {
		b    Business
		raw  []byte
		says string
	}{
		"dollars in Nepal":            {nepal, photo("USD", "6.50", "13.00"), "USD (US dollar), but your business works in NPR"},
		"a dollar sign left in Nepal": {nepal, photo("", "$6.50", "13.00"), "USD (US dollar), but your business works in NPR"},
		"mixed signs":                 {nepal, photo("NPR", "6.50", "$13.00"), "USD (US dollar)"},
		"rupees in the US":            {usa, photo("NPR", "650", "1300"), "NPR (Nepalese rupee), but your business works in USD"},
		"unknown currency":            {usa, photo("OTHER", "6.50", "13.00"), "in another currency"},
	} {
		d, err := CheckInvoicePhoto(c.raw, c.b)
		var ask *CurrencyQuestion
		if !errors.As(err, &ask) || !strings.Contains(ask.Message, c.says) || !strings.HasSuffix(ask.Message, "?") || len(d.Lines) != 0 {
			t.Errorf("%s: %+v, %v", name, d, err)
		}
	}
	for _, code := range []string{"", "NPR"} {
		d, err := CheckInvoicePhoto(photo(code, "Rs. 1,23,456.50", "300000"), nepal)
		if err != nil || d.Currency != "NPR" || *d.Lines[0].UnitCost != 12345650 {
			t.Fatalf("%q: %+v, %v", code, d, err)
		}
		if len(d.Problems) != 1 || !strings.Contains(d.Problems[0], "add up to Rs 2,46,913.00, but the total reads Rs 3,00,000.00") {
			t.Errorf("problems %v", d.Problems)
		}
	}
}

func TestPriceTagCurrency(t *testing.T) {
	got, err := checkProductPhoto(`{"name":"Tea","price":"4.50","price_currency":"USD","currency":"USD","question":"hi"}`, nepal)
	if err != nil || got["price"] != "" || got["currency"] != "" || got["name"] != "Tea" || !strings.Contains(got["question"], "NPR (Nepalese rupee)") {
		t.Errorf("dollar tag in Nepal: %v %v", got, err)
	}
	if err := CheckPhotoFields(got); err != nil {
		t.Error(err)
	}
	// The model may leave the price out and only report the currency.
	if got, _ := checkProductPhoto(`{"name":"Tea","price":"","price_currency":"NPR"}`, usa); got["question"] == "" {
		t.Errorf("rupee tag in the US: %v", got)
	}
	got, err = checkProductPhoto(`{"name":"Tea","price":"450","price_currency":""}`, nepal)
	if err != nil || got["price"] != "450" || got["currency"] != "NPR" || got["question"] != "" {
		t.Errorf("unmarked tag: %v %v", got, err)
	}
	if err := CheckPhotoFields(got); err != nil {
		t.Error(err)
	}
	if CheckPhotoFields(map[string]string{"price": "4", "question": "In what?"}) == nil {
		t.Error("a price with an open currency question was accepted")
	}
}

// A command or pasted invoice in another currency is a question on both
// paths: answered directly, and through the supplier_invoice tool.
func TestCommandInAnotherCurrencyAsks(t *testing.T) {
	const invoice = `{"intent":"supplier_invoice","question":"","sale":{"lines":[],"customer":"","payment":""},
		"invoice":{"supplier":"S","lines":[{"description":"Green Tea","quantity":1,"unit_cost":6.5,"units_per_case":0}]},"period":"","currency":"%"}`
	const sale = `{"intent":"record_sale","question":"","sale":{"lines":[{"product":"Green Tea","quantity":2}],"customer":"","payment":""},
		"invoice":{"supplier":"","lines":[]},"period":"","currency":"%"}`
	for _, c := range []struct {
		b                Business
		answer, currency string
		kind             Kind
	}{
		{nepal, invoice, "USD", KindClarify}, {usa, invoice, "NPR", KindClarify}, {nepal, sale, "USD", KindClarify}, {usa, sale, "NPR", KindClarify},
		{nepal, invoice, "NPR", KindInvoiceDraft}, {nepal, invoice, "", KindInvoiceDraft}, {usa, invoice, "USD", KindInvoiceDraft},
		{nepal, sale, "NPR", KindSaleDraft}, {usa, sale, "", KindSaleDraft},
	} {
		actor := owner
		actor.Business = c.b
		rt := router(&fakeModel{answer: strings.Replace(c.answer, "%", c.currency, 1)}, twoShops())
		direct := rt.Route(context.Background(), actor, Command{Text: "x"})
		proposed := rt.RouteProposal(context.Background(), actor, Command{Text: "x"})
		if proposed.Call != nil {
			var err error
			if proposed, err = rt.RunTool(context.Background(), actor, proposed.Call.Name, proposed.Call.Input); err != nil {
				t.Fatal(err)
			}
		}
		for _, got := range []Result{direct, proposed} {
			if got.Kind != c.kind || (c.kind == KindClarify && (got.Sale != nil || got.Invoice != nil || !strings.Contains(got.Message, "does not convert"))) {
				t.Errorf("%s business, %q: %+v", c.b.Currency, c.currency, got)
			}
			if got.Invoice != nil && got.Invoice.Currency != c.b.Currency {
				t.Errorf("invoice draft currency %q", got.Invoice.Currency)
			}
		}
	}
}
