package handlers

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/mail"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/httpsec"
	"aumkeeper/internal/pickupexpiry"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type merchantStoreView struct {
	Account  render.AccountBar
	StoreURL string
	// StoreAddress is StoreURL as people read it, without https://.
	StoreAddress string
	// ShopDomain builds the live address preview; Saved confirms a save.
	ShopDomain string
	// Notice confirms what the last action did ("Saved.", "Your store
	// is live.", "Your store is now private.").
	Notice       string
	Error        string
	BrandError   string
	PublishError bool
	Ordering     bool
	// Products is how many products customers would see.
	Products int
	// QuoteOnly is how many priced items only take quotes; see quoteOnlyCount.
	QuoteOnly int
	// Pickup hours, closed days and pause (#523).
	PickupDays   []pickupDayRow
	Closures     []domain.PickupClosure
	PickupStatus string
	PickupError  string
	Today        string
	// Scheduled pickup times (#531).
	SlotMinutes, SlotCapacity int
	SlotSummary               string
	// PickupRules are the owner's deadlines for pickup orders, and
	// RulesSummary says what they mean (#1556).
	PickupRules  domain.PickupRules
	RulesSummary string
	// AutoCancel is true while orders past their deadline are cancelled
	// automatically (pickupexpiry.Enabled).
	AutoCancel bool
	// ProductLinks are the products customers see, for share links (#1192).
	ProductLinks []repository.PublicProduct
	// BusinessName names the business on the Go Online button before a
	// store exists.
	BusinessName string
	// Readiness is the launch checklist and price warnings; nil if it
	// could not be loaded.
	Readiness *repository.StorefrontReadiness
	// LeftOut names products Go online left out, right after it did.
	LeftOut *leftOutView
	repository.Storefront
}

// pickupDayRow is one weekday's pickup hours on the settings form
// ("" = no pickup that day).
type pickupDayRow struct {
	Weekday       int
	Name          string
	Opens, Closes string
}

var pickupErrors = map[string]string{
	"hours":   "Check the pickup hours: enter both an opening and a closing time for each day you take orders, and prep and last-order times of 0 to 720 minutes.",
	"closure": "Choose a date for the closed day, and keep its note to 120 characters.",
	"rules":   "Check the order rules: 1 to 168 hours to accept, 0 to 60 days to collect, and a cancellation note of up to 300 characters. Nothing was changed.",
	"slots":   "Check the pickup times: a time length of 5 to 240 minutes and 1 to 100 orders per time, or leave the length blank to let customers order without choosing a time.",
}

// parsePickupHours reads the weekly hours form. A day with both times
// blank has no pickup; a closing time at or before the opening time runs
// past midnight, and a closing time of 00:00 means midnight.
func parsePickupHours(form map[string][]string) (hours []domain.PickupInterval, prep, cutoff int, ok bool) {
	get := func(k string) string {
		if v := form[k]; len(v) > 0 {
			return strings.TrimSpace(v[0])
		}
		return ""
	}
	minutes := func(v string) (int, bool) {
		t, err := time.Parse("15:04", v)
		if err != nil {
			return 0, false
		}
		return t.Hour()*60 + t.Minute(), true
	}
	for d := 0; d < 7; d++ {
		o, c := get("opens-"+strconv.Itoa(d)), get("closes-"+strconv.Itoa(d))
		if o == "" && c == "" {
			continue
		}
		opens, ok1 := minutes(o)
		closes, ok2 := minutes(c)
		if closes == 0 {
			closes = 1440
		}
		h := domain.PickupInterval{Weekday: time.Weekday(d), Opens: opens, Closes: closes}
		if !ok1 || !ok2 || !h.Valid() {
			return nil, 0, 0, false
		}
		hours = append(hours, h)
	}
	number := func(k string) (int, bool) {
		v := get(k)
		if v == "" {
			return 0, true
		}
		n := 0
		for _, c := range v {
			if c < '0' || c > '9' || n > 720 {
				return 0, false
			}
			n = n*10 + int(c-'0')
		}
		return n, n <= 720
	}
	prep, ok1 := number("prep")
	cutoff, ok2 := number("cutoff")
	return hours, prep, cutoff, ok1 && ok2
}

