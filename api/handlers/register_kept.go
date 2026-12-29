package handlers

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"aumkeeper/internal/config"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/posreport"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// Keeping register reports (#1677, slices 2 and 3). A kept report is the
// other register's record. It never becomes an order, a stock movement or a
// ledger entry, and its sales are never added to AumKeeper's own.

const (
	registerKeptPath    = registerReportPath + "/kept"
	registerSummaryPath = registerReportPath + "/summary"

	registerKeptPage  = 50
	registerNameMost  = 60
	defaultRegister   = "Main register"
	registerDaysShown = 10 // of a list of days inside a sentence
)

// kept serves the pages of kept reports. It is false for any other address.
func (h *RegisterReportHandler) kept(w http.ResponseWriter, r *http.Request, read bool) bool {
	rest := strings.TrimPrefix(r.URL.Path, registerReportPath+"/")
	switch {
	case rest == "keep" && r.Method == http.MethodPost:
		h.analyze(w, r, true)
		return true
	case rest == "keep" && read:
		http.Redirect(w, r, registerReportPath, http.StatusSeeOther) // the page of a refused save, reloaded
		return true
	case rest == "kept" && read:
		h.keptList(w, r)
		return true
	case rest == "summary" && read:
		h.summary(w, r)
		return true
	}
	rest, ok := strings.CutPrefix(rest, "kept/")
	if !ok {
		return false
	}
	name, remove := strings.CutSuffix(rest, "/remove")
	id, err := strconv.ParseInt(name, 10, 64)
	if err != nil || id <= 0 {
		return false
	}
	switch {
	case remove && r.Method == http.MethodPost:
		h.removeKept(w, r, id)
	case !remove && read:
		h.keptReport(w, r, id)
	default:
		return false
	}
	return true
}

func (h *RegisterReportHandler) showKept(w http.ResponseWriter, r *http.Request, status int, v render.RegisterKeptView) {
	h.Renderer.RenderStatus(w, status, "register_kept", &render.RenderData{
		Title: v.Title, Description: "Sales reports kept from another register",
		Page: "executive", Account: accountFor(r), RegisterKept: v,
	})
}

func (h *RegisterReportHandler) keptFailed(w http.ResponseWriter, r *http.Request, v render.RegisterKeptView, err error) {
	log.Println("❌ Kept register reports:", err)
	v.Unavailable = true
	h.showKept(w, r, http.StatusInternalServerError, v)
}

func (h *RegisterReportHandler) today(r *http.Request) time.Time {
	return config.BusinessDate(h.now(), config.BusinessLocation(r.Context(), h.Location))
}

// ---------------------------------------------------------------------------
// Keeping

