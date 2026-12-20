package handlers

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/httpsec"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// The Go Online flow (#1204): after the one-question setup, the owner takes
// a product photo, checks what Aum drafted and taps Go Online. AumKeeper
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
}

type goOnlineView struct {
	Account      render.AccountBar
	BusinessName string
	ProductID    int
	Name         string
	Description  string
	Category     string
	Price        string
	Drafted      bool // Aum filled in the details
	PhotoVersion int64
	Error        string
	Errors       map[string]string
	ShopURL      string
	Later        []laterTask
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
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := commercePages.ExecuteTemplate(w, page, view); err != nil {
		log.Printf("❌ go online template %s: %v", page, err)
	}
}

// takePhoto saves the photo as a draft product with what Aum read from it,
// then shows the review step. The product is a draft, so it is not for
// sale or online until the owner taps Go Online.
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
	drafted := name != ""
	if name == "" {
		name = "New product"
	}
	unit := strings.TrimSpace(fields["unit"])
	if unit == "" {
		unit = "each"
	}
	p := domain.Product{
		WorkspaceID: acct.Workspace.ID, Name: name, Brand: fields["brand"],
		Description: fields["description"], Category: fields["category"],
		Unit: unit, Status: domain.ProductStatusDraft,
	}
	created, err := h.Products.CreateProductAs(r.Context(), p, acct.User)
	if err != nil {
		log.Printf("❌ go online: create draft product workspace=%d: %v", acct.Workspace.ID, err)
		view.Error = "We couldn't save that photo just now. Please try again."
		h.render(w, http.StatusServiceUnavailable, "go_online_photo.html", view)
		return
	}
	if _, err := h.Products.SetProductImage(r.Context(), created.WorkspaceID, created.ID, data); err != nil {
		log.Printf("❌ go online: save photo workspace=%d product=%d: %v", created.WorkspaceID, created.ID, err)
	}
	if err := repository.RecordOnboardingStep(r.Context(), h.DB, acct.Workspace.ID, acct.User.ID, repository.OnboardingPhotoTaken); err != nil {
		log.Printf("go online: funnel photo step workspace=%d: %v", acct.Workspace.ID, err)
	}
	log.Printf("growth_event=onboarding_photo workspace_id=%d drafted=%t", acct.Workspace.ID, drafted)
	next := GoOnlineReviewPath + "?id=" + strconv.Itoa(created.ID)
	if drafted {
		next += "&aum=1"
	}
	if price := fields["price"]; price != "" {
		// Only a price clearly marked in the photo (see photoPrompt).
		next += "&price=" + price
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
	p, ok := h.draftProduct(r, r.URL.Query().Get("id"))
	if !ok {
		http.Redirect(w, r, GoOnlinePhotoPath, http.StatusSeeOther)
		return
	}
	if p.Status != domain.ProductStatusDraft {
		http.Redirect(w, r, GoOnlineLivePath, http.StatusSeeOther)
		return
	}
	view.ProductID, view.Name, view.Description, view.Category = p.ID, p.Name, p.Description, p.Category
	view.PhotoVersion = photoVersion(p)
	view.Drafted = r.URL.Query().Get("aum") == "1"
	if price := r.URL.Query().Get("price"); price != "" {
		if _, ok := parseMoney(price); ok {
			view.Price = price
		}
	}
	h.render(w, http.StatusOK, "go_online_review.html", view)
}