func clockInput(m int) string {
	if m == 1440 {
		return "00:00"
	}
	return time.Date(2000, 1, 1, m/60, m%60, 0, 0, time.UTC).Format("15:04")
}

// onlineStoreNotices confirm the resulting state after each action.
var onlineStoreNotices = map[string]string{
	"1":        "Saved. Whether customers can see your store has not changed.",
	"live":     "Your store is live. Customers can see it now.",
	"online":   "You're online. Share your link below. Customers can see your store and products now.",
	"private":  "Your store is now private. Customers can't see it, and you can still preview it.",
	"branding": "Store branding saved.",
	"pickup":   "Pickup hours saved.",
	"closure":  "Closed days saved.",
	"slots":    "Pickup times saved. Orders already placed keep their times.",
	"rules":    "Order rules saved. They apply to new orders. Orders already placed keep the rules they were placed under.",
	"paused":   "Pickup orders are paused. Customers can still browse, and orders already placed are not affected.",
	"resumed":  "Pickup orders are on again.",
	"age-gate": "Age check saved.",
}

var storeSlugPattern = regexp.MustCompile("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")

// storeLinkHosts are the hosts an owner's own store link can be on. A link
// to any other site is refused rather than mined for a name (#1191).
func storeLinkHosts(shopDomain string) []string {
	hosts := []string{"aumkeeper.com"}
	if d := strings.ToLower(strings.Trim(shopDomain, ". ")); d != "" && d != "aumkeeper.com" {
		hosts = append(hosts, d)
	}
	return hosts
}

// errForeignStoreLink is returned for a link to a site that is not ours.
var errForeignStoreLink = errors.New("store link is on another site")

// normalizeStoreSlug turns what an owner types in the web address box into
// the store's identifier. Owners often type or paste their whole link
// ("www.aumkeeper.com/mainstreetmarket", "https://aumkeeper.com/shop/MainStreetMarket",
// "mainstreetmarket.shop.example"), which the browser used to refuse with only
// "Please match the requested format" (#1188, #1191). From a link on one of
// hosts it keeps the last part of the path, or with no path the store's own
// subdomain. Spaces and underscores become hyphens. The result is still
// checked by storeDetailsProblem; leading or trailing hyphens are left for it
// to refuse.
func normalizeStoreSlug(in string, hosts []string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(in))
	s = strings.TrimPrefix(strings.TrimPrefix(s, "https://"), "http://")
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	s = strings.Trim(s, "/")
	host, path, hasPath := strings.Cut(s, "/")
	if hasPath || strings.Contains(host, ".") {
		host, _, _ = strings.Cut(host, ":")
		host = strings.TrimPrefix(host, "www.")
		sub, trusted := "", false
		for _, h := range hosts {
			if host == h {
				trusted = true
			} else if strings.HasSuffix(host, "."+h) {
				trusted, sub = true, strings.TrimSuffix(host, "."+h)
			}
		}
		if !trusted {
			return strings.NewReplacer(" ", "-", "_", "-").Replace(s), errForeignStoreLink
		}
		s = sub
		if path = strings.Trim(path, "/"); path != "" {
			s = path[strings.LastIndex(path, "/")+1:]
		}
	}
	return strings.NewReplacer(" ", "-", "_", "-").Replace(s), nil
}

// reservedStoreSlugs match the storefronts table's CHECK constraint.
var reservedStoreSlugs = map[string]bool{"www": true, "api": true, "admin": true, "app": true, "mail": true, "auth": true, "support": true, "shop": true, "dashboard": true, "static": true, "assets": true}