// keep makes the form for the report on the page and, with save, keeps the
// report. An id above 0 means that it was kept.
func (h *RegisterReportHandler) keep(r *http.Request, rep posreport.Report, file string, cur currency.Currency, save bool) (*render.RegisterKeep, int64, int) {
	ctx, ws := r.Context(), workspaceID(r)
	t, today := newRegisterWords(cur), h.today(r)
	snap := posreport.Snap(rep)
	// The same file under another currency isn't what the owner looked at.
	seen := fmt.Sprintf("%x", sha256.Sum256([]byte(cur.Code+" "+snap.Seen)))
	form := &render.RegisterKeep{Seen: seen, Cautions: len(snap.Cautions) > 0, Today: today.Format(time.DateOnly), Hidden: readingAnswers(r)}
	fail := func(err error) (*render.RegisterKeep, int64, int) {
		log.Println("❌ Keep register report:", err)
		if !save {
			return nil, 0, http.StatusOK // the figures don't depend on it
		}
		form.Problem = "The report could not be kept right now, and nothing was saved. Please try again."
		return form, 0, http.StatusInternalServerError
	}
	refuse := func(problem string) (*render.RegisterKeep, int64, int) {
		if save {
			form.Problem = problem
			return form, 0, http.StatusConflict
		}
		return form, 0, http.StatusOK
	}

	names, err := h.Kept.Registers(ctx, ws)
	if err != nil {
		return fail(err)
	}
	form.Registers, form.Register = names, defaultRegister
	if len(names) > 0 {
		form.Register = names[0]
	}
	if save {
		form.Register = registerName(r.PostFormValue("register"))
	}

	same, err := h.Kept.Same(ctx, ws, snap.Fingerprint)
	if err != nil {
		return fail(err)
	}
	if same != nil {
		return h.already(r, form, t, *same, save)
	}

	// The file can't tell another week with the same totals from this one.
	totals, err := h.Kept.SameTotals(ctx, ws, snap.Sales)
	if err != nil {
		return fail(err)
	}

	// Which days is it about?
	var days string
	var firstSold, lastSold time.Time // the heading can name more days than these
	if snap.ByDay {
		firstSold, lastSold = snap.Sold()
		if snap.First.Year() < 2000 {
			snap.First = firstSold // "all dates", as registers write it
		}
		snap.Until(today.AddDate(0, 0, -1))
	}
	switch {
	case snap.ByDay && lastSold.After(today):
		days = "The file has sales on " + registerDate(lastSold) + ", a day that hasn't come yet, so it can't be kept. Dates such as 03/04 may have been read the wrong way round. Read the file again and choose the day or the month first under “If the file was read wrong”."
		form.Period = registerPeriod(snap.First, snap.Last)
	case snap.ByDay && firstSold.Year() < 2000:
		days = "The file has sales on " + registerDate(firstSold) + ", which can't be right, so it can't be kept. Check the dates in the file."
		form.Period = registerPeriod(snap.First, snap.Last)
	case snap.ByDay:
		form.Period = registerPeriod(snap.First, snap.Last)
	case !snap.First.IsZero() && !snap.Last.After(today) && snap.First.Year() >= 2000 && periodDays(snap.First, snap.Last) <= posreport.MaxPeriodDays:
		snap.Cover(snap.First, snap.Last)
		form.Period = registerPeriod(snap.First, snap.Last)
	default:
		h.showSameTotals(r, form, t, totals)
		if !snap.First.IsZero() {
			form.First = snap.First.Format(time.DateOnly)
		}
		if save {
			form.First, form.Last = r.PostFormValue("first"), r.PostFormValue("last")
			first, err1 := time.Parse(time.DateOnly, form.First)
			last, err2 := time.Parse(time.DateOnly, form.Last)
			switch {
			case err1 != nil || err2 != nil || first.Year() < 2000:
				days = "Enter the first and the last day the report covers. The file doesn't say it."
			case last.Before(first):
				days = "The last day is before the first day. Check the days the report covers."
			case last.After(today):
				days = "The report can't cover days that haven't come yet. Check the last day."
			case periodDays(first, last) > posreport.MaxPeriodDays:
				days = "One total can cover at most a year. Export a report for fewer days."
			default:
				said := "The file doesn't say which days it covers."
				switch {
				case !snap.First.IsZero():
					said = "The file says that it covers " + registerPeriod(snap.First, snap.Last) + "."
				case !rep.From.IsZero():
					said = "The file doesn't give the day of every sale."
				}
				snap.Cautions = append(snap.Cautions, said+" The days here are the ones you entered.")
				snap.Cover(first, last)
			}
		}
	}

	if days == "" {
		if snap.End().Equal(today) {
			form.Unfinished = "Today isn't over yet, so later sales today won't be in this report. Keep a new one tomorrow to replace it."
		}
		overlaps, err := h.Kept.Overlaps(ctx, ws, snap.Days())
		if err != nil {
			return fail(err)
		}
		h.showOverlaps(form, t, snap, overlaps)
	}
	switch {
	case !save:
		return form, 0, http.StatusOK
	case r.PostFormValue("seen") != seen:
		form.OtherPeriod = false // that was said of another file
		return refuse("This file is not the one you looked at, or it was read in another way. This page now shows what it says. Check it, then keep it.")
	case days != "":
		return refuse(days)
	case form.Register == "":
		return refuse("Give the register a name, such as “" + defaultRegister + "”.")
	}

	acct, _ := AccountFrom(ctx)
	id, err := h.Kept.Keep(ctx, repository.PosKeep{
		WorkspaceID: ws, Actor: acct.User, Register: form.Register, FileName: registerFileName(file), Report: snap,
		Answer: repository.PosAnswer(r.PostFormValue("answer")), Known: knownImports(r.PostFormValue("known")), Currency: cur.Code,
		OtherPeriod: otherPeriod(r),
	})
	var kept *repository.PosKept
	var sameTotals *repository.PosSameTotals
	var overlapping *repository.PosOverlapping
	var whole *repository.PosWhole
	switch {
	case err == nil:
		return nil, id, http.StatusSeeOther
	case errors.Is(err, repository.ErrPosCurrency):
		return refuse("Your business has another currency now. Read the file again, so that its amounts are shown in it.")
	case errors.As(err, &kept):
		return h.already(r, form, t, kept.Import, true)
	case errors.As(err, &sameTotals):
		h.showSameTotals(r, form, t, sameTotals.Imports)
		return refuse("A report with exactly these totals is kept for other days. If this file is for " + registerPeriod(snap.First, snap.Last) + ", say so below.")
	case errors.As(err, &whole):
		form.Link, form.LinkText = fmt.Sprintf("%s/%d", registerKeptPath, whole.Import.ID), "Open the kept report"
		return refuse(fmt.Sprintf("You kept one total for %s, and one total can't be split. Export a report that covers all of those days, or remove the kept one first.",
			registerPeriod(whole.Import.First, whole.Import.Last)))
	case errors.As(err, &overlapping):
		all := append(slices.Clone(overlapping.SameRegister), overlapping.OtherRegisters...)
		h.showOverlaps(form, t, snap, all)
		if len(overlapping.SameRegister) > 0 {
			var days []time.Time
			for _, o := range overlapping.SameRegister {
				days = append(days, o.Days...)
			}
			return refuse(fmt.Sprintf("%s already has a report for %s. Say below what to do with it.", overlapping.SameRegister[0].Import.Register, registerDays(days)))
		}
		var names []string
		for _, o := range overlapping.OtherRegisters {
			if !slices.Contains(names, o.Import.Register) {
				names = append(names, o.Import.Register)
			}
		}
		return refuse(fmt.Sprintf("Some of these days are already kept under another name: %s. If this is the same register, use that name and replace those days. If it is another register, say so below.", strings.Join(names, ", ")))
	}
	return fail(err)
}

