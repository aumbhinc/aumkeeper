package handlers

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html/template"
	"log"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/api"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/posreport"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
	"aumkeeper/internal/sheetimport"
)

type noProducts struct{ repository.ProductRepository }

func (noProducts) List(context.Context, int) ([]domain.Product, error) { return nil, nil }

type noLedger struct{ repository.LedgerRepository }

func (noLedger) List(context.Context, int, time.Time, time.Time) ([]domain.LedgerEntry, error) {
	return nil, nil
}

func registerReportPage(t *testing.T, read func([]byte, posreport.Options) (posreport.Report, error)) func(fields map[string]string) (int, string) {
	t.Helper()
	tpl := template.New("").Funcs(api.FuncMap())
	template.Must(tpl.ParseGlob("../templates/*.html"))
	template.Must(tpl.ParseGlob("../templates/partials/*.html"))
	h := NewRegisterReportHandler(render.NewRenderer(tpl, false), services.NewProductService(noProducts{}), services.NewLedgerService(noLedger{}, nil), nil)
	h.read = read
	owner := domain.Account{User: domain.User{ID: 1}, Workspace: &domain.Workspace{ID: 1}, Role: domain.RoleOwner}
	return func(fields map[string]string) (int, string) {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		for k, v := range fields {
			mw.WriteField(k, v)
		}
		f, _ := mw.CreateFormFile("file", "report.csv")
		f.Write([]byte("secret-cell"))
		mw.Close()
		r := httptest.NewRequest(http.MethodPost, "/register-report", &body)
		r.Header.Set("Content-Type", mw.FormDataContentType())
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r.WithContext(WithAccount(r.Context(), owner)))
		return rec.Code, rec.Body.String()
	}
}