// storeDetailsProblem checks the details form against the storefronts
// table's limits, so a bad field gets a message naming it instead of a
// database error (#144). It returns "" when the details can be saved.
func storeDetailsProblem(s repository.Storefront) string {
	for _, v := range []string{s.DisplayName, s.Description, s.ContactEmail, s.PickupAddress, s.PublicPhone, s.ArrivalInstructions} {
		// PostgreSQL rejects NUL bytes and invalid UTF-8 in text.
		if !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
			return "Remove unsupported characters from the store details."
		}
	}
	switch {
	case s.DisplayName == "" || !storeSlugPattern.MatchString(s.Slug):
		return "Enter a store name and a URL identifier using lowercase letters, numbers or hyphens."
	case reservedStoreSlugs[s.Slug]:
		return "That URL identifier is reserved. Choose another."
	case utf8.RuneCountInString(s.DisplayName) > 120:
		return "Use a store name of 120 characters or fewer."
	case utf8.RuneCountInString(s.Description) > 2000:
		return "Use a description of 2,000 characters or fewer."
	case utf8.RuneCountInString(s.ContactEmail) > 254:
		return "Use a contact email of 254 characters or fewer."
	case utf8.RuneCountInString(s.PickupAddress) > 320:
		return "Use a pickup address of 320 characters or fewer."
	case utf8.RuneCountInString(s.ArrivalInstructions) > 1000:
		return "Use arrival instructions of 1,000 characters or fewer."
	case !validStorePhone(s.PublicPhone):
		return "Enter a public phone number with 7 to 15 digits."
	}
	if s.ContactEmail != "" {
		addr, err := mail.ParseAddress(s.ContactEmail)
		if err != nil || addr.Address != s.ContactEmail {
			return "Enter a valid public contact email."
		}
	}
	return ""
}

func validStorePhone(phone string) bool {
	if phone == "" {
		return true
	}
	digits := 0
	for _, c := range phone {
		switch {
		case c >= '0' && c <= '9':
			digits++
		case strings.ContainsRune("+ .()-", c):
		default:
			return false
		}
	}
	return len(phone) <= 40 && digits >= 7 && digits <= 15
}

var storeBrandErrors = map[string]string{
	"image-large":   "Choose a picture up to 5 MB.",
	"image-missing": "Choose a picture to upload.",
	"image-invalid": "Choose a readable JPEG, PNG, GIF or WebP picture within the image size limits.",
}