func (h *RegisterReportHandler) already(r *http.Request, form *render.RegisterKeep, t registerWords, i repository.PosImport, save bool) (*render.RegisterKeep, int64, int) {
	row := h.keptRow(r, t, i)
	form.Already, form.Replaced = &row, i.Counted == 0
	if save {
		return form, 0, http.StatusConflict
	}
	return form, 0, http.StatusOK
}

// showSameTotals lists the kept reports with the same totals on the form, so
// that the owner can say that this one is for other days.
func (h *RegisterReportHandler) showSameTotals(r *http.Request, form *render.RegisterKeep, t registerWords, found []repository.PosImport) {
	form.SameTotals, form.SameTotalsMore, form.SameTotalsID = nil, false, 0
	if len(found) == 0 {
		return
	}
	form.SameTotalsID = found[0].ID
	form.OtherPeriod = otherPeriod(r) >= found[0].ID
	form.SameTotalsMore = len(found) > repository.PosSameShown
	for _, i := range found[:min(len(found), repository.PosSameShown)] {
		form.SameTotals = append(form.SameTotals, h.keptRow(r, t, i))
	}
}

// otherPeriod is the newest report with the same totals that was on the page
// when the owner said that this file is for other days, or 0.
func otherPeriod(r *http.Request) int64 {
	id, err := strconv.ParseInt(r.PostFormValue("other-period"), 10, 64)
	if err != nil {
		return 0
	}
	return id
}

