package services

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"strings"

	"aumkeeper/internal/brand"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"

	"github.com/go-pdf/fpdf"
)

// InvoicePDF is a printable invoice.
type InvoicePDF struct {
	FileName string // e.g. "inv-0007-rivera-coffee.pdf"
	PDF      []byte
}

// InvoicePDF renders one invoice as a PDF, with business as the sender's
// name, in the workspace's currency and on its country's paper. It returns repository.ErrNotFound for an invoice that is
// not in the workspace.
func (s *InvoiceService) InvoicePDF(ctx context.Context, workspaceID, invoiceID int, business string) (InvoicePDF, error) {
	invoices, err := s.ListInvoices(ctx, workspaceID, invoiceID)
	if err != nil {
		return InvoicePDF{}, err
	}
	for _, inv := range invoices {
		if inv.ID != invoiceID {
			continue
		}
		// Read here so downloads, emails and automatic reminders all get it.
		country, code, err := s.repo.Locale(ctx, workspaceID)
		if err != nil {
			return InvoicePDF{}, fmt.Errorf("invoice currency: %w", err)
		}
		data, err := renderInvoice(currency.Locale{Country: country, Currency: code}, business, inv, s.Today(ctx), customerOutstanding(inv, invoices)...)
		if err != nil {
			return InvoicePDF{}, fmt.Errorf("render invoice: %w", err)
		}
		name := strings.ToLower(inv.Code())
		if slug := fileSlug(CustomerName(inv.Customer)); slug != "" {
			name += "-" + slug
		}
		return InvoicePDF{FileName: name + ".pdf", PDF: data}, nil
	}
	return InvoicePDF{}, repository.ErrNotFound
}

