package services

import "github.com/go-pdf/fpdf"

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
	pdf.SetDrawColor(226, 232, 240)
	pdf.Line(margin, top, end, top)

	if lastPage {
		cx, cy := margin+3, top+8
		pdf.SetDrawColor(37, 70, 108)
		pdf.SetLineWidth(0.25)
		pdf.Circle(cx, cy, 2.5, "D")
		pdf.SetLineWidth(0.35)
		pdf.Line(cx-1.05, cy+1.05, cx, cy-1.15)
		pdf.Line(cx, cy-1.15, cx+1.05, cy+1.05)
		pdf.Line(cx-0.6, cy+0.2, cx+0.6, cy+0.2)
		pdf.SetLineWidth(0.2)

		const buttonWidth = 39.0
		copyX, buttonX := margin+8, end-buttonWidth
		copyWidth := buttonX - copyX - 4
		pdf.SetFont("Helvetica", "B", 9)
		pdf.SetTextColor(37, 70, 108)
		pdf.SetXY(copyX, top+3)
		pdf.CellFormat(copyWidth, 4.5, "Powered by AumKeeper", "", 0, "L", false, 0, "")
		pdf.SetFont("Helvetica", "", 8.5)
		pdf.SetTextColor(71, 85, 105)
		pdf.SetXY(copyX, top+8)
		pdf.CellFormat(copyWidth, 4.5, "Manage products, orders, customers, and staff in one place.", "", 0, "L", false, 0, "")

		pdf.SetFillColor(234, 242, 255)
		pdf.RoundedRect(buttonX, top+2.5, buttonWidth, 11, 2, "1234", "F")
		pdf.SetTextColor(10, 82, 214)
		pdf.SetFont("Helvetica", "B", 9)
		pdf.SetXY(buttonX, top+3.4)
		pdf.CellFormat(buttonWidth, 4.6, "Start your free trial", "", 0, "C", false, 0, "")
		pdf.SetFont("Helvetica", "", 8)
		pdf.SetXY(buttonX, top+8)
		pdf.CellFormat(buttonWidth, 4.6, "aumkeeper.com", "", 0, "C", false, 0, "")
		pdf.LinkString(buttonX, top+2.5, buttonWidth, 11, "https://aumkeeper.com/#start")
	}

	pdf.SetFont("Helvetica", "", 8)
	pdf.SetTextColor(71, 85, 105)
	pdf.SetXY(margin, top+16)
	pdf.CellFormat(width*0.75, 6, left, "", 0, "L", false, 0, "")
	pdf.CellFormat(width*0.25, 6, right, "", 0, "R", false, 0, "")
}