// showOverlaps lists the kept reports of the same days on the form, each
// with what it and this file say, so that the owner can choose.
func (h *RegisterReportHandler) showOverlaps(form *render.RegisterKeep, t registerWords, snap posreport.Snapshot, overlaps []repository.PosOverlap) {
	form.Overlaps, form.Known = nil, ""
	var ids []string
	for _, o := range overlaps {
		if o.Quiet {
			continue // nothing is lost or counted twice
		}
		var here int64
		for _, f := range snap.Facts {
			if !snap.ByDay || slices.ContainsFunc(o.Days, f.Day.Equal) {
				here += f.NetCents
			}
		}
		row := render.RegisterRow{
			Name: o.Import.Register + ": " + registerDays(o.Days), URL: fmt.Sprintf("%s/%d", registerKeptPath, o.Import.ID),
			Amount: t.money(o.NetCents), Tag: "this file: " + t.money(here),
			Sub: "Kept from " + o.Import.FileName,
		}
		if !o.Import.ByDay && len(o.Days) < o.Import.Days {
			row.Sub += ". It is one total for " + registerPeriod(o.Import.First, o.Import.Last)
		}
		if o.Products && !snap.HasProducts() {
			row.Sub += ". It names products and this file doesn't, so replacing it loses them for these days"
		}
		if snap.ByDay {
			none := slices.DeleteFunc(slices.Clone(o.Days), snap.SellsOn)
			if len(none) == len(o.Days) {
				row.Tag = "this file: no sales"
			}
			if len(none) > 0 {
				row.Sub += ". This file covers " + registerDays(none) + " and has no sales then. If you use it, no sales are counted for " + pluralWord(len(none), "that day", "those days")
			}
		}
		form.Overlaps = append(form.Overlaps, row)
		ids = append(ids, strconv.FormatInt(o.Import.ID, 10))
	}
	form.Known = strings.Join(ids, ",")
}

// readingAnswers are the answers that decide how the file is read, so that
// the same file is read the same way when it is kept.
func readingAnswers(r *http.Request) []render.RegisterHidden {
	var out []render.RegisterHidden
	add := func(name string) {
		if v := strings.TrimSpace(r.PostFormValue(name)); v != "" && len(v) <= 200 {
			out = append(out, render.RegisterHidden{Name: name, Value: v})
		}
	}
	add("dates")
	add("sheet")
	for _, f := range registerFields {
		add("col-" + f.Name)
	}
	return out
}

func knownImports(s string) []int64 {
	var out []int64
	for _, part := range strings.Split(s, ",") {
		if id, err := strconv.ParseInt(part, 10, 64); err == nil {
			out = append(out, id)
		}
	}
	return out
}

func registerName(s string) string { return shortText(s, registerNameMost) }

func registerFileName(s string) string {
	if s = shortText(s, 200); s == "" {
		return "a file"
	}
	return s
}

// shortText is one line of at most most characters.
func shortText(s string, most int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	letters := []rune(strings.Join(strings.Fields(s), " "))
	return strings.TrimSpace(string(letters[:min(len(letters), most)]))
}

// ---------------------------------------------------------------------------
// Days in words

func registerDate(d time.Time) string { return d.Format("Jan 2, 2006") }

func registerPeriod(first, last time.Time) string {
	if last.IsZero() || first.Format(time.DateOnly) == last.Format(time.DateOnly) {
		return registerDate(first)
	}
	return registerDate(first) + " – " + registerDate(last)
}

func periodDays(first, last time.Time) int {
	return int(math.Round(last.Sub(first).Hours()/24)) + 1
}

// registerDays names days, runs of them as one: "Nov 2 – Nov 4, Nov 7".
func registerDays(days []time.Time) string {
	days = slices.Clone(days)
	slices.SortFunc(days, time.Time.Compare)
	days = slices.CompactFunc(days, time.Time.Equal)
	var runs []string
	for i := 0; i < len(days); {
		j := i
		for j+1 < len(days) && days[j+1].Equal(days[j].AddDate(0, 0, 1)) {
			j++
		}
		run := days[i].Format("Jan 2")
		if j > i {
			run += " – " + days[j].Format("Jan 2")
		}
		runs, i = append(runs, run), j+1
	}
	if more := len(runs) - registerDaysShown; more > 0 {
		runs = append(runs[:registerDaysShown], fmt.Sprintf("and %d more", more))
	}
	return strings.Join(runs, ", ")
}

