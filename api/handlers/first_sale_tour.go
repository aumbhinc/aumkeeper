package handlers

import (
	"log"
	"net/http"

	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// First-sale tour actions (#1177). All are POST, owners and admins only.
const (
	TourSkipPath   = "/dashboard/first-sale-tour/skip"
	TourResumePath = "/dashboard/first-sale-tour/resume"
	// TourPracticePath is the sample shop: practice there touches no real
	// products, stock or sales (review of #1187).
	TourPracticePath = "/demo"
	// TourReportPath notes that the owner went to look at their sale, then
	// opens the sales list.
	TourReportPath = "/dashboard/first-sale-tour/report"
)

// FirstSaleTourHandler saves the owner's choices in the first-sale tour.
// The workspace and user always come from the signed-in session.
type FirstSaleTourHandler struct {
	Tours *repository.FirstSaleTourRepository
}

func (h *FirstSaleTourHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.Workspace == nil || !acct.CanManageTeam() {
		http.Error(w, "Only owners and admins can use the first-sale tour.", http.StatusForbidden)
		return
	}
	ws, user := acct.Workspace.ID, acct.User.ID
	to := "/dashboard"
	var err error
	switch r.URL.Path {
	case TourSkipPath:
		err = h.Tours.Skip(r.Context(), ws, user)
	case TourResumePath:
		err = h.Tours.Resume(r.Context(), ws, user)
	case TourReportPath:
		// Only counts once there is a sale to look at; otherwise just go
		// to the sales list.
		to = "/orders"
		var t repository.FirstSaleTour
		if t, err = h.Tours.Get(r.Context(), ws, user); err == nil && t.HasSale {
			err = h.Tours.MarkReportSeen(r.Context(), ws, user)
		}
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Println("❌ first sale tour:", err)
		http.Error(w, "Could not save your place in the tour. Please try again.", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// firstSaleTourView turns saved progress into what the owner sees. It is nil
// when the tour should not appear: an older business that never used it.
func firstSaleTourView(t repository.FirstSaleTour) *render.FirstSaleTourView {
	if !t.Started && (!t.NewBusiness || (t.HasProduct && (t.HasSale || t.HasOrder))) {
		// Never shown, and the business already rings up sales (an open
		// order counts here, as on the rest of the dashboard): leave it
		// alone. Step 2 itself still needs a completed sale.
		return nil
	}
	steps := []render.SetupStep{
		{Label: "Add your first product", Href: "/addproduct?next=order", Done: t.HasProduct,
			Hint: "Add one thing you sell, with its price and how many you have."},
		{Label: "Ring up a sale", Href: "/addorder", Done: t.HasSale,
			Hint: "Pick your product and place the sale, just like at the counter."},
		{Label: "See your sale in your sales list", Done: t.HasSale && t.ReportSeen,
			Hint: "Every completed sale shows up there, with its date and total."},
	}
	v := &render.FirstSaleTourView{Steps: steps, SkipPath: TourSkipPath, ResumePath: TourResumePath, PracticePath: TourPracticePath, ReportPath: TourReportPath}
	for i := range steps {
		if steps[i].Done {
			v.Done++
		}
	}
	// A step is open only once the ones before it are done.
	for i := range steps {
		if !steps[i].Done {
			v.Next = i
			break
		}
	}
	v.Percent = 100 * v.Done / len(steps)
	switch {
	case v.Done == len(steps) && t.Skipped:
		// Finished and closed by the owner: the card goes away for good.
		return nil
	case v.Done == len(steps):
		v.State = "done"
	case t.Skipped:
		v.State = "skipped"
	default:
		v.State, v.Active = "active", true
	}
	return v
}
