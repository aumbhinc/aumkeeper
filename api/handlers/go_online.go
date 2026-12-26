package handlers

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"aumkeeper/internal/assistant"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/httpsec"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// The Go Online flow (#1204): after the one-question setup, the owner takes
// a product photo, checks what Aum drafted and taps Go online. AumKeeper
// then creates the store and its web address and puts the item live as a
// showcase item customers can ask about (#1202). Prices, stock, pickup and
// branding wait on the Later list; purchases stay off until those are set.
const (
	GoOnlinePhotoPath  = "/start/photo"
	GoOnlineReviewPath = "/start/review"
	GoOnlineLivePath   = "/start/live"
)

// GoOnlineHandler serves GoOnlinePhotoPath, GoOnlineReviewPath and
// GoOnlineLivePath, for owners and admins.
type GoOnlineHandler struct {
	DB       repository.CommerceDB
	Products *services.ProductService
	// Draft asks Aum for product details from the photo (nil without Aum).
	// Any failure falls back to the owner typing the name.
	Draft func(context.Context, domain.ProductImage) (map[string]string, error)
	// ShopLink is the store's public address (StorefrontLink).
	ShopLink func(context.Context, int) (string, error)
	// Ordering says whether shoppers can place orders on this server.
	Ordering bool
}

type goOnlineView struct {
	Account      render.AccountBar
	BusinessName string
	ProductID    int
	Name         string
	Description  string
	Category     string
	Price        string
	Sell         string         // repository.SellOrder, SellQuote or SellShow
	PickupReady  bool           // the store has a public pickup address, so orders can open
	FormKey      string         // one-time key of the photo form
	Version      string         // repository.GoOnlineReviewVersion the form shows
	StoreClosed  bool           // the store is switched off and Go online opens it
	Drafted      bool           // Aum filled in the details
	Look         domain.AgeLook // the item may need an age limit, so the form asks (#1594)
	AnyAge       bool           // the owner said customers of any age can buy it
	PhotoVersion int64
	// Shown is the currency Aum read on a price tag that is not the
	// business's own, and PriceQuestion what the owner is asked about it
	// instead of a price being filled in (#1342).
	Shown         string
	PriceQuestion string
	Error         string
	Errors        map[string]string
	ShopURL       string
	FirstSale     *firstSaleAction // the primary action on the live page; nil once the business has a sale
	QuoteOnly     int              // see quoteOnlyCount
	Later         []laterTask
}

// firstSaleAction is the primary action after going online (#1328): record
// the first sale at the counter, or first add stock when the only products
// for sale have none, because New sale refuses an out-of-stock item.
type firstSaleAction struct {
	Href, Label, Hint string
}

// laterTask is one item of the Later list shown after going online.
type laterTask struct {
	Title, Why, Href, Action string
}

func (h *GoOnlineHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	acct, ok := AccountFrom(r.Context())
	if !ok || !acct.CanManageTeam() || acct.Workspace == nil || h.DB == nil || h.Products == nil {
		http.Error(w, "Owner access required", http.StatusForbidden)
		return
	}
	if r.Method == http.MethodPost && !httpsec.IsSameOrigin(r) {
		http.Error(w, "This request came from another site and was blocked.", http.StatusForbidden)
		return
	}
	view := goOnlineView{Account: accountBar(acct), BusinessName: acct.Workspace.Name}
	switch {
	case r.URL.Path == GoOnlinePhotoPath && r.Method == http.MethodGet:
		h.render(w, http.StatusOK, "go_online_photo.html", view)
	case r.URL.Path == GoOnlinePhotoPath && r.Method == http.MethodPost:
		h.takePhoto(w, r, acct, view)
	case r.URL.Path == GoOnlineReviewPath && r.Method == http.MethodGet:
		h.showReview(w, r, view)
	case r.URL.Path == GoOnlineReviewPath && r.Method == http.MethodPost:
		h.goOnline(w, r, acct, view)
	case r.URL.Path == GoOnlineLivePath && r.Method == http.MethodGet:
		h.showLive(w, r, view)
	default:
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	}
}