func renderInvoice(locale currency.Locale, business string, inv domain.Invoice, today interface{ Format(string) string }, outstanding ...domain.Invoice) ([]byte, error) {
	pdf := fpdf.New("P", "mm", paperSize(locale.Country), "")
	cur := currency.For(locale.Currency)
	money := cur.Format
	tr := pdf.UnicodeTranslatorFromDescriptor("")
	const (
		margin = 18.0
		day    = "Jan 2, 2006"
	)
	pageW, pageH := pdf.GetPageSize()
	contentW := pageW - 2*margin
	contentBottom := pageH - documentContentMargin
	from := oneLine(business, 80)
	if from == "" {
		from = "Invoice"
	}

	pdf.SetTitle(inv.Code()+" from "+from, true)
	pdf.SetCreator("AumKeeper", true)
	pdf.SetProducer("AumKeeper", false)
	pdf.SetMargins(margin, margin, margin)
	pdf.SetAutoPageBreak(true, documentContentMargin)
	pdf.SetFooterFuncLpi(func(lastPage bool) {
		drawDocumentFooter(pdf, margin, inv.Code()+" - order "+inv.Order.Code(), fmt.Sprintf("Page %d of {nb}", pdf.PageNo()), lastPage)
	})
	pdf.AliasNbPages("{nb}")
	pdf.AddPage()

	// Top band and heading.
	setFillColor(pdf, brand.Brand)
	pdf.Rect(0, 0, pageW, 2.5, "F")
	pdf.SetXY(margin, margin)
	pdf.SetFont("Helvetica", "B", 18)
	setTextColor(pdf, brand.Text)
	pdf.CellFormat(contentW*0.6, 9, tr(fit(pdf, from, contentW*0.6)), "", 0, "L", false, 0, "")
	pdf.SetFont("Helvetica", "B", 24)
	setTextColor(pdf, brand.Text)
	pdf.CellFormat(contentW*0.4, 9, "INVOICE", "", 1, "R", false, 0, "")

	// Status stamp for paid and void invoices.
	pdf.SetFont("Helvetica", "", 10)
	setTextColor(pdf, brand.TextMuted)
	status := ""
	switch {
	case inv.Status == domain.InvoiceStatusPaid:
		status = "PAID " + inv.PaidOn.Format(day)
		setTextColor(pdf, brand.Done)
	case inv.Status == domain.InvoiceStatusVoid:
		status = "VOID"
		setTextColor(pdf, brand.Problem)
	case inv.PartlyPaid():
		status = "PARTLY PAID - " + money(inv.AmountPaid) + " received"
		setTextColor(pdf, brand.Soon)
	}
	pdf.SetX(margin)
	pdf.CellFormat(contentW, 6, status, "", 1, "R", false, 0, "")

	// The seller's tax registration number, when it has one (#1339).
	if inv.Tax.Number != "" {
		pdf.SetX(margin)
		pdf.SetFont("Helvetica", "", 9)
		setTextColor(pdf, brand.TextMuted)
		pdf.CellFormat(contentW, 5, tr(fit(pdf, inv.Tax.NumberLabel+" "+inv.Tax.Number, contentW)), "", 1, "L", false, 0, "")
	}

	// Bill to (left) and invoice facts (right).
	top := pdf.GetY() + 4
	pdf.SetXY(margin, top)
	pdf.SetFont("Helvetica", "B", 8)
	setTextColor(pdf, brand.TextMuted)
	pdf.CellFormat(90, 5, "BILL TO", "", 1, "L", false, 0, "")
	setTextColor(pdf, brand.Text)
	c := inv.Customer
	lines := []string{CustomerName(c)}
	if c.Company != "" && c.Company != lines[0] {
		lines = append(lines, c.Company)
	}
	if c.Street != "" {
		lines = append(lines, c.Street)
	}
	cityLine := strings.TrimSpace(strings.Trim(strings.Join([]string{c.City, c.State}, ", "), ", ") + " " + c.ZipCode)
	for _, l := range []string{cityLine, c.Email, c.PhoneNumber} {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, l)
		}
	}
	for i, l := range lines {
		style := ""
		if i == 0 {
			style = "B"
		}
		pdf.SetFont("Helvetica", style, 10)
		pdf.SetX(margin)
		pdf.CellFormat(90, 5.5, tr(fit(pdf, oneLine(l, 120), 90)), "", 1, "L", false, 0, "")
	}
	leftBottom := pdf.GetY()

	facts := [][2]string{
		{"Invoice", inv.Code()},
		{"Issued", inv.IssueDate.Format(day)},
		{"Due", inv.DueDate.Format(day)},
		{"Order", inv.Order.Code()},
	}
	if cur.Code != currency.DefaultCode {
		facts = append(facts, [2]string{"Currency", cur.Code})
	}
	y := top
	for _, f := range facts {
		pdf.SetXY(pageW-margin-70, y)
		pdf.SetFont("Helvetica", "", 10)
		setTextColor(pdf, brand.TextMuted)
		pdf.CellFormat(30, 5.5, f[0], "", 0, "L", false, 0, "")
		pdf.SetFont("Helvetica", "B", 10)
		setTextColor(pdf, brand.Text)
		pdf.CellFormat(40, 5.5, tr(f[1]), "", 0, "R", false, 0, "")
		y += 5.5
	}
	pdf.SetXY(pageW-margin-70, y+2)
	setFillColor(pdf, brand.Bg2)
	pdf.SetFont("Helvetica", "B", 11)
	setTextColor(pdf, brand.Text)
	amountLabel, shown := "Amount due", inv.Balance()
	if inv.Status != domain.InvoiceStatusUnpaid {
		amountLabel, shown = "Total", inv.Amount
	} else if inv.PartlyPaid() {
		amountLabel = "Balance due"
	}
	pdf.CellFormat(30, 9, " "+amountLabel, "", 0, "L", true, 0, "")
	amountCell(pdf, cur, 40, 9, money(shown)+" ", "", 1, "R", true)
	y += 11

	// Items.
	pdf.SetY(max(leftBottom, y) + 10)
	cols := []struct {
		title string
		w     float64
		align string
	}{
		{"Item", contentW - 28 - 18 - 30 - 32, "L"},
		{"SKU", 28, "L"},
		{"Qty", 18, "R"},
		{"Unit price", 30, "R"},
		{"Amount", 32, "R"},
	}
	header := func() {
		pdf.SetFont("Helvetica", "B", 8)
		setTextColor(pdf, brand.TextMuted)
		setDrawColor(pdf, brand.Line)
		pdf.SetX(margin)
		for _, col := range cols {
			pdf.CellFormat(col.w, 8, strings.ToUpper(col.title), "B", 0, col.align, false, 0, "")
		}
		pdf.Ln(-1)
	}
	header()
	for _, it := range inv.Order.Items {
		if pdf.GetY() > pageH-48 {
			pdf.AddPage()
			header()
		}
		pdf.SetX(margin)
		pdf.SetFont("Helvetica", "", 10)
		setTextColor(pdf, brand.Text)
		name := oneLine(it.Name, 120)
		if it.Discount > 0 {
			name += " (-" + money(it.Discount) + " off)"
		}
		vals := []string{
			fit(pdf, name, cols[0].w-2),
			fit(pdf, oneLine(it.SKU, 40), cols[1].w-2),
			fmt.Sprintf("%d", it.Quantity),
			money(it.UnitPrice),
			money(it.LineTotal),
		}
		for i, col := range cols {
			if i >= 3 { // unit price and amount
				amountCell(pdf, cur, col.w, 8, tr(vals[i]), "B", 0, col.align, false)
				continue
			}
			pdf.CellFormat(col.w, 8, tr(vals[i]), "B", 0, col.align, false, 0, "")
		}
		pdf.Ln(-1)
	}

	pdf.Ln(2)
	if pdf.GetY()+9 > contentBottom {
		pdf.AddPage()
	}
	// Subtotal, discount and sales tax, when the order had any.
	detailed := inv.Order.HasTaxCategories()
	added, notes := domain.TaxLines(inv.Order.TaxByRate(), inv.Order.TaxInclusive, detailed, inv.Tax.Label())
	taxLabel := func(l domain.TaxLine) string {
		if l.Base > 0 {
			return l.Label + " on " + money(l.Base)
		}
		return l.Label
	}
	if o := inv.Order; o.ItemDiscounts() > 0 || o.Discount > 0 || (o.Tax > 0 && !o.TaxInclusive) {
		pdf.SetFont("Helvetica", "", 10)
		setTextColor(pdf, brand.Text)
		row := func(label, amount string) {
			pdf.SetX(pageW - margin - 110)
			pdf.CellFormat(70, 7, tr(label), "", 0, "L", false, 0, "")
			amountCell(pdf, cur, 40, 7, amount, "", 1, "R", false)
		}
		row("Subtotal", money(o.Subtotal))
		if d := o.GivenDiscount(); d > 0 {
			row("Discount", "-"+money(d))
		}
		if o.TaxRemoved > 0 {
			row(inv.Tax.Label()+" removed", "-"+money(o.TaxRemoved))
		}
		for _, l := range added {
			row(taxLabel(l), money(l.Amount))
		}
	}
	pdf.SetX(pageW - margin - 70)
	pdf.SetFont("Helvetica", "B", 12)
	setTextColor(pdf, brand.Text)
	pdf.CellFormat(30, 9, "Total", "", 0, "L", false, 0, "")
	amountCell(pdf, cur, 40, 9, money(inv.Amount), "", 1, "R", false)
	// Tax inside the prices comes after the total it is part of (#1339).
	// What was sold with none follows (#1536).
	if o := inv.Order; len(notes) > 0 {
		if o.Tax > 0 && o.TaxInclusive {
			notes = append(notes, domain.TaxLine{Label: "Amount before " + inv.Tax.Inline(), Amount: domain.Dollars(domain.Cents(o.Total) - domain.Cents(o.Tax))})
		}
		pdf.SetFont("Helvetica", "", 10)
		setTextColor(pdf, brand.Text)
		for _, l := range notes {
			if detailed && pdf.GetY()+7 > contentBottom {
				pdf.AddPage()
				pdf.SetFont("Helvetica", "", 10)
				setTextColor(pdf, brand.Text)
			}
			pdf.SetX(pageW - margin - 110)
			pdf.CellFormat(70, 7, tr(fit(pdf, taxLabel(l), 70)), "", 0, "L", false, 0, "")
			amountCell(pdf, cur, 40, 7, money(l.Amount), "", 1, "R", false)
		}
	}

	// Payments received and the balance.
	if len(inv.Payments) > 0 && inv.Status != domain.InvoiceStatusVoid {
		pdf.SetFont("Helvetica", "", 10)
		setTextColor(pdf, brand.Text)
		for _, p := range inv.Payments {
			if pdf.GetY()+16 > contentBottom {
				pdf.AddPage()
			}
			label := "Paid " + p.PaidOn.Format(day) + " - " + domain.PaymentMethodLabel(p.Method)
			if p.Reference != "" {
				label += " " + oneLine(p.Reference, 30)
			}
			pdf.SetX(pageW - margin - 110)
			pdf.CellFormat(70, 7, tr(fit(pdf, label, 70)), "", 0, "L", false, 0, "")
			amountCell(pdf, cur, 40, 7, "-"+money(p.Amount), "", 1, "R", false)
		}
		pdf.SetX(pageW - margin - 70)
		pdf.SetFont("Helvetica", "B", 12)
		setTextColor(pdf, brand.Text)
		pdf.CellFormat(30, 9, "Balance due", "T", 0, "L", false, 0, "")
		amountCell(pdf, cur, 40, 9, money(inv.Balance()), "T", 1, "R", false)
	}

	// Account balances are current recorded balances, not reconstructed history.
	if len(outstanding) > 0 && inv.Status != domain.InvoiceStatusVoid {
		pdf.AddPage()
		pdf.SetFont("Helvetica", "B", 16)
		setTextColor(pdf, brand.Text)
		pdf.CellFormat(contentW, 9, "Customer account statement", "", 1, "L", false, 0, "")
		pdf.SetFont("Helvetica", "", 10)
		pdf.CellFormat(contentW, 6, tr(CustomerName(inv.Customer)), "", 1, "L", false, 0, "")
		pdf.CellFormat(contentW, 6, "Current recorded balances as of "+today.Format(day), "", 1, "L", false, 0, "")
		header := func() {
			pdf.SetFont("Helvetica", "B", 10)
			pdf.CellFormat(contentW-90, 7, "Invoice", "B", 0, "L", false, 0, "")
			pdf.CellFormat(45, 7, "Due date", "B", 0, "L", false, 0, "")
			pdf.CellFormat(45, 7, "Balance due", "B", 1, "R", false, 0, "")
		}
		header()
		var previous int64
		for _, other := range outstanding {
			if pdf.GetY()+20 > contentBottom {
				pdf.AddPage()
				header()
			}
			pdf.SetFont("Helvetica", "", 10)
			pdf.CellFormat(contentW-90, 7, other.Code(), "", 0, "L", false, 0, "")
			pdf.CellFormat(45, 7, other.DueDate.Format(day), "", 0, "L", false, 0, "")
			amountCell(pdf, cur, 45, 7, money(other.Balance()), "", 1, "R", false)
			previous += int64(math.Round(other.Balance() * 100))
		}
		if pdf.GetY()+28 > contentBottom {
			pdf.AddPage()
		}
		pdf.SetFont("Helvetica", "B", 10)
		pdf.CellFormat(contentW-45, 7, "Other outstanding invoices", "", 0, "L", false, 0, "")
		amountCell(pdf, cur, 45, 7, money(float64(previous)/100), "", 1, "R", false)
		pdf.CellFormat(contentW-45, 7, "This invoice balance", "", 0, "L", false, 0, "")
		amountCell(pdf, cur, 45, 7, money(inv.Balance()), "", 1, "R", false)
		pdf.CellFormat(contentW-45, 9, "Total account balance due", "T", 0, "L", false, 0, "")
		amountCell(pdf, cur, 45, 9, money(float64(previous+int64(math.Round(inv.Balance()*100)))/100), "T", 1, "R", false)
	}

	// Notes.
	if notes := strings.TrimSpace(inv.Order.Notes); notes != "" {
		pdf.Ln(6)
		pdf.SetX(margin)
		pdf.SetFont("Helvetica", "B", 8)
		setTextColor(pdf, brand.TextMuted)
		pdf.CellFormat(contentW, 5, "NOTES", "", 1, "L", false, 0, "")
		pdf.SetFont("Helvetica", "", 10)
		setTextColor(pdf, brand.Text)
		pdf.MultiCell(contentW, 5.5, tr(notes), "", "L", false)
	}

	if err := pdf.Error(); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := pdf.Output(&out); err != nil {
		return nil, err
	}
	if out.Len() == 0 {
		return nil, errors.New("empty pdf")
	}
	return out.Bytes(), nil
}

// customerOutstanding excludes the current invoice and other customers or workspaces.
func customerOutstanding(current domain.Invoice, invoices []domain.Invoice) []domain.Invoice {
	var out []domain.Invoice
	if current.Customer.ID <= 0 || current.WorkspaceID <= 0 {
		return out
	}
	for _, inv := range invoices {
		if inv.ID != current.ID && inv.WorkspaceID == current.WorkspaceID && inv.Customer.ID == current.Customer.ID && inv.Balance() > 0 {
			out = append(out, inv)
		}
	}
	return out
}
