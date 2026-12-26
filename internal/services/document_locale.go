package services

import (
	"aumkeeper/internal/currency"

	"github.com/go-pdf/fpdf"
)

// paperSize is the paper a business in country prints on.
func paperSize(country string) string {
	if country == "NP" {
		return "A4"
	}
	return "Letter"
}

// amountCell is CellFormat for an amount, which must never be cut off or run
// into its neighbour. Outside US dollars, where amounts run longer, one too
// wide for its cell is printed smaller. US dollar documents are not changed.
func amountCell(pdf *fpdf.Fpdf, cur currency.Currency, w, h float64, text, border string, ln int, align string, fill bool) {
	if room := w - 2*pdf.GetCellMargin(); cur.Code != currency.DefaultCode && pdf.GetStringWidth(text) > room {
		size, _ := pdf.GetFontSize()
		pdf.SetFontSize(size * room / pdf.GetStringWidth(text))
		defer pdf.SetFontSize(size)
	}
	pdf.CellFormat(w, h, text, border, ln, align, fill, 0, "")
}