// ---------------------------------------------------------------------------
// The kept reports

func (h *RegisterReportHandler) keptRow(r *http.Request, t registerWords, i repository.PosImport) render.RegisterRow {
	at := i.At.In(config.BusinessLocation(r.Context(), h.Location))
	row := render.RegisterRow{
		Name: registerPeriod(i.First, i.Last), URL: fmt.Sprintf("%s/%d", registerKeptPath, i.ID),
		Sub:    fmt.Sprintf("%s · %s · kept %s by %s", i.Register, i.FileName, registerDate(at), i.By),
		Amount: t.money(i.NetCents),
	}
	switch {
	case i.Counted == 0:
		row.Tag = "replaced, not counted"
	case i.Counted < i.Days:
		row.Tag = fmt.Sprintf("counts for %d of %d days", i.Counted, i.Days)
	case i.IncludesTax:
		row.Tag = "with tax"
	}
	if n := len(i.Cautions); n > 0 {
		row.Sub += " · " + plural(n, "warning")
	}
	return row
}

func (h *RegisterReportHandler) keptList(w http.ResponseWriter, r *http.Request) {
	v := render.RegisterKeptView{Title: "Kept register reports", Subtitle: "Sales reports you kept from another register", Active: "kept"}
	switch r.URL.Query().Get("done") {
	case "removed":
		v.Message = "The report was removed. If it had replaced an earlier report, those days count from the earlier one again."
	case "gone":
		v.Message = "That report isn't kept here any more."
	}
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	list, more, err := h.Kept.List(r.Context(), workspaceID(r), max(0, before), registerKeptPage)
	if err != nil {
		h.keptFailed(w, r, v, err)
		return
	}
	t := newRegisterWords(businessCurrency(r))
	v.List = &render.RegisterKeptList{}
	for _, i := range list {
		v.List.Rows = append(v.List.Rows, h.keptRow(r, t, i))
	}
	if more {
		v.List.Next = fmt.Sprintf("%s?before=%d", registerKeptPath, list[len(list)-1].ID)
	}
	h.showKept(w, r, http.StatusOK, v)
}

func (h *RegisterReportHandler) keptReport(w http.ResponseWriter, r *http.Request, id int64) {
	v := render.RegisterKeptView{Title: "Kept register report"}
	i, facts, counted, err := h.Kept.Get(r.Context(), workspaceID(r), id)
	if errors.Is(err, repository.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		h.keptFailed(w, r, v, err)
		return
	}
	cur := businessCurrency(r)
	rep := i.Report(facts)
	result, err := h.workOut(r.Context(), workspaceID(r), rep, cur)
	if err != nil {
		h.keptFailed(w, r, v, err)
		return
	}
	if r.URL.Query().Get("done") == "kept" {
		v.Message = "The report is kept. Your books, stock and orders didn't change."
	}
	at := i.At.In(config.BusinessLocation(r.Context(), h.Location))
	k := &render.RegisterKeptReport{ID: i.ID, Result: registerResult(result, rep, cur)}
	v.Subtitle = i.Register + ", " + k.Result.Period
	k.Facts = []string{
		"Read from “" + i.FileName + "”. The file itself was not saved, nor receipt numbers or names of people.",
		"Kept on " + registerDate(at) + " by " + i.By + ".",
	}
	if i.Skipped > 0 {
		k.Facts = append(k.Facts, plural(i.Skipped, "row")+" of the file left out when it was read.")
	}
	if !i.ByDay {
		k.Facts = append(k.Facts, "The report has one total for all of its days, so it can't be split by day.")
	}
	k.Facts = append(k.Facts, "Products, costs and expenses are compared as they are in AumKeeper today.")
	if unfinished := !i.At.IsZero() && !config.BusinessDate(i.At, config.BusinessLocation(r.Context(), h.Location)).After(i.Through); unfinished {
		k.Facts = append(k.Facts, registerDate(i.Through)+" wasn't over when it was kept, so any later sales that day are not in it.")
	}
	switch {
	case len(counted) == 0:
		k.Counts = "A newer report replaced this one, so it isn't counted in the summary."
	case i.Counted < i.Days:
		k.Counts = "It counts in the summary for " + registerDays(counted) + ". A newer report replaced its other days."
	default:
		k.Counts = "It counts in the summary for " + plural(i.Counted, "day") + "."
	}
	v.Report = k
	h.showKept(w, r, http.StatusOK, v)
}