func (h *GoOnlineHandler) render(w http.ResponseWriter, status int, page string, view goOnlineView) {
	if page == "go_online_photo.html" {
		view.FormKey = newFormToken()
	}
	// Read from the version the form sends back, so the warning and what
	// PublishReviewedItem checks can't disagree.
	view.StoreClosed = repository.ReviewedStoreClosed(view.Version)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := commercePages.ExecuteTemplate(w, page, view); err != nil {
		log.Printf("❌ go online template %s: %v", page, err)
	}
}

// takePhoto saves the photo as a draft product with what Aum read from it,
// then shows the review step. The product is a draft, so it is not for
// sale or online until the owner taps Go online.
func (h *GoOnlineHandler) takePhoto(w http.ResponseWriter, r *http.Request, acct domain.Account, view goOnlineView) {
	data, reason := readUploadedImage(w, r)
	if reason != "" {
		view.Error = "Take a photo of one product, or choose one from your phone."
		if reason == "image-large" {
			view.Error = tooLargeImageMsg
		}
		h.render(w, http.StatusUnprocessableEntity, "go_online_photo.html", view)
		return
	}
	img, err := services.CheckProductImage(data)
	if err != nil {
		view.Error = err.Error()
		h.render(w, http.StatusUnprocessableEntity, "go_online_photo.html", view)
		return
	}

	// The same photo from the same form is one product (#1309): a double tap
	// or a resend lands on the first draft, without asking Aum again.
	sku := photoSKU(r.PostFormValue("key"), data)
	if sku != "" {
		owner, found, err := h.Products.LookupCode(r.Context(), acct.Workspace.ID, sku)
		if err != nil {
			log.Printf("go online: look up photo workspace=%d: %v", acct.Workspace.ID, err)
		} else if found {
			h.photoTaken(w, r, acct, owner.ProductID, data, nil)
			return
		}
	}

	fields := map[string]string{}
	if h.Draft != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		drafted, err := h.Draft(ctx, img)
		cancel()
		if err != nil {
			// Aum unavailable, out of plan or slow: the owner types the name.
			log.Printf("go online: photo draft unavailable workspace=%d: %v", acct.Workspace.ID, err)
		} else if drafted != nil {
			fields = drafted
		}
	}
	name := strings.TrimSpace(fields["name"])
	if name == "" {
		name = "New product"
	}
	unit := strings.TrimSpace(fields["unit"])
	if unit == "" {
		unit = "each"
	}
	p := domain.Product{
		WorkspaceID: acct.Workspace.ID, SKU: sku, Name: name, Brand: fields["brand"],
		Description: fields["description"], Category: fields["category"],
		Unit: unit, Status: domain.ProductStatusDraft,
	}
	created, err := h.Products.CreateProductAs(r.Context(), p, acct.User)
	if err != nil {
		// A second submit running at the same time saved this photo first:
		// the workspace's unique SKU refused this one.
		var taken *services.CodeTakenError
		if sku != "" && errors.As(err, &taken) {
			if owner, found, lookupErr := h.Products.LookupCode(r.Context(), acct.Workspace.ID, sku); lookupErr == nil && found {
				h.photoTaken(w, r, acct, owner.ProductID, data, fields)
				return
			}
		}
		log.Printf("❌ go online: create draft product workspace=%d: %v", acct.Workspace.ID, err)
		view.Error = "We couldn't save that photo just now. Please try again."
		h.render(w, http.StatusServiceUnavailable, "go_online_photo.html", view)
		return
	}
	h.photoTaken(w, r, acct, created.ID, data, fields)
}

// photoSKU is the SKU of the product made from this photo on this form, in
// the shape of a generated one; the catalog's unique SKU per workspace then
// makes the photo step idempotent. Another photo, or a freshly opened form,
// is another product. "" (no key) lets the catalog generate one.
func photoSKU(key string, photo []byte) string {
	if key == "" || len(key) > 64 {
		return ""
	}
	h := sha256.New()
	h.Write([]byte(key))
	h.Write([]byte{0})
	h.Write(photo)
	return "SKU-" + strconv.FormatUint(binary.BigEndian.Uint64(h.Sum(nil)), 10)
}