// ordering says whether shoppers can place orders on this server.
func NewMerchantStoreHandler(db repository.CommerceDB, shopDomain string, ordering ...bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		acct, ok := AccountFrom(r.Context())
		if !ok || !acct.CanManageTeam() || workspaceID(r) <= 0 {
			http.Error(w, "Manager access required", http.StatusForbidden)
			return
		}
		ws := workspaceID(r)
		account := accountBar(acct)
		renderPage := func(status int, view merchantStoreView) {
			view.Account = account
			view.Ordering = len(ordering) > 0 && ordering[0]
			view.ShopDomain = shopDomain
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(status)
			_ = commercePages.ExecuteTemplate(w, "merchant_store.html", view)
		}

		if r.Method == http.MethodPost {
			// Reject cross-site posts with the same rule as the site-wide
			// check. Requiring Sec-Fetch-Site blocked every save from
			// browsers that do not send it, without a log line (#144).
			if !httpsec.IsSameOrigin(r) {
				log.Printf("storefront save rejected workspace=%d reason=cross_site", ws)
				http.Error(w, "This request came from another site and was blocked.", http.StatusForbidden)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 16384)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Invalid form", http.StatusBadRequest)
				return
			}
			// The age check at the store's door (#1166): none, 18 or 21.
			if r.PostForm.Get("action") == "age-gate" {
				age := 0
				if raw := strings.TrimSpace(r.PostForm.Get("age")); raw != "" {
					n, err := strconv.Atoi(raw)
					if err != nil || (n != 18 && n != 21) {
						http.Error(w, "Choose no age check, 18 or 21.", http.StatusUnprocessableEntity)
						return
					}
					age = n
				}
				switch err := repository.SetStorefrontAgeGate(r.Context(), db, ws, age); {
				case errors.Is(err, pgx.ErrNoRows):
					http.Redirect(w, r, "/online-store#store-details", http.StatusSeeOther)
				case err != nil:
					log.Printf("age gate save failed workspace=%d error_type=%T", ws, err)
					http.Error(w, "Store settings are temporarily unavailable. Please try again.", http.StatusServiceUnavailable)
				default:
					log.Printf("age gate workspace=%d by user=%d age=%d", ws, acct.User.ID, age)
					http.Redirect(w, r, "/online-store?saved=age-gate#age-gate", http.StatusSeeOther)
				}
				return
			}
			if action := r.PostForm.Get("action"); strings.HasPrefix(action, "pickup-") {
				handlePickupSettings(w, r, db, acct.User, ws, action)
				return
			}
			// Go Online (#1192): the owner's one approval sets up the store
			// from the business name if needed, shows the products and
			// switches the store on. Ordering keeps its own requirements.
			if r.PostForm.Get("action") == "go-online" {
				beginner, ok := db.(interface {
					Begin(context.Context) (pgx.Tx, error)
				})
				if !ok {
					http.Error(w, "Store settings are temporarily unavailable. Please try again.", http.StatusServiceUnavailable)
					return
				}
				res, err := repository.GoOnline(r.Context(), beginner, ws)
				var pgErr *pgconn.PgError
				switch {
				case errors.As(err, &pgErr) && pgErr.Code == "23514":
					log.Printf("go online refused workspace=%d constraint=%s", ws, pgErr.ConstraintName)
					renderPage(http.StatusConflict, merchantStoreView{Storefront: repository.Storefront{WorkspaceID: ws}, Error: "This business can't go online yet. Contact support."})
				case err != nil:
					log.Printf("go online failed workspace=%d error_type=%T", ws, err)
					http.Error(w, "Store settings are temporarily unavailable. Please try again.", http.StatusServiceUnavailable)
				default:
					log.Printf("go online workspace=%d by user=%d created=%t products_shown=%d left_out=%d", ws, acct.User.ID, res.Created, res.ProductsShown, res.LeftOut)
					http.Redirect(w, r, "/online-store?saved=online"+leftOutQuery(res.LeftOut)+"#store-state", http.StatusSeeOther)
				}
				return
			}
			// Going live and making private are their own actions, so
			// saving the details below never changes what customers see.
			if action := r.PostForm.Get("action"); action == "publish" || action == "unpublish" {
				live := action == "publish"
				var err error
				if live && len(ordering) > 0 && ordering[0] {
					err = repository.PublishPickupStorefront(r.Context(), db, ws)
				} else {
					err = repository.SetStorefrontLive(r.Context(), db, ws, live)
				}
				switch {
				case errors.Is(err, repository.ErrPickupAddressRequired):
					http.Redirect(w, r, "/online-store?publish=address#store-details", http.StatusSeeOther)
				case errors.Is(err, pgx.ErrNoRows):
					http.Redirect(w, r, "/online-store", http.StatusSeeOther)
				case err != nil:
					log.Printf("storefront publish failed workspace=%d error_type=%T", ws, err)
					http.Error(w, "Store settings are temporarily unavailable. Please try again.", http.StatusServiceUnavailable)
				case live:
					http.Redirect(w, r, "/online-store?saved=live", http.StatusSeeOther)
				default:
					http.Redirect(w, r, "/online-store?saved=private", http.StatusSeeOther)
				}
				return
			}
			s := repository.Storefront{
				WorkspaceID: ws, Slug: strings.TrimSpace(r.PostForm.Get("slug")),
				DisplayName: strings.TrimSpace(r.PostForm.Get("name")), Description: r.PostForm.Get("description"),
				ContactEmail: strings.TrimSpace(r.PostForm.Get("email")), PublicPhone: strings.TrimSpace(r.PostForm.Get("phone")),
				PickupAddress:       strings.TrimSpace(r.PostForm.Get("pickup-address")),
				ArrivalInstructions: strings.TrimSpace(r.PostForm.Get("arrival-instructions")),
			}
			typedSlug := s.Slug
			slug, slugErr := normalizeStoreSlug(s.Slug, storeLinkHosts(shopDomain))
			s.Slug = slug
			showError := func(status int, message string) {
				// Keep what the owner typed in the box, so nothing is lost.
				if slugErr != nil {
					s.Slug = typedSlug
				}
				renderPage(status, merchantStoreView{Storefront: s, Error: message})
			}
			if slugErr != nil {
				showError(http.StatusBadRequest, "That link is to another website. Enter just your store's name, for example mainstreetmarket.")
				return
			}
			if msg := storeDetailsProblem(s); msg != "" {
				showError(http.StatusBadRequest, msg)
				return
			}
			if err := repository.SaveStorefrontDetails(r.Context(), db, ws, s); err != nil {
				var pgErr *pgconn.PgError
				if errors.As(err, &pgErr) {
					log.Printf("storefront save failed workspace=%d sqlstate=%s constraint=%s", ws, pgErr.Code, pgErr.ConstraintName)
					switch pgErr.Code {
					case "23505":
						showError(http.StatusConflict, "This URL identifier is already in use. Choose another.")
						return
					case "23514":
						showError(http.StatusBadRequest, "Check the field limits and choose a different URL identifier.")
						return
					}
				} else {
					log.Printf("storefront save failed workspace=%d error_type=%T", ws, err)
				}
				showError(http.StatusServiceUnavailable, "Store settings are temporarily unavailable. Please try again or contact support.")
				return
			}
			http.Redirect(w, r, "/online-store?saved=1", http.StatusSeeOther)
			return
		}
		s, err := repository.OwnerStorefront(r.Context(), db, ws)
		if errors.Is(err, pgx.ErrNoRows) {
			s, err = repository.Storefront{WorkspaceID: ws}, nil
		}
		if err != nil {
			http.Error(w, "Settings unavailable", http.StatusServiceUnavailable)
			return
		}
		view := merchantStoreView{
			Storefront: s, Notice: onlineStoreNotices[r.URL.Query().Get("saved")],
			BrandError:   storeBrandErrors[r.URL.Query().Get("brand-error")],
			PublishError: r.URL.Query().Get("publish") == "address",
			PickupError:  pickupErrors[r.URL.Query().Get("pickup-error")],
		}
		if s.Slug != "" {
			// The address is shown while hidden too, so the owner knows
			// where the store will be.
			view.StoreURL = "/shop/" + s.Slug
			if shopDomain != "" {
				view.StoreURL = "https://" + s.Slug + "." + shopDomain + view.StoreURL
				view.StoreAddress = strings.TrimPrefix(view.StoreURL, "https://")
			} else {
				// Without shop subdomains the store lives under the app's
				// own host. Show that host too: a bare /shop/... path opens
				// nothing when an owner pastes it into a text or a bio (#1272).
				view.StoreAddress = r.Host + view.StoreURL
			}
			if view.Products, err = repository.StorefrontProductCount(r.Context(), db, ws); err != nil {
				http.Error(w, "Settings unavailable", http.StatusServiceUnavailable)
				return
			}
			if err := fillPickupSettings(r.Context(), db, &view); err != nil {
				log.Printf("pickup settings unavailable workspace=%d: %v", ws, err)
				http.Error(w, "Settings unavailable", http.StatusServiceUnavailable)
				return
			}
			if s.Enabled {
				if view.ProductLinks, err = repository.StoreProductLinks(r.Context(), db, ws); err != nil {
					log.Printf("product links unavailable workspace=%d: %v", ws, err)
				}
			}
			view.QuoteOnly = quoteOnlyCount(r.Context(), db, s, len(ordering) > 0 && ordering[0])
			if ready, err := repository.LoadStorefrontReadiness(r.Context(), db, ws); err != nil {
				log.Printf("store readiness unavailable workspace=%d: %v", ws, err)
			} else {
				view.Readiness = &ready
			}
		}
		if s.Slug == "" {
			_ = db.QueryRow(r.Context(), `SELECT name FROM workspaces WHERE id=$1`, ws).Scan(&view.BusinessName)
		}
		if r.URL.Query().Get("left") == "1" {
			view.LeftOut = loadLeftOut(r, db, ws, true)
		}
		renderPage(http.StatusOK, view)
	})
}