func (h *RegisterReportHandler) removeKept(w http.ResponseWriter, r *http.Request, id int64) {
	acct, _ := AccountFrom(r.Context())
	done := "removed"
	if err := h.Kept.Remove(r.Context(), workspaceID(r), acct.User, id); errors.Is(err, repository.ErrNotFound) {
		done = "gone" // a second tap, or another business's report
	} else if err != nil {
		h.keptFailed(w, r, render.RegisterKeptView{Title: "Kept register report"}, err)
		return
	}
	http.Redirect(w, r, registerKeptPath+"?done="+done, http.StatusSeeOther)
}

// ---------------------------------------------------------------------------
// The summary

// summary is what the kept reports say of the last 7 or 30 days, up to
// yesterday: a register's report for today is seldom there yet.
func (h *RegisterReportHandler) summary(w http.ResponseWriter, r *http.Request) {
	ctx, ws, n := r.Context(), workspaceID(r), 7
	if r.URL.Query().Get("days") == "30" {
		n = 30
	}
	to := h.today(r).AddDate(0, 0, -1)
	from := to.AddDate(0, 0, 1-n)
	v := render.RegisterKeptView{Title: "Register sales", Subtitle: registerPeriod(from, to), Active: strconv.Itoa(n), Summary: &render.RegisterSummary{}}
	sales, err := h.Kept.Period(ctx, ws, from, to)
	if err != nil {
		h.keptFailed(w, r, v, err)
		return
	}
	if len(sales.Registers) == 0 {
		v.Summary.Empty = "You haven't kept a register report yet."
		h.showKept(w, r, http.StatusOK, v)
		return
	}
	cur := businessCurrency(r)
	items, err := h.items(ctx, ws, cur.Decimals)
	if err != nil {
		h.keptFailed(w, r, v, err)
		return
	}
	rep := posreport.Report{Kind: posreport.ItemSales, From: from, To: to, Lines: posreport.Lines(sales.Facts)}
	if len(sales.Facts) == 0 && len(sales.Taxed) > 0 {
		rep.Lines, rep.NetIncludesTax, sales.Taxed = posreport.Lines(sales.Taxed), true, nil
	}
	counted := sales.Counted()
	for _, i := range counted {
		rep.BeforeDiscounts, rep.TaxUnclear = rep.BeforeDiscounts || i.BeforeDiscounts, rep.TaxUnclear || i.TaxUnclear
	}
	a := posreport.Analyze(posreport.Input{Report: rep, Items: items})

	t := newRegisterWords(cur)
	res := &render.RegisterResult{Period: v.Subtitle, Empty: a.Rows == 0}
	v.Summary.Result = res
	own := render.RegisterFigure{Key: "own", Label: "Sales made in AumKeeper", Value: "Not available", Sub: "They could not be read right now"}
	if books, err := h.Reports.Executive(ctx, ws, from, to); err != nil {
		log.Println("❌ Register summary, own sales:", err)
	} else {
		own.Value = signedAmount(cur, int64(math.Round(books.Sales*100)))
		own.Sub = "On the same days, before tax. They are not added to your register's sales, because one sale can be in both"
	}
	if !res.Empty {
		res.Figures = t.figures(a)[:3] // without net profit: days can be missing
		// These pages are read as the business's results, and they are only
		// what one register's reports say.
		res.Figures[1].Label += " on your register"
		if gross := &res.Figures[2]; a.GrossKnown && !a.SalesIncludeTax {
			gross.Label = strings.Replace(gross.Label, "Gross profit", "Gross profit from your register", 1)
			gross.Sub += ". Rent, wages and other costs are not taken off, and sales made in AumKeeper are not in it"
		}
		res.Figures[0].Label = "Sales on your register"
		if a.SalesIncludeTax {
			res.Figures[0].Label += ", with tax"
		}
		if s := &res.Figures[0]; a.BeforeDiscounts || a.TaxUnclear {
			s.Sub = "Before tax. Some reports don't take off discounts"
			switch {
			case a.BeforeDiscounts && a.TaxUnclear:
				s.Sub = "Some reports don't take off discounts, and some don't say if tax is in them"
			case a.TaxUnclear:
				s.Sub = "After discounts. Some reports don't say if tax is in them"
			}
			if a.RefundCents > 0 {
				s.Sub += ". Refunds of " + t.money(a.RefundCents) + " are taken off"
			}
		}
		for _, s := range a.Suggestions {
			res.Suggestions = append(res.Suggestions, t.suggestion(s))
		}
		res.Sections = t.sections(a)
	}
	res.Figures = append(res.Figures, own)
	t.summaryWarnings(res, a, sales, h.unfinishedDays(r, sales), n)
	res.Warnings = append(res.Warnings, t.keptCautions(counted, len(sales.Registers) > 1)...)
	res.Sections = append(res.Sections, t.summaryDays(sales, from, to)...)
	h.showKept(w, r, http.StatusOK, v)
}