// photoTaken gives the draft its photo and shows the review step. fields is
// what Aum read on this request (nil if it was not asked). A repeated submit
// ends here too, and saves the photo if the first one has not.
func (h *GoOnlineHandler) photoTaken(w http.ResponseWriter, r *http.Request, acct domain.Account, id int, data []byte, fields map[string]string) {
	// The product exists: finish even if a second tap has cancelled this
	// request.
	ctx := context.WithoutCancel(r.Context())
	ws := acct.Workspace.ID
	p, err := h.Products.GetProduct(ctx, ws, id)
	if err != nil {
		log.Printf("❌ go online: read draft workspace=%d product=%d: %v", ws, id, err)
	}
	if err != nil || p.ImageUpdatedAt == nil {
		if _, err := h.Products.SetProductImage(ctx, ws, id, data); err != nil {
			log.Printf("❌ go online: save photo workspace=%d product=%d: %v", ws, id, err)
		}
	}
	if err := repository.RecordOnboardingStep(ctx, h.DB, ws, acct.User.ID, repository.OnboardingPhotoTaken); err != nil {
		log.Printf("go online: funnel photo step workspace=%d: %v", ws, err)
	}
	drafted := strings.TrimSpace(fields["name"]) != "" || (fields == nil && p.Name != "" && p.Name != "New product")
	log.Printf("growth_event=onboarding_photo workspace_id=%d drafted=%t", ws, drafted)
	next := GoOnlineReviewPath + "?id=" + strconv.Itoa(id)
	if drafted {
		next += "&aum=1"
	}
	if price := fields["price"]; price != "" {
		// Only a price clearly marked in the photo (see photoPrompt).
		next += "&price=" + price
	} else if shown := fields["shown"]; shown != "" {
		next += "&shown=" + url.QueryEscape(shown)
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// draftProduct loads the product the review step is about. Only a draft
// in this workspace qualifies: an item already online goes to the
// product's own page instead.
func (h *GoOnlineHandler) draftProduct(r *http.Request, raw string) (domain.Product, bool) {
	id, err := strconv.Atoi(raw)
	if err != nil || id <= 0 {
		return domain.Product{}, false
	}
	p, err := h.Products.GetProduct(r.Context(), workspaceID(r), id)
	if err != nil {
		return domain.Product{}, false
	}
	return p, true
}

func photoVersion(p domain.Product) int64 {
	if p.ImageUpdatedAt == nil {
		return 0
	}
	return p.ImageUpdatedAt.Unix()
}

func (h *GoOnlineHandler) showReview(w http.ResponseWriter, r *http.Request, view goOnlineView) {
	raw := r.URL.Query().Get("id")
	// Read the version before the product: a change in between is then
	// caught when the form is sent.
	version, err := h.reviewVersion(r, raw)
	if err != nil {
		log.Printf("go online: review version workspace=%d: %v", workspaceID(r), err)
	}
	p, ok := h.draftProduct(r, raw)
	if !ok {
		http.Redirect(w, r, GoOnlinePhotoPath, http.StatusSeeOther)
		return
	}
	if p.Status != domain.ProductStatusDraft {
		h.alreadyDone(w, r)
		return
	}
	view.ProductID, view.Name, view.Description, view.Category = p.ID, p.Name, p.Description, p.Category
	view.PhotoVersion, view.Version = photoVersion(p), version
	view.Drafted = r.URL.Query().Get("aum") == "1"
	view.Look = domain.LooksAgeRestricted(p.Name, p.Category, p.Brand)
	// A draft opened again later may have a price: show it, so that going
	// online doesn't clear it (#1329).
	if p.Price > 0 {
		view.Price = strconv.FormatFloat(p.Price, 'f', 2, 64)
	}
	if price := r.URL.Query().Get("price"); price != "" {
		typed, err := typedMoney(r, price)
		if _, ok := parseMoney(typed); ok && err == nil {
			view.Price = price
		}
	}
	view.PickupReady = h.pickupReady(r)
	// An address, a price and stock: start from ordering. Otherwise from
	// asking, so an item never goes live as sold out or with no way to buy.
	view.Sell = repository.SellQuote
	if view.PickupReady && view.Price != "" && p.SellableStock() > 0 {
		view.Sell = repository.SellOrder
	}
	acct, _ := AccountFrom(r.Context()) // ServeHTTP let only a business in
	view.askPrice(r.URL.Query().Get("shown"), businessOf(acct))
	h.render(w, http.StatusOK, "go_online_review.html", view)
}

// askPrice asks what the price is when the tag showed another currency. The
// page address and the form carry only that currency's code; the words are
// always our own.
func (v *goOnlineView) askPrice(shown string, b assistant.Business) {
	if (shown == currency.Other || currency.Known(shown)) && shown != currency.For(b.Currency).Code {
		v.Shown, v.PriceQuestion = shown, b.PriceTagQuestion(shown)
	}
}

// pickupReady reports whether this business's store can take pickup orders.
func (h *GoOnlineHandler) pickupReady(r *http.Request) bool {
	store, err := repository.OwnerStorefront(r.Context(), h.DB, workspaceID(r))
	return err == nil && store.PickupLocationReady()
}

// reviewVersion is "" with no error for an id that names no product here.
func (h *GoOnlineHandler) reviewVersion(r *http.Request, raw string) (string, error) {
	id, err := strconv.Atoi(raw)
	if err != nil || id <= 0 {
		return "", nil
	}
	v, err := repository.GoOnlineReviewVersion(r.Context(), h.DB, workspaceID(r), id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// alreadyDone answers a review page or form for an item that is no longer a
// draft, without writing anything: a double tap lands on the live page, and
// a store the owner has since closed stays closed.
func (h *GoOnlineHandler) alreadyDone(w http.ResponseWriter, r *http.Request) {
	store, err := repository.OwnerStorefront(r.Context(), h.DB, workspaceID(r))
	if err == nil && store.Enabled {
		http.Redirect(w, r, GoOnlineLivePath, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/online-store", http.StatusSeeOther)
}

// outdated shows the current details again, so that only a new tap on what
// the owner now sees can publish.
func (h *GoOnlineHandler) outdated(w http.ResponseWriter, r *http.Request, view goOnlineView) {
	raw := strconv.Itoa(view.ProductID)
	version, err := h.reviewVersion(r, raw)
	if err != nil {
		log.Printf("go online: review version workspace=%d: %v", workspaceID(r), err)
	}
	p, ok := h.draftProduct(r, raw)
	if !ok {
		http.Redirect(w, r, GoOnlinePhotoPath, http.StatusSeeOther)
		return
	}
	if p.Status != domain.ProductStatusDraft {
		h.alreadyDone(w, r)
		return
	}
	view.Name, view.Description, view.Category, view.Price = p.Name, p.Description, p.Category, ""
	if p.Price > 0 {
		view.Shown, view.PriceQuestion = "", ""
		view.Price = strconv.FormatFloat(p.Price, 'f', 2, 64)
	}
	view.PhotoVersion, view.Version, view.Errors = photoVersion(p), version, nil
	view.Look = domain.LooksAgeRestricted(p.Name, p.Category, p.Brand)
	view.Error = "Your product or store changed after this page was opened, so nothing was saved. Check the details and tap Go online again."
	h.render(w, http.StatusConflict, "go_online_review.html", view)
}

// goOnline saves the reviewed details, makes the product active and
// published as a showcase item, creates the store if there is none and
// puts it live, all or nothing (repository.PublishReviewedItem).
func (h *GoOnlineHandler) goOnline(w http.ResponseWriter, r *http.Request, acct domain.Account, view goOnlineView) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}
	p, ok := h.draftProduct(r, r.PostForm.Get("id"))
	if !ok {
		http.Redirect(w, r, GoOnlinePhotoPath, http.StatusSeeOther)
		return
	}
	if p.Status != domain.ProductStatusDraft {
		h.alreadyDone(w, r)
		return
	}
	view.ProductID, view.PhotoVersion = p.ID, photoVersion(p)
	view.Version = r.PostForm.Get("version")
	view.Name = strings.Join(strings.Fields(r.PostForm.Get("name")), " ")
	view.Description = strings.TrimSpace(r.PostForm.Get("description"))
	view.Category = strings.Join(strings.Fields(r.PostForm.Get("category")), " ")
	view.Price = strings.TrimSpace(r.PostForm.Get("price"))
	view.PickupReady = h.pickupReady(r)
	if view.Price == "" {
		view.askPrice(r.PostForm.Get("shown"), businessOf(acct))
	}
	view.Errors = map[string]string{}
	view.Look = domain.LooksAgeRestricted(view.Name, view.Category, p.Brand)
	view.AnyAge = r.PostForm.Get("anyAge") == "1"
	if view.Look != "" && !view.AnyAge {
		view.Errors["age"] = "Can customers of any age buy this? If so, tick the box and tap Go online again."
	}
	// A page opened before the choice existed sends none: quotes, as then.
	view.Sell = r.PostForm.Get("sell")
	if view.Sell == "" {
		view.Sell = repository.SellQuote
	}
	if view.Sell != repository.SellOrder && view.Sell != repository.SellQuote && view.Sell != repository.SellShow {
		view.Sell = repository.SellQuote
		view.Errors["sell"] = "Choose how customers buy this."
	}
	if view.Name == "" || view.Name == "New product" {
		view.Errors["name"] = "Give the product a name customers will recognize."
	}
	if utf8.RuneCountInString(view.Description) > 2000 {
		view.Errors["description"] = "Keep the description under 2,000 characters."
	}
	typed, typedErr := typedMoney(r, view.Price)
	dollars, priceOK := parseMoney(typed)
	if typedErr != nil {
		view.Errors["price"] = typedErr.Error()
	} else if !priceOK || dollars < 0 || dollars > 99999999 {
		view.Errors["price"] = "Enter a price such as 12.99, or leave it blank for \"Price on request\"."
	}
	if priceOK && dollars == 0 && view.Sell != repository.SellQuote && view.Errors["price"] == "" {
		view.Errors["price"] = "Enter a price, or choose \"Ask for a quote\" to show \"Price on request\"."
	}
	if len(view.Errors) > 0 {
		h.render(w, http.StatusUnprocessableEntity, "go_online_review.html", view)
		return
	}

	ws := acct.Workspace.ID
	edit := services.ProductEdit{
		SKU: p.SKU, Name: view.Name, Brand: p.Brand, Description: view.Description,
		Category: view.Category, Unit: p.Unit, Status: domain.ProductStatusActive,
		Barcodes: p.Barcodes, Price: dollars, Cost: p.Cost, WholesalePrice: p.WholesalePrice,
		ReorderLevel: p.ReorderLevel, MadeToOrder: p.MadeToOrder,
	}
	edited, changes, err := services.PrepareEdit(p, edit)
	if err != nil {
		var invalid services.ProductErrors
		if errors.As(err, &invalid) {
			for k, v := range invalid {
				view.Errors[k] = v
			}
			h.render(w, http.StatusUnprocessableEntity, "go_online_review.html", view)
			return
		}
		log.Printf("❌ go online: prepare product workspace=%d product=%d: %v", ws, p.ID, err)
		view.Error = "We couldn't save the product just now. Please try again."
		h.render(w, http.StatusServiceUnavailable, "go_online_review.html", view)
		return
	}
	beginner, ok := h.DB.(interface {
		Begin(context.Context) (pgx.Tx, error)
	})
	if !ok {
		http.Error(w, "Going online is temporarily unavailable. Please try again.", http.StatusServiceUnavailable)
		return
	}
	err = repository.PublishReviewedItem(r.Context(), beginner, ws, repository.ReviewedItem{
		Product: edited, ReadAt: p.UpdatedAt, Version: view.Version, Changes: changes, Mode: view.Sell,
	}, acct.User)
	var pgErr *pgconn.PgError
	switch {
	case errors.Is(err, repository.ErrNotDraftAnymore):
		h.alreadyDone(w, r)
		return
	case errors.Is(err, repository.ErrReviewOutdated):
		h.outdated(w, r, view)
		return
	case errors.Is(err, repository.ErrAgeRestrictedOnline),
		errors.As(err, &pgErr) && pgErr.ConstraintName == "products_age_restricted_offline":
		view.Look = "" // the item has its limit, so the form need not ask (#1594)
		// Tapping again can never work, so say why and what does.
		view.Error = "This product has an age limit, so it can be sold in your store only, not online. To sell it at the counter, open it under Products and make it active."
		h.render(w, http.StatusUnprocessableEntity, "go_online_review.html", view)
		return
	case errors.As(err, &pgErr) && pgErr.Code == "23514":
		log.Printf("go online refused workspace=%d constraint=%s", ws, pgErr.ConstraintName)
		view.Error = "This business can't go online yet. Contact support."
		h.render(w, http.StatusConflict, "go_online_review.html", view)
		return
	case err != nil:
		log.Printf("❌ go online: publish workspace=%d product=%d: %v", ws, p.ID, err)
		view.Error = "We couldn't put your store online just now. Please tap Go online again."
		h.render(w, http.StatusServiceUnavailable, "go_online_review.html", view)
		return
	}
	// The store is live now: record the step even if a second tap has
	// already cancelled this request.
	if err := repository.RecordWentOnline(context.WithoutCancel(r.Context()), h.DB, ws, acct.User.ID); err != nil {
		log.Printf("go online: funnel online step workspace=%d: %v", ws, err)
	}
	log.Printf("growth_event=went_online workspace_id=%d", ws)
	http.Redirect(w, r, GoOnlineLivePath, http.StatusSeeOther)
}

func (h *GoOnlineHandler) showLive(w http.ResponseWriter, r *http.Request, view goOnlineView) {
	ws := workspaceID(r)
	store, err := repository.OwnerStorefront(r.Context(), h.DB, ws)
	if err != nil || !store.Enabled {
		http.Redirect(w, r, GoOnlinePhotoPath, http.StatusSeeOther)
		return
	}
	if h.ShopLink != nil {
		if link, err := h.ShopLink(r.Context(), ws); err == nil {
			view.ShopURL = link
		}
	}
	view.FirstSale = h.firstSale(r.Context(), ws)
	view.QuoteOnly = quoteOnlyCount(r.Context(), h.DB, store, h.Ordering)
	view.Later = h.laterTasks(r.Context(), ws, store)
	h.render(w, http.StatusOK, "go_online_live.html", view)
}

// quoteOnlyCount is how many priced items online only take quote requests
// although the store takes pickup orders, by the same rule that makes the
// shop say "Order ahead for pickup" (#1664). It is 0 while the store can't
// take orders. The count is a reminder; the page works without it.
func quoteOnlyCount(ctx context.Context, db repository.CommerceDB, store repository.Storefront, ordering bool) int {
	if !ordering || !store.Enabled || !store.PickupLocationReady() {
		return 0
	}
	n, err := repository.CountPricedQuoteItems(ctx, db, store.WorkspaceID)
	if err != nil {
		log.Printf("❌ count priced quote items workspace=%d: %v", store.WorkspaceID, err)
		return 0
	}
	return n
}

// firstSale picks where "Record your first sale" leads. It is nil once the
// business has a sale. An active product with a price and stock, or a
// made-to-order one with a price that isn't sold out (#1158), goes
// straight to New sale. If none has a price, that comes first, or the sale
// is recorded at $0.00 (#1608); then stock, as in the first-sale tour.
func (h *GoOnlineHandler) firstSale(ctx context.Context, ws int) *firstSaleAction {
	var sold bool
	var priceID, stockID int
	var priceName, stockName string
	if err := h.DB.QueryRow(ctx, `
		SELECT
			EXISTS (SELECT 1 FROM orders WHERE workspace_id = $1 AND status <> 'cancelled'),
			COALESCE(u.id, 0), COALESCE(u.name, ''),
			COALESCE(p.id, 0), COALESCE(p.name, '')
		FROM (SELECT 1) one
		LEFT JOIN LATERAL (
			SELECT id, name FROM products
			WHERE workspace_id = $1 AND status = 'active'
			  AND NOT EXISTS (SELECT 1 FROM products q
			    WHERE q.workspace_id = $1 AND q.status = 'active' AND q.price > 0)
			ORDER BY id LIMIT 1
		) u ON true
		LEFT JOIN LATERAL (
			SELECT id, name FROM products
			WHERE workspace_id = $1 AND status = 'active' AND price > 0 AND track_stock
			  AND NOT EXISTS (SELECT 1 FROM products q
			    WHERE q.workspace_id = $1 AND q.status = 'active' AND q.price > 0
			      AND CASE WHEN q.track_stock THEN q.stock_quantity > 0 ELSE NOT q.sold_out END)
			ORDER BY id LIMIT 1
		) p ON true
	`, ws).Scan(&sold, &priceID, &priceName, &stockID, &stockName); err != nil {
		log.Printf("go online: first sale action workspace=%d: %v", ws, err)
		return newFirstSaleAction(false, 0, "")
	}
	if !sold && priceID > 0 {
		return priceFirstAction(priceID, priceName)
	}
	return newFirstSaleAction(sold, stockID, stockName)
}

// priceFirstAction asks for the price before anything is sold.
func priceFirstAction(id int, name string) *firstSaleAction {
	return &firstSaleAction{
		Href:  "/products/" + strconv.Itoa(id) + "#price",
		Label: "Set a price for " + name,
		Hint:  name + " has no price, so a sale would be recorded at zero. Enter what you charge in your shop. Then add your stock and record your first sale.",
	}
}

func newFirstSaleAction(sold bool, stockID int, stockName string) *firstSaleAction {
	switch {
	case sold:
		return nil
	case stockID > 0:
		return &firstSaleAction{
			Href:  "/products/" + strconv.Itoa(stockID) + "#stock",
			Label: "Add stock for " + stockName,
			Hint:  stockName + " shows as out of stock at the counter until you enter how many you have. Then record your first sale.",
		}
	default:
		return &firstSaleAction{
			Href:  "/addorder",
			Label: firstSaleLabel,
			Hint:  "Selling to someone in person? Pick the product and take the payment. Sales tax is asked on your first sale; AumKeeper never guesses it.",
		}
	}
}

// laterTasks is the personalized Later list: only what is still missing,
// most useful first. Each item opens the page that already does the job.
func (h *GoOnlineHandler) laterTasks(ctx context.Context, ws int, store repository.Storefront) []laterTask {
	var unpriced, products int
	if err := h.DB.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE COALESCE(online_price, 0) = 0), count(*)
		FROM products WHERE workspace_id = $1 AND online_published AND status = 'active'
	`, ws).Scan(&unpriced, &products); err != nil {
		log.Printf("go online: later list counts workspace=%d: %v", ws, err)
	}
	var tasks []laterTask
	if unpriced > 0 {
		tasks = append(tasks, laterTask{"Add prices", "Items without a price show \"Price on request\".", "/online-store/products", "Add prices"})
	}
	if store.PickupAddress == "" {
		tasks = append(tasks, laterTask{"Take orders for pickup", "Add your address and opening hours, then set each item to Order online.", "/online-store#store-details", "Add address and hours"})
	}
	if products < 5 {
		tasks = append(tasks, laterTask{"Add more products", "Snap a photo of each one. Aum fills in the details.", GoOnlinePhotoPath, "Add a product"})
	}
	tasks = append(tasks,
		laterTask{"Count your stock", "So the store only sells what you have.", "/products", "Open products"},
	)
	if !store.HasLogo {
		tasks = append(tasks, laterTask{"Add your logo and colors", "Optional. Your store already works without them.", "/online-store/design", "Open Store design"})
	}
	tasks = append(tasks, laterTask{"Invite your team", "Optional. Give staff their own sign-in.", "/team", "Open Team"})
	return tasks
}