// When a column isn't recognised the owner picks it, and their answers reach
// the reader. The page asks for the file again instead of carrying it.
func TestRegisterReportAsksForColumns(t *testing.T) {
	var got posreport.Options
	post := registerReportPage(t, func(_ []byte, opt posreport.Options) (posreport.Report, error) {
		got = opt
		if _, ok := opt.Columns[posreport.FieldNet]; !ok {
			return posreport.Report{}, &posreport.NeedColumns{Problem: posreport.NoSales, Message: "No sales column was found.",
				Headers: []string{"Thing", "", `<b>Blorp</b>`}, Guess: []posreport.Column{{Field: posreport.FieldName, Index: 1}, {Field: posreport.FieldQty, Index: 1}}}
		}
		return posreport.Report{Kind: posreport.ItemSales, Lines: []posreport.Line{{Name: "Mug", NetCents: 1250}}}, nil
	})
	code, body := post(map[string]string{"col-name": "0", "col-code": "9999", "col-tax": "-1", "dates": "day", "sheet": " Sales "})
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	if got.Columns[posreport.FieldName] != 0 || got.Columns[posreport.FieldTax] != -1 || len(got.Columns) != 2 || got.DayFirst == nil || !*got.DayFirst || got.Sheet != "Sales" || got.Exponent != 2 {
		t.Errorf("options %+v", got)
	}
	for _, want := range []string{
		"No sales column was found.", `name="col-net"`, `<option value="2">&lt;b&gt;Blorp&lt;/b&gt;</option>`,
		`<option value="1">Column 2</option>`, `<option value="1" selected>Column 2</option>`, `<option value="-1" selected>Not in the file</option>`, `<option value="0" selected>Thing</option>`, "choose the same file again", `value="Sales"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, "secret-cell") {
		t.Error("the page carries the file")
	}
	if code, body = post(map[string]string{"col-net": "2"}); code != http.StatusOK || !strings.Contains(body, "$12.50") || strings.Contains(body, `name="col-net"`) {
		t.Errorf("after choosing: %d", code)
	}
}

// Only the reader's own sentences are shown, and nothing of the file is
// logged.
func TestRegisterReportUnreadableFile(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	for _, tc := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("%w: this is a PDF. Export it as CSV", sheetimport.ErrUnreadable), "The file could not be read: this is a PDF. Export it as CSV. Nothing was saved."},
		{posreport.ErrNoSheet, "no sheet with that name"},
		{errors.New("row 3: secret-cell"), "could not be read as a sales report"},
	} {
		code, body := registerReportPage(t, func([]byte, posreport.Options) (posreport.Report, error) { return posreport.Report{}, tc.err })(nil)
		if code != http.StatusBadRequest || !strings.Contains(body, tc.want) || strings.Contains(body, "secret-cell") {
			t.Errorf("%v: %d", tc.err, code)
		}
	}
	if logged.Len() > 0 {
		t.Errorf("logged %q", logged.String())
	}
}

// A currency without decimals: the report counts whole units, which are not
// hundredths.
func TestRegisterReportWholeCurrency(t *testing.T) {
	cur := currency.Currency{Code: "XYZ", Symbol: "XYZ ", Decimals: 0}
	cost := int64(2100)
	rep := posreport.Report{Kind: posreport.ItemSales, Lines: []posreport.Line{{Name: "Bento", QtyMilli: 3000, NetCents: 3600, CostCents: &cost}}}
	v := registerResult(posreport.Analyze(posreport.Input{Report: rep}), rep, cur)
	if v.Figures[0].Value != "XYZ 3,600" || v.Figures[1].Value != "XYZ 2,100" || v.Figures[2].Value != "XYZ 1,500" {
		t.Errorf("figures %+v", v.Figures)
	}
	if v.Figures[3].Value != "Not estimated" {
		t.Errorf("net profit without days: %+v", v.Figures[3])
	}
}

func TestRegisterWordsPercent(t *testing.T) {
	for bp, want := range map[int64]string{999: "9.9%", 1000: "10%", 0: "0%", 5: "0%", -5: "−0.1%", -2000: "−20%", 6655: "66.5%"} {
		if got := (registerWords{}).percent(bp); got != want {
			t.Errorf("%d: %s, want %s", bp, got, want)
		}
	}
}

// What may make the figures wrong stands beside them, and the sales card
// doesn't claim more than the file says.
func TestRegisterReportCautions(t *testing.T) {
	_, body := registerReportPage(t, func(_ []byte, opt posreport.Options) (posreport.Report, error) {
		return posreport.Read([]byte("Item,Qty,Gross,Tax,Total Cost\nMug,2,20.00,1.60,8.00\n"), opt)
	})(nil)
	for _, want := range []string{
		`<div class="banner warn">The file has no discounts column, so sales are &#34;Gross&#34;, before any discounts.</div>`,
		"Before any discounts. The file doesn&#39;t say if tax is in it.", "The file leaves something open",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, "After discounts, before tax") {
		t.Error("the sales card says what the file doesn't")
	}
}

type someProducts struct {
	repository.ProductRepository
	list []domain.Product
}

func (p someProducts) List(context.Context, int) ([]domain.Product, error) { return p.list, nil }

// A dish is cooked when it's ordered, so a day's report never asks the owner
// to count it (#1158). A counted product the register sold past its count
// still gets the hint.
func TestRegisterReportDishNotCounted(t *testing.T) {
	h := NewRegisterReportHandler(nil, services.NewProductService(someProducts{list: []domain.Product{
		{ID: 1, Name: "Fried chicken", SKU: "FC", Price: 9, Cost: 3, MadeToOrder: true},
		{ID: 2, Name: "Soda", SKU: "SODA", Price: 2, Cost: 1, StockQuantity: 3},
	}}), nil, nil)
	items, err := h.items(context.Background(), 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	if items[0].Stock != posreport.StockNotTracked {
		t.Errorf("dish stock = %v, want not tracked", items[0].Stock)
	}
	if items[1].Stock != posreport.StockCounted {
		t.Errorf("soda stock = %v, want counted", items[1].Stock)
	}
	day := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	res := posreport.Analyze(posreport.Input{Items: items, Report: posreport.Report{From: day, To: day, Lines: []posreport.Line{
		{Row: 1, Date: day, Code: "FC", Name: "Fried chicken", QtyMilli: 40_000, NetCents: 36_000},
		{Row: 2, Date: day, Code: "SODA", Name: "Soda", QtyMilli: 5_000, NetCents: 1_000},
	}}})
	if len(res.StockHints) != 1 || res.StockHints[0].ItemID != 2 {
		t.Errorf("stock hints = %+v, want only the soda", res.StockHints)
	}
}
