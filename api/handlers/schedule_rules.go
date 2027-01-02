package handlers

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

var weekdayNames = [7]string{"Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday"}

// rules shows and saves the open hours and rules the schedule is checked
// against (owners and admins).
func (h *ScheduleHandler) rules(w http.ResponseWriter, r *http.Request) {
	if !canManage(r) {
		http.Redirect(w, r, "/schedule?err=forbidden", http.StatusSeeOther)
		return
	}
	if r.Method != http.MethodPost {
		rules, err := h.Schedule.Rules(r.Context(), workspaceID(r))
		if err != nil {
			log.Println("❌ schedule rules:", err)
			http.Error(w, "Your schedule rules can't be loaded right now. Please try again.", http.StatusServiceUnavailable)
			return
		}
		h.showRules(w, r, rulesForm(rules), http.StatusOK)
		return
	}
	form, rules, ok := readRules(r)
	if ok {
		err := h.Schedule.SaveRules(r.Context(), workspaceID(r), rules)
		if err == nil {
			http.Redirect(w, r, "/schedule?week="+h.week(r).Format(time.DateOnly)+"&msg=rules", http.StatusSeeOther)
			return
		}
		if !errors.Is(err, services.ErrInvalidInput) {
			log.Println("❌ save schedule rules:", err)
			form.Error = "Not saved. Please try again."
			h.showRules(w, r, form, http.StatusInternalServerError)
			return
		}
	}
	form.Error = "Not saved. Give each open day an opening and a closing time and at least 1 person. Rest and day length go up to 24 hours, notice up to 60 days."
	h.showRules(w, r, form, http.StatusUnprocessableEntity)
}

func (h *ScheduleHandler) showRules(w http.ResponseWriter, r *http.Request, v *render.ScheduleRulesView, status int) {
	v.Week = h.week(r).Format(time.DateOnly)
	w.Header().Set("Cache-Control", "private, no-store")
	h.Renderer.RenderStatus(w, status, "schedule_rules", &render.RenderData{Title: "Open hours and rules", Page: "schedule", Account: accountFor(r), ScheduleRules: v})
}

func clockValue(minutes int) string {
	return fmt.Sprintf("%02d:%02d", minutes/60%24, minutes%60)
}

// numberValue leaves a rule that is off empty.
func numberValue(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

func rulesForm(rules domain.ScheduleRules) *render.ScheduleRulesView {
	v := &render.ScheduleRulesView{Rest: numberValue(rules.RestHours), Daily: numberValue(rules.DailyHours), Notice: numberValue(rules.NoticeDays)}
	for i, d := range rules.Days {
		row := render.ScheduleRulesDay{Name: weekdayNames[i], Open: true, From: "09:00", To: "17:00", People: "1"}
		if rules.Saved {
			row.Open = !d.Closed
			if row.Open {
				row.From, row.To, row.People = clockValue(d.Open), clockValue(d.Close), strconv.Itoa(d.People)
			}
		}
		v.Days[i] = row
	}
	return v
}

// readRules reads the form. A closing time at or before the opening time is
// the next day, so the same time twice is 24 hours.
func readRules(r *http.Request) (*render.ScheduleRulesView, domain.ScheduleRules, bool) {
	ok := true
	number := func(name string) (string, int) {
		raw := r.PostForm.Get(name)
		if raw == "" {
			return raw, 0
		}
		n, err := strconv.Atoi(raw)
		if err != nil {
			ok = false
		}
		return raw, n
	}
	minutes := func(raw string) int {
		t, err := time.Parse("15:04", raw)
		if err != nil {
			ok = false
		}
		return t.Hour()*60 + t.Minute()
	}
	v, rules := &render.ScheduleRulesView{}, domain.ScheduleRules{Saved: true}
	v.Rest, rules.RestHours = number("rest")
	v.Daily, rules.DailyHours = number("daily")
	v.Notice, rules.NoticeDays = number("notice")
	for i := range v.Days {
		n := strconv.Itoa(i)
		row := render.ScheduleRulesDay{Name: weekdayNames[i], Open: r.PostForm.Get("open"+n) != "",
			From: r.PostForm.Get("from" + n), To: r.PostForm.Get("to" + n), People: r.PostForm.Get("people" + n)}
		v.Days[i] = row
		if !row.Open {
			rules.Days[i] = domain.OpenHours{Closed: true}
			continue
		}
		d := domain.OpenHours{Open: minutes(row.From), Close: minutes(row.To)}
		if d.Close <= d.Open {
			d.Close += 24 * 60
		}
		people, err := strconv.Atoi(row.People)
		if err != nil {
			ok = false
		}
		d.People = people
		rules.Days[i] = d
	}
	return v, rules, ok
}