// unfinishedDays are, by register as in sales.Registers, the days that
// weren't over when the report that counts for them was kept.
func (h *RegisterReportHandler) unfinishedDays(r *http.Request, sales repository.PosPeriodSales) [][]time.Time {
	loc := config.BusinessLocation(r.Context(), h.Location)
	out := make([][]time.Time, len(sales.Registers))
	for n, reg := range sales.Registers {
		add := func(day, kept time.Time) {
			if !config.BusinessDate(kept, loc).After(day) {
				out[n] = append(out[n], day)
			}
		}
		for _, s := range reg.Sales {
			add(s.Day, s.KeptAt)
		}
		for _, p := range reg.Periods {
			add(p.Last, p.At)
		}
	}
	return out
}

// summaryCautions is how many different warnings of its reports a summary
// repeats.
const summaryCautions = 6

// keptCautions repeats what the owner was told about the reports behind a
// summary, once for all the reports it is about.
func (t registerWords) keptCautions(counted []repository.PosImport, many bool) []string {
	about := map[string][]repository.PosImport{}
	var order []string
	add := func(s string, i repository.PosImport) {
		if about[s] == nil {
			order = append(order, s)
		}
		about[s] = append(about[s], i)
	}
	for _, i := range counted {
		if i.StatedCents != nil && *i.StatedCents != i.NetCents {
			add(fmt.Sprintf("The report's own total is %s, but its rows add up to %s. The figures here use the rows.", t.money(*i.StatedCents), t.money(i.NetCents)), i)
		}
		for _, c := range i.Cautions {
			add(c, i)
		}
	}
	slices.SortStableFunc(order, func(a, b string) int { return len(about[b]) - len(about[a]) })
	var out []string
	for _, s := range order[:min(len(order), summaryCautions)] {
		who := plural(len(about[s]), "report")
		if i := about[s][0]; len(about[s]) == 1 {
			who = registerPeriod(i.First, i.Last)
			if many {
				who = i.Register + ", " + who
			}
		}
		out = append(out, who+": "+s)
	}
	if more := len(order) - len(out); more > 0 {
		out = append(out, fmt.Sprintf("There %s %s about these reports. Open them under “Kept reports” to see all.", pluralWord(more, "is", "are"), pluralWord(more, "1 more warning", fmt.Sprintf("%d more warnings", more))))
	}
	return out
}

