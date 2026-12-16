package services

import (
	"aumkeeper/internal/brand"
	"aumkeeper/internal/domain"

	"github.com/go-pdf/fpdf"
)

const (
	documentFooterHeight  = 26.0
	documentContentMargin = documentFooterHeight + 4
)

// drawDocumentFooter keeps the merchant's page details separate from the
// AumKeeper credit and trial link, which appear once per document.
func drawDocumentFooter(pdf *fpdf.Fpdf, margin float64, left, right string, lastPage bool) {
	pageW, pageH := pdf.GetPageSize()
	top, end := pageH-documentFooterHeight, pageW-margin
	width := end - margin
	pdf.SetLineWidth(0.2)
	setDrawColor(pdf, brand.Line)
	pdf.Line(margin, top, end, top)

	if lastPage {
		drawBrandMark(pdf, margin, top+3.5, 9)

		const buttonWidth = 39.0
		copyX, buttonX := margin+12, end-buttonWidth
		copyWidth := buttonX - copyX - 4
		pdf.SetFont("Helvetica", "B", 9)
		setTextColor(pdf, brand.Text)
		pdf.SetXY(copyX, top+3)
		pdf.CellFormat(copyWidth, 4.5, "Powered by AumKeeper", "", 0, "L", false, 0, "")
		pdf.SetFont("Helvetica", "", 8.5)
		setTextColor(pdf, brand.TextMuted)
		pdf.SetXY(copyX, top+8)
		pdf.CellFormat(copyWidth, 4.5, "Manage products, orders, customers, and staff in one place.", "", 0, "L", false, 0, "")

		setFillColor(pdf, brand.Action)
		pdf.RoundedRect(buttonX, top+2.5, buttonWidth, 11, 2, "1234", "F")
		setTextColor(pdf, brand.Bg)
		pdf.SetFont("Helvetica", "B", 9)
		pdf.SetXY(buttonX, top+3.4)
		pdf.CellFormat(buttonWidth, 4.6, domain.DocumentFooterButton, "", 0, "C", false, 0, "")
		pdf.SetFont("Helvetica", "", 8)
		pdf.SetXY(buttonX, top+8)
		pdf.CellFormat(buttonWidth, 4.6, "aumkeeper.com", "", 0, "C", false, 0, "")
		pdf.LinkString(buttonX, top+2.5, buttonWidth, 11, "https://aumkeeper.com/#start")
	}

	pdf.SetFont("Helvetica", "", 8)
	setTextColor(pdf, brand.TextMuted)
	pdf.SetXY(margin, top+16)
	pdf.CellFormat(width*0.75, 6, left, "", 0, "L", false, 0, "")
	pdf.CellFormat(width*0.25, 6, right, "", 0, "R", false, 0, "")
}

// drawBrandMark draws the AumKeeper logo: a pomegranate rounded square with
// a sunflower border (1/16 of its size) and a white "A" (docs/color.md).
func drawBrandMark(pdf *fpdf.Fpdf, x, y, size float64) {
	lw := pdf.GetLineWidth()
	border := size / 16
	setFillColor(pdf, brand.Brand)
	setDrawColor(pdf, brand.Win)
	pdf.SetLineWidth(border)
	pdf.RoundedRect(x+border/2, y+border/2, size-border, size-border, size*0.28, "1234", "FD")
	pdf.SetLineWidth(lw)
	pdf.SetFont("Helvetica", "B", size*1.55)
	setTextColor(pdf, brand.Bg)
	pdf.SetXY(x, y)
	pdf.CellFormat(size, size, "A", "", 0, "C", false, 0, "")
}

func setFillColor(pdf *fpdf.Fpdf, c brand.RGB) { pdf.SetFillColor(c.R, c.G, c.B) }
func setTextColor(pdf *fpdf.Fpdf, c brand.RGB) { pdf.SetTextColor(c.R, c.G, c.B) }
func setDrawColor(pdf *fpdf.Fpdf, c brand.RGB) { pdf.SetDrawColor(c.R, c.G, c.B) }