// fillPickupSettings loads the pickup hours form, closed days and what
// customers see right now.
func fillPickupSettings(ctx context.Context, db repository.CommerceDB, view *merchantStoreView) error {
	now := time.Now()
	sched, err := repository.LoadPickupSchedule(ctx, db, view.Storefront, now)
	if err != nil {
		return err
	}
	if view.Closures, err = repository.PickupClosures(ctx, db, view.Storefront); err != nil {
		return err
	}
	for _, day := range weekdayOrder {
		row := pickupDayRow{Weekday: int(day), Name: day.String()}
		for _, h := range sched.Hours {
			if h.Weekday == day && row.Opens == "" {
				row.Opens, row.Closes = clockInput(h.Opens), clockInput(h.Closes)
			}
		}
		view.PickupDays = append(view.PickupDays, row)
	}
	view.Today = now.In(sched.Location).Format(time.DateOnly)
	open, cfg, err := repository.OpenPickupSlots(ctx, db, view.Storefront, now)
	if err != nil {
		return err
	}
	view.SlotMinutes, view.SlotCapacity = cfg.SlotMinutes, cfg.Capacity
	switch {
	case !cfg.Enabled():
		view.SlotSummary = "Customers do not choose a pickup time."
	case len(sched.Hours) == 0:
		view.SlotSummary = "Add pickup hours above for these settings to apply. Until then customers do not choose a pickup time."
	default:
		view.SlotSummary = fmt.Sprintf("Customers can choose from %d open pickup times in the next %d days (at most %d orders each).", len(open), domain.PickupSlotHorizonDays, cfg.Capacity)
	}
	if view.PickupRules, err = repository.PickupRulesFor(ctx, db, view.WorkspaceID); err != nil {
		return err
	}
	view.RulesSummary, view.AutoCancel = pickupRulesSummary(view.PickupRules), pickupexpiry.Enabled(os.Getenv)
	switch a := sched.At(now); {
	case a.Open && a.HoursSet:
		view.PickupStatus = "Customers can place pickup orders now."
	case a.Open:
		view.PickupStatus = "No pickup hours are set, so customers can place pickup orders at any time. Add hours to limit when."
	default:
		view.PickupStatus = a.Message(now)
	}
	return nil
}