// goOnline saves the reviewed details, makes the product active and
// published as a showcase item, creates the store if there is none and
// puts it live.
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
	view.ProductID, view.PhotoVersion = p.ID, photoVersion(p)
	view.Name = strings.Join(strings.Fields(r.PostForm.Get("name")), " ")
	view.Description = strings.TrimSpace(r.PostForm.Get("description"))
	view.Category = strings.Join(strings.Fields(r.PostForm.Get("category")), " ")
	view.Price = strings.TrimSpace(r.PostForm.Get("price"))
	view.Errors = map[string]string{}
	if view.Name == "" || view.Name == "New product" {
		view.Errors["name"] = "Give the product a name customers will recognize."
	}
	if utf8.RuneCountInString(view.Description) > 2000 {
		view.Errors["description"] = "Keep the description under 2,000 characters."
	}
	dollars, priceOK := parseMoney(view.Price)
	if !priceOK || dollars < 0 || dollars > 99999999 {
		view.Errors["price"] = "Enter a price such as 12.99, or leave it blank for \"Price on request\"."
	}
	if len(view.Errors) > 0 {
		h.render(w, http.StatusUnprocessableEntity, "go_online_review.html", view)
		return
	}

	if p.Status == domain.ProductStatusDraft {
		edit := services.ProductEdit{
			SKU: p.SKU, Name: view.Name, Brand: p.Brand, Description: view.Description,
			Category: view.Category, Unit: p.Unit, Status: domain.ProductStatusActive,
			Barcodes: p.Barcodes, Price: dollars, Cost: p.Cost, WholesalePrice: p.WholesalePrice,
			ReorderLevel: p.ReorderLevel,
		}
		if _, err := h.Products.UpdateProduct(r.Context(), p.WorkspaceID, p.ID, edit, p.UpdatedAt, acct.User, true); err != nil {
			var invalid services.ProductErrors
			if errors.As(err, &invalid) {
				for k, v := range invalid {
					view.Errors[k] = v
				}
				h.render(w, http.StatusUnprocessableEntity, "go_online_review.html", view)
				return
			}
			log.Printf("❌ go online: update product workspace=%d product=%d: %v", p.WorkspaceID, p.ID, err)
			view.Error = "We couldn't save the product just now. Please try again."
			h.render(w, http.StatusServiceUnavailable, "go_online_review.html", view)
			return
		}
	}

	ws := acct.Workspace.ID
	// A showcase item: customers see it and can ask about it (#1202).
	// Buying waits until the owner adds pickup and stock from the Later list.
	pub := repository.OnlinePublishing{Published: true, PriceCents: domain.Cents(dollars), Inquiry: true}
	if err := repository.SaveOnlinePublishing(r.Context(), h.DB, ws, p.ID, pub); err != nil {
		log.Printf("❌ go online: publish product workspace=%d product=%d: %v", ws, p.ID, err)
		view.Error = "Your product is saved, but we couldn't put it online. Please tap Go Online again."
		h.render(w, http.StatusServiceUnavailable, "go_online_review.html", view)
		return
	}
	if err := h.ensureLiveStore(r.Context(), acct); err != nil {
		log.Printf("❌ go online: store live workspace=%d: %v", ws, err)
		view.Error = "Your product is saved, but we couldn't open your store. Please tap Go Online again."
		h.render(w, http.StatusServiceUnavailable, "go_online_review.html", view)
		return
	}
	if err := repository.RecordOnboardingStep(r.Context(), h.DB, ws, acct.User.ID, repository.OnboardingWentOnline); err != nil {
		log.Printf("go online: funnel online step workspace=%d: %v", ws, err)
	}
	log.Printf("growth_event=went_online workspace_id=%d", ws)
	http.Redirect(w, r, GoOnlineLivePath, http.StatusSeeOther)
}

// ensureLiveStore creates the store with an address made from the
// business name (adding -2, -3 … when taken) and puts it live. A store
// that already exists keeps its details; only its visibility changes.
func (h *GoOnlineHandler) ensureLiveStore(ctx context.Context, acct domain.Account) error {
	ws := acct.Workspace.ID
	if _, err := repository.OwnerStorefront(ctx, h.DB, ws); errors.Is(err, pgx.ErrNoRows) {
		name := strings.TrimSpace(acct.Workspace.Name)
		store := repository.Storefront{WorkspaceID: ws, DisplayName: name, Slug: storeSlugFor(name)}
		if err := saveSetupStore(ctx, h.DB, store); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	return repository.SetStorefrontLive(ctx, h.DB, ws, true)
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
	view.Later = h.laterTasks(r.Context(), ws, store)
	h.render(w, http.StatusOK, "go_online_live.html", view)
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
		tasks = append(tasks, laterTask{"Take orders for pickup", "Add your address and opening hours, then turn on pickup for each item.", "/online-store#store-details", "Add address and hours"})
	}
	if products < 5 {
		tasks = append(tasks, laterTask{"Add more products", "Snap a photo of each one. Aum fills in the details.", GoOnlinePhotoPath, "Add a product"})
	}
	tasks = append(tasks,
		laterTask{"Count your stock", "So the store only sells what you have.", "/products", "Open products"},
		laterTask{"Set your sales tax", "Asked on your first counter sale. AumKeeper never guesses it.", "/addorder", "Open New sale"},
	)
	if !store.HasLogo {
		tasks = append(tasks, laterTask{"Add your logo and colors", "Optional. Your store already works without them.", "/online-store/design", "Open Store design"})
	}
	tasks = append(tasks, laterTask{"Invite your team", "Optional. Give staff their own sign-in.", "/team", "Open Team"})
	return tasks
}