func (t registerWords) summaryWarnings(res *render.RegisterResult, a posreport.Result, sales repository.PosPeriodSales, unfinished [][]time.Time, n int) {
	for k, reg := range sales.Registers {
		name := ""
		if len(sales.Registers) > 1 {
			name = reg.Name + ": "
		}
		switch {
		case len(reg.Missing) == n:
			res.Warnings = append(res.Warnings, name+"No report for any of these "+strconv.Itoa(n)+" days.")
		case len(reg.Missing) > 0:
			res.Warnings = append(res.Warnings, fmt.Sprintf("%sNo report for %d of these %d days: %s. The figures leave them out.", name, len(reg.Missing), n, registerDays(reg.Missing)))
		}
		if len(reg.Quiet) > 0 {
			res.Warnings = append(res.Warnings, fmt.Sprintf("%sYour report has no sales for %s. If you were open then, export those days again.", name, registerDays(reg.Quiet)))
		}
		if len(unfinished[k]) > 0 {
			res.Warnings = append(res.Warnings, fmt.Sprintf("%sYour report for %s was kept before the day was over. If you sold anything after that, export that day again and keep the new report.", name, registerDays(unfinished[k])))
		}
	}
	for _, p := range sales.Partial {
		res.Warnings = append(res.Warnings, fmt.Sprintf("%s has one total of %s for %s. It goes beyond the days on this page and can't be split, so it isn't counted here.",
			p.Register, t.money(p.NetCents), registerPeriod(p.First, p.Last)))
	}
	if len(sales.Taxed) > 0 {
		var with int64
		for _, f := range sales.Taxed {
			with += f.NetCents
		}
		res.Warnings = append(res.Warnings, "Some reports only have sales with tax in them: "+t.money(with)+". They are not in the figures here, because the tax isn't yours.")
	}
	if a.NoQuantityRows > 0 {
		res.Warnings = append(res.Warnings, t.warnings(posreport.Result{NoQuantityRows: a.NoQuantityRows})...)
	}
}

// summaryDays lists every day with what the registers sold or that nobody
// gave a report, and the totals that cover several days.
func (t registerWords) summaryDays(sales repository.PosPeriodSales, from, to time.Time) []render.RegisterSection {
	many := len(sales.Registers) > 1
	var rows []render.RegisterRow
	for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
		for _, reg := range sales.Registers {
			row := render.RegisterRow{Name: d.Format("Mon, Jan 2, 2006"), Amount: "In a total", Tag: "below"}
			if many {
				row.Sub = reg.Name
			}
			for _, s := range reg.Sales {
				if s.Day.Equal(d) {
					row.Amount, row.Tag = t.money(s.NetCents), ""
					if s.IncludesTax {
						row.Tag = "with tax"
					}
				}
			}
			if slices.ContainsFunc(reg.Missing, d.Equal) {
				row.Amount, row.Tag = "No report", ""
			}
			if slices.ContainsFunc(reg.Quiet, d.Equal) {
				row.Amount, row.Tag = "None", "in the report"
			}
			rows = append(rows, row)
		}
	}
	out := []render.RegisterSection{registerList("days", "Sales by day", "From your register's reports.", rows, len(rows))}
	var totals []render.RegisterRow
	for _, reg := range sales.Registers {
		for _, p := range reg.Periods {
			row := render.RegisterRow{Name: registerPeriod(p.First, p.Last), URL: fmt.Sprintf("%s/%d", registerKeptPath, p.ID), Sub: p.Register, Amount: t.money(p.NetCents), Tag: "counted here"}
			if p.IncludesTax {
				row.Tag = "with tax"
			}
			totals = append(totals, row)
		}
	}
	for _, p := range sales.Partial {
		totals = append(totals, render.RegisterRow{Name: registerPeriod(p.First, p.Last), URL: fmt.Sprintf("%s/%d", registerKeptPath, p.ID), Sub: p.Register, Amount: t.money(p.NetCents), Tag: "not counted here"})
	}
	if len(totals) > 0 {
		out = append(out, registerList("totals", "Totals for several days", "One total for the whole stretch, so it can't be split by day.", totals, len(totals)))
	}
	return out
}
