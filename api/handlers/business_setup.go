package handlers

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"aumkeeper/internal/httpsec"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// BusinessSetupPath is the second setup step, right after the business is
// created (#936): where the business is and when it is open. It reuses the
// store's details and pickup hours, so the owner enters them once. The
// store stays private until the owner puts it live on /online-store.
const BusinessSetupPath = "/setup/business"

// afterBusinessSetup is where the setup steps end.
const afterBusinessSetup = "/dashboard?welcome=1"

type businessSetupDay struct {
	Weekday       int
	Name          string
	Opens, Closes string
}

type businessSetupView struct {
	Account      render.AccountBar
	BusinessName string
	Address      string
	Phone        string
	Days         []businessSetupDay
	Error        string
}

// defaultSetupDays lists the week with no hours filled in (#1259). Hours
// the owner didn't type would become real limits: a store with hours set
// refuses pickup orders outside them, so pre-filled Monday to Saturday,
// 9 to 5 sent new stores live closed on Sundays and every evening. With no
// hours a store takes pickup orders at any time and never claims to be open
// (#523); the owner adds hours only to limit when orders come in.
func defaultSetupDays() []businessSetupDay {
	days := make([]businessSetupDay, 0, 7)
	for _, d := range []time.Weekday{time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday, time.Saturday, time.Sunday} {
		days = append(days, businessSetupDay{Weekday: int(d), Name: d.String()})
	}
	return days
}

// storeSlugFor turns a business name into a store web address:
// "Joe's Café & Deli" becomes "joe-s-caf-deli".
func storeSlugFor(name string) string {
	var b strings.Builder
	dash := false
	for _, c := range strings.ToLower(name) {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			b.WriteRune(c)
			dash = false
		case b.Len() > 0 && !dash:
			b.WriteByte('-')
			dash = true
		}
	}
	slug := strings.Trim(b.String(), "-")
	if len(slug) > 50 {
		slug = strings.Trim(slug[:50], "-")
	}
	if slug == "" || reservedStoreSlugs[slug] {
		slug = strings.Trim(slug+"-store", "-")
	}
	return slug
}

// NewBusinessSetupHandler serves GET and POST BusinessSetupPath. Owners and
// managers only; a business that already has a store is sent to its
// settings instead, so nothing set there is overwritten.
func NewBusinessSetupHandler(db repository.CommerceDB) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		acct, ok := AccountFrom(r.Context())
		ws := workspaceID(r)
		if !ok || !acct.CanManageTeam() || ws <= 0 || acct.Workspace == nil {
			http.Error(w, "Manager access required", http.StatusForbidden)
			return
		}
		view := businessSetupView{Account: accountBar(acct), BusinessName: acct.Workspace.Name, Days: defaultSetupDays()}
		renderPage := func(status int) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(status)
			_ = commercePages.ExecuteTemplate(w, "business_setup.html", view)
		}

		if _, err := repository.OwnerStorefront(r.Context(), db, ws); err == nil {
			http.Redirect(w, r, "/online-store#store-details", http.StatusSeeOther)
			return
		} else if !errors.Is(err, pgx.ErrNoRows) {
			log.Printf("business setup workspace=%d: %v", ws, err)
			http.Redirect(w, r, afterBusinessSetup, http.StatusSeeOther)
			return
		}
		if r.Method == http.MethodGet {
			renderPage(http.StatusOK)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
		if !httpsec.IsSameOrigin(r) {
			http.Error(w, "This request came from another site and was blocked.", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16384)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form", http.StatusBadRequest)
			return
		}
		view.Address = strings.TrimSpace(r.PostForm.Get("address"))
		view.Phone = strings.TrimSpace(r.PostForm.Get("phone"))
		for i := range view.Days {
			d := fmt.Sprint(view.Days[i].Weekday)
			view.Days[i].Opens, view.Days[i].Closes = r.PostForm.Get("opens-"+d), r.PostForm.Get("closes-"+d)
		}
		hours, _, _, valid := parsePickupHours(r.PostForm)
		store := repository.Storefront{WorkspaceID: ws, DisplayName: strings.TrimSpace(acct.Workspace.Name),
			PickupAddress: view.Address, PublicPhone: view.Phone, Slug: storeSlugFor(acct.Workspace.Name)}
		switch {
		case !valid:
			view.Error = "Check the hours: enter both an opening and a closing time for each day you're open, or leave the day blank."
		case view.Address == "":
			view.Error = "Enter your business address, so customers know where to find you."
		default:
			if problem := storeDetailsProblem(store); problem != "" && !strings.Contains(problem, "URL identifier") {
				view.Error = problem
			}
		}
		if view.Error != "" {
			renderPage(http.StatusUnprocessableEntity)
			return
		}
		if err := saveSetupStore(r.Context(), db, store); err != nil {
			log.Printf("business setup save failed workspace=%d: %v", ws, err)
			view.Error = "Your details couldn't be saved just now. Please try again, or skip this step and add them later."
			renderPage(http.StatusServiceUnavailable)
			return
		}
		beginner, ok := db.(interface {
			Begin(context.Context) (pgx.Tx, error)
		})
		if ok && len(hours) > 0 {
			if err := repository.SavePickupSchedule(r.Context(), beginner, ws, hours, 0, 0); err != nil {
				log.Printf("business setup hours failed workspace=%d: %v", ws, err)
			}
		}
		log.Printf("growth_event=business_setup_completed workspace_id=%d days_open=%d", ws, len(hours))
		http.Redirect(w, r, afterBusinessSetup, http.StatusSeeOther)
	})
}

// saveSetupStore creates the private store, adding -2, -3 and so on to
// its web address if another store already uses it.
func saveSetupStore(ctx context.Context, db repository.CommerceDB, s repository.Storefront) error {
	base := s.Slug
	for i := 1; ; i++ {
		if i > 1 {
			s.Slug = fmt.Sprintf("%s-%d", base, i)
		}
		if i > 20 {
			s.Slug = fmt.Sprintf("%s-%d", base, s.WorkspaceID)
		}
		err := repository.SaveStorefrontDetails(ctx, db, s.WorkspaceID, s)
		var pgErr *pgconn.PgError
		if err == nil || i > 20 || !errors.As(err, &pgErr) || pgErr.Code != "23505" {
			return err
		}
	}
}
