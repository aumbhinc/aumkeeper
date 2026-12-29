package handlers

import (
	"bytes"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/go-pdf/fpdf"
	"golang.org/x/image/font/gofont/goregular"
)

// pdfText replaces characters the embedded PDF font, which uses 16-bit
// character codes, can't hold.
func pdfText(s string) string {
	return strings.Map(func(r rune) rune {
		if r > 0xffff {
			return '?'
		}
		return r
	}, s)
}

// downloadSchedule uses the same published-only filter as the weekly view.
// Only the fields printed below belong in a shared roster.
func (h *ScheduleHandler) downloadSchedule(w http.ResponseWriter, r *http.Request, start time.Time) {
	loc := h.loc(r)
	fail := func(err error) {
		log.Println("schedule PDF:", err)
		http.Error(w, "Could not download this schedule. Please try again.", http.StatusInternalServerError)
	}
	staff, err := h.staffPay(r)
	if err != nil {
		fail(err)
		return
	}
	week, err := h.Schedule.Week(r.Context(), workspaceID(r), start, loc, staff, !canManage(r))
	if err != nil {
		fail(err)
		return
	}

	p := fpdf.New("P", "mm", "Letter", "")
	p.SetMargins(14, 14, 14)
	p.SetAutoPageBreak(false, 14)
	p.AddUTF8FontFromBytes("Go", "", goregular.TTF)
	if p.Error() != nil {
		fail(p.Error())
		return
	}
	head := h.letterhead(r)
	p.SetHeaderFunc(func() {
		p.SetTextColor(19, 49, 71)
		if head.Name != "" {
			p.SetFont("Go", "", 18)
			p.MultiCell(0, 8, pdfText(head.Name), "", "L", false)
		}
		if head.Contact != "" {
			p.SetFont("Go", "", 11)
			p.MultiCell(0, 6, pdfText(head.Contact), "", "L", false)
		}
		p.Ln(2)
		p.SetFont("Go", "", 14)
		p.CellFormat(0, 8, "Staff schedule", "", 1, "L", false, 0, "")
		p.SetFontSize(11)
		dates := start.Format("Jan 2, 2006") + " - " + start.AddDate(0, 0, 6).Format("Jan 2, 2006")
		p.CellFormat(0, 7, dates+"    /    "+loc.String(), "", 1, "L", false, 0, "")
		p.Ln(4)
	})
	p.SetFooterFunc(func() {
		p.SetY(-15)
		// The AumKeeper mark, as in static/icons/icon.svg.
		x, y := p.GetXY()
		p.SetFillColor(176, 38, 47)
		p.SetDrawColor(255, 197, 18)
		p.SetLineWidth(0.5)
		p.RoundedRect(x, y, 7, 7, 1.6, "1234", "FD")
		p.SetFont("Go", "", 12)
		p.SetTextColor(255, 255, 255)
		p.CellFormat(7, 7, "A", "", 0, "C", false, 0, "")
		p.SetTextColor(19, 49, 71)
		p.CellFormat(28, 7, " AumKeeper", "", 0, "L", false, 0, "")
		p.SetFontSize(9)
		p.SetTextColor(75, 95, 110)
		p.CellFormat(60, 7, "aumkeeper.com", "", 0, "L", false, 0, "")
		p.CellFormat(0, 7, fmt.Sprintf("Page %d", p.PageNo()), "", 0, "R", false, 0, "")
	})
	p.AddPage()
	for _, day := range week.Days {
		heading := func() {
			p.SetFillColor(224, 240, 239)
			p.SetTextColor(12, 83, 81)
			p.SetFont("Go", "", 11)
			p.CellFormat(0, 8, day.Date.Format("  Monday, January 2"), "", 1, "L", true, 0, "")
			p.SetTextColor(19, 49, 71)
			p.SetFontSize(10)
		}
		if p.GetY() > 241 {
			p.AddPage()
		}
		heading()
		if len(day.Shifts) == 0 {
			p.CellFormat(0, 7, "  No shifts", "", 1, "L", false, 0, "")
		}
		for _, sh := range day.Shifts {
			chip := shiftChip(sh, loc)
			when := chip.Start + " - " + chip.End
			if sh.Start.In(loc).YearDay() != sh.End.In(loc).YearDay() {
				when += " (+1 day)"
			}
			if chip.Draft {
				when = "DRAFT   " + when
			}
			line := when + "     |     " + chip.StaffName
			if chip.Position != "" {
				line += "     /     " + chip.Position
			}
			line = pdfText(line)
			for _, part := range p.SplitText(strings.Join(strings.Fields(line), " "), 183) {
				if p.GetY() > 252 {
					p.AddPage()
					heading()
				}
				p.CellFormat(0, 6, "  "+part, "", 1, "L", false, 0, "")
			}
			p.Ln(1)
		}
		p.Ln(3)
	}
	var data bytes.Buffer
	if err := p.Output(&data); err != nil {
		fail(err)
		return
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", "attachment; filename=\"schedule-"+start.Format(time.DateOnly)+".pdf\"")
	w.Header().Set("Cache-Control", "private, no-store")
	_, _ = w.Write(data.Bytes())
}
