package handlers

import (
	"encoding/csv"
	"log"
	"net/http"
	"strings"
	"time"
)

// downloadScheduleCSV is the week as a spreadsheet: one row per person, one
// column per day. Like the PDF, it leaves out hours, pay and notes, and
// staff only get published shifts.
func (h *ScheduleHandler) downloadScheduleCSV(w http.ResponseWriter, r *http.Request, start time.Time) {
	loc := h.loc(r)
	staff, err := h.staffPay(r)
	if err == nil {
		week, werr := h.Schedule.Week(r.Context(), workspaceID(r), start, loc, staff, !canManage(r))
		if err = werr; err == nil {
			rows := [][]string{{"Team"}}
			for _, d := range week.Days {
				rows[0] = append(rows[0], d.Date.Format("Mon Jan 2 2006"))
			}
			for _, row := range week.Rows {
				line := []string{csvSafe(row.Name)}
				for _, day := range row.Days {
					var cell []string
					for _, sh := range day {
						chip := shiftChip(sh, loc)
						text := chip.Start + " - " + chip.End
						if chip.Position != "" {
							text += " (" + chip.Position + ")"
						}
						if chip.Draft {
							text = "DRAFT " + text
						}
						cell = append(cell, text)
					}
					line = append(line, strings.Join(cell, "; "))
				}
				rows = append(rows, line)
			}
			w.Header().Set("Content-Type", "text/csv; charset=utf-8")
			w.Header().Set("Content-Disposition", `attachment; filename="schedule-`+start.Format(time.DateOnly)+`.csv"`)
			w.Header().Set("Cache-Control", "private, no-store")
			// The byte order mark lets Excel read accented names.
			if _, err := w.Write([]byte("\ufeff")); err != nil {
				return
			}
			_ = csv.NewWriter(w).WriteAll(rows)
			return
		}
	}
	log.Println("schedule CSV:", err)
	http.Error(w, "Could not download this schedule. Please try again.", http.StatusInternalServerError)
}