// handlePickupSettings saves pickup hours and closed days, and pauses or
// resumes pickup orders. The caller checked the owner or admin role and
// the same-origin rule.
func handlePickupSettings(w http.ResponseWriter, r *http.Request, db repository.CommerceDB, actor domain.User, ws int, action string) {
	beginner, ok := db.(interface {
		Begin(context.Context) (pgx.Tx, error)
	})
	if !ok {
		http.Error(w, "Store settings are temporarily unavailable. Please try again.", http.StatusServiceUnavailable)
		return
	}
	var err error
	saved, problem := "", ""
	switch action {
	case "pickup-pause", "pickup-resume":
		err = repository.SetPickupPaused(r.Context(), beginner, ws, actor, action == "pickup-pause")
		saved = map[bool]string{true: "paused", false: "resumed"}[action == "pickup-pause"]
	case "pickup-hours":
		hours, prep, cutoff, valid := parsePickupHours(r.PostForm)
		if !valid {
			err = repository.ErrPickupSchedule
		} else {
			err = repository.SavePickupSchedule(r.Context(), beginner, ws, hours, prep, cutoff)
		}
		saved, problem = "pickup", "hours"
	case "pickup-slots":
		minutes, capacity, valid := parsePickupSlots(r.PostForm)
		if !valid {
			err = repository.ErrPickupSchedule
		} else {
			err = repository.SavePickupSlots(r.Context(), beginner, ws, minutes, capacity)
		}
		saved, problem = "slots", "slots"
	case "pickup-rules":
		rules, valid := parsePickupRules(r.PostForm)
		if !valid {
			err = domain.ErrPickupRules
		} else {
			err = repository.SavePickupRules(r.Context(), beginner, ws, actor, rules)
		}
		saved, problem = "rules", "rules"
	case "pickup-closure-add", "pickup-closure-remove":
		err = repository.SetPickupClosure(r.Context(), beginner, ws, r.PostForm.Get("day"), r.PostForm.Get("note"), action == "pickup-closure-remove")
		saved, problem = "closure", "closure"
	default:
		http.NotFound(w, r)
		return
	}
	switch {
	case errors.Is(err, repository.ErrPickupSchedule), errors.Is(err, domain.ErrPickupRules):
		http.Redirect(w, r, "/online-store?pickup-error="+problem+"#pickup", http.StatusSeeOther)
	case errors.Is(err, pgx.ErrNoRows):
		http.Redirect(w, r, "/online-store#store-details", http.StatusSeeOther)
	case err != nil:
		log.Printf("pickup settings failed workspace=%d action=%s: %v", ws, action, err)
		http.Error(w, "Store settings are temporarily unavailable. Please try again.", http.StatusServiceUnavailable)
	default:
		log.Printf("pickup settings workspace=%d action=%s by user=%d", ws, action, actor.ID)
		http.Redirect(w, r, "/online-store?saved="+saved+"#pickup", http.StatusSeeOther)
	}
}

// pickupRulesSummary says what the rules do, for the owner.
func pickupRulesSummary(p domain.PickupRules) string {
	if !pickupexpiry.Enabled(os.Getenv) {
		return "Orders are not cancelled automatically right now. Each one stays on your list, and its items stay out of stock, until you complete or cancel it."
	}
	s := "A new order you don't accept within " + p.Hours() + " is cancelled, its items go back into stock and the customer is emailed."
	if p.HoldBooked {
		s += " An order booked for a later time waits until that time has ended."
	}
	if p.CollectDays == 0 {
		s += " A ready order is kept until you cancel it, so its items stay out of stock."
	} else {
		s += " A ready order that isn't collected within " + p.Days() + " is cancelled the same way, at least a day after we email the customer a reminder. If that email can't be sent, the order stays on your list."
	}
	return s + " An order with an invoice is never cancelled automatically."
}

// parsePickupRules reads the order rules form. A blank number is refused,
// so a rule is never switched off by accident.
func parsePickupRules(form map[string][]string) (domain.PickupRules, bool) {
	get := func(k string) string {
		if v := form[k]; len(v) > 0 {
			return strings.TrimSpace(v[0])
		}
		return ""
	}
	hours, err1 := strconv.Atoi(get("accept-hours"))
	days, err2 := strconv.Atoi(get("collect-days"))
	if err1 != nil || err2 != nil {
		return domain.PickupRules{}, false
	}
	p, err := domain.PickupRules{AcceptHours: hours, HoldBooked: get("hold-booked") == "on", CollectDays: days, Note: get("policy-note")}.Clean()
	return p, err == nil
}

// parsePickupSlots reads the pickup times form. A blank length turns
// scheduled pickup off; otherwise the length is 5 to 240 minutes and the
// capacity 1 to 100 orders.
func parsePickupSlots(form map[string][]string) (minutes, capacity int, ok bool) {
	get := func(k string) string {
		if v := form[k]; len(v) > 0 {
			return strings.TrimSpace(v[0])
		}
		return ""
	}
	if get("slot-minutes") == "" {
		return 0, 0, true
	}
	minutes, err1 := strconv.Atoi(get("slot-minutes"))
	capacity, err2 := strconv.Atoi(get("slot-capacity"))
	if err1 != nil || err2 != nil || minutes < 5 || minutes > 240 || capacity < 1 || capacity > 100 {
		return 0, 0, false
	}
	return minutes, capacity, true
}
