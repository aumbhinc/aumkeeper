package handlers

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// The product page, /products/{id}: one place to manage a product.
//
//	GET  /products/{id}                     the page
//	POST /products/{id}                     save details and prices
//	POST /products/{id}/packs               add or change a pack size
//	POST /products/{id}/packs/{pid}/delete  remove a pack size
//	POST /products/{id}/tiers               set quantity prices
//	POST /products/{id}/stock               record a stock change
//	POST /products/{id}/online              publish to the online store
//	POST /products/{id}/age                 set or clear the age restriction (#1166)
//	GET, POST /products/{id}/ingredients    what a made-to-order dish uses (#1529)
//	GET  /products/lookup?code=             what a SKU or barcode belongs to (JSON)
//
// Owners and admins change prices, cost, status and pack sizes, and see
// cost and margin. Everyone can fix details and record stock changes.

// costNotePart matches the cost part of a delivery's stock note, as
// receiptMovementNote writes it ("$26.88 per Case"). The optional tail
// also matches a part cut off by the note's trailing "…".
var costNotePart = regexp.MustCompile(`^(` + currencySymbols() + `)[0-9][0-9,]*(\.[0-9]{0,2})?( (p(e(r( .*)?)?)?)?)?$`)

// currencySymbols matches any registered currency's symbol, so a delivery's
// cost is hidden whatever currency the business uses.
func currencySymbols() string {
	var out []string
	for _, cur := range currency.All() {
		out = append(out, regexp.QuoteMeta(cur.Symbol))
	}
	return strings.Join(out, "|")
}

// noteWithoutCost drops the cost part of a stock movement note and keeps
// the rest, so staff who may not see cost still see packs, the reference
// and the person's own note. Notes are stored as parts joined by " · ".
func noteWithoutCost(note string) string {
	parts := strings.Split(note, " · ")
	kept := parts[:0]
	for i, part := range parts {
		p := strings.TrimSpace(part)
		if i == len(parts)-1 && strings.HasSuffix(p, "…") {
			p = strings.TrimSpace(strings.TrimSuffix(p, "…"))
		}
		if costNotePart.MatchString(p) {
			continue
		}
		kept = append(kept, part)
	}
	return strings.Join(kept, " · ")
}

// isCostEvent reports whether a product event summary shows cost: the
// manual edit ("Cost $1.00 → $1.10") and a delivery's average ("Cost $1.00
// → $1.10 from a delivery of 48 (average with 12 on hand)"). When in doubt
// it says yes, so the History list hides the line from staff.
func isCostEvent(summary string) bool {
	s := strings.ToLower(strings.TrimSpace(summary))
	return strings.HasPrefix(s, "cost") || strings.Contains(s, "from a delivery of")
}

func canPrice(r *http.Request) bool {
	acct, ok := AccountFrom(r.Context())
	return !ok || acct.CanManageTeam() // local mode (no accounts): allowed
}

func actor(r *http.Request) domain.User {
	acct, _ := AccountFrom(r.Context())
	return acct.User
}

// productRoute handles /products/{id}[/…] and /products/lookup. It reports
// false for paths it doesn't know.
func (h *ProductsHandler) productRoute(w http.ResponseWriter, r *http.Request, id int, action string) bool {
	switch {
	case action == "" && r.Method == http.MethodGet:
		h.detail(w, r, id, http.StatusOK, nil, "", "")
	case action == "" && r.Method == http.MethodPost:
		h.saveDetails(w, r, id)
	case action == "packs" && r.Method == http.MethodPost:
		h.savePack(w, r, id)
	case strings.HasPrefix(action, "packs/") && strings.HasSuffix(action, "/delete") && r.Method == http.MethodPost:
		pid, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(action, "packs/"), "/delete"))
		if err != nil {
			http.NotFound(w, r)
			return true
		}
		h.deletePack(w, r, id, pid)
	case action == "tiers" && r.Method == http.MethodPost:
		h.saveTiers(w, r, id)
	case action == "online" && r.Method == http.MethodPost && h.Online != nil:
		h.saveOnline(w, r, id)
	case action == "age" && r.Method == http.MethodPost && h.Online != nil:
		h.saveAge(w, r, id)
	case action == "prep" && r.Method == http.MethodPost && h.Online != nil:
		h.savePrep(w, r, id)
	case action == "transfer" && r.Method == http.MethodPost && h.Locations != nil:
		h.transferStock(w, r, id)
	case action == "ingredients" && (r.Method == http.MethodGet || r.Method == http.MethodPost) && h.Ingredients != nil:
		h.ingredients(w, r, id)
	case action == "sold-out" && r.Method == http.MethodPost:
		h.setSoldOut(w, r, id)
	case action == "stock" && r.Method == http.MethodPost:
		h.adjustStock(w, r, id)
	default:
		return false
	}
	return true
}

// setSoldOut takes a made-to-order dish off sale for now, or puts it back.
func (h *ProductsHandler) setSoldOut(w http.ResponseWriter, r *http.Request, id int) {
	if !canPrice(r) {
		http.Error(w, "Only an owner or administrator can change what is on sale.", http.StatusForbidden)
		return
	}
	err := h.ProductService.SetSoldOut(r.Context(), workspaceID(r), id, r.PostFormValue("soldOut") == "1", actor(r))
	switch {
	case errors.Is(err, services.ErrProductNotFound):
		http.NotFound(w, r)
	case err != nil:
		log.Println("❌ SetSoldOut error:", err)
		http.Error(w, "That didn't save. Go back and try again.", http.StatusInternalServerError)
	default:
		http.Redirect(w, r, fmt.Sprintf("/products/%d?msg=sold-out", id), http.StatusSeeOther)
	}
}

// lookup answers GET /products/lookup?code=: {"found":false} or
// {"found":true,"id":3,"name":"Cola","pack":"Case of 24","units":24,"url":"/products/3"}.
// With scan=1 the code came from a scanner (see ScanCode).
func (h *ProductsHandler) lookup(w http.ResponseWriter, r *http.Request) {
	find := h.ProductService.LookupCode
	if r.URL.Query().Get("scan") == "1" {
		find = h.ProductService.ScanCode
	}
	o, found, err := find(r.Context(), workspaceID(r), r.URL.Query().Get("code"))
	if err != nil {
		log.Println("❌ LookupCode error:", err)
		http.Error(w, "Please try again.", http.StatusInternalServerError)
		return
	}
	out := map[string]any{"found": found}
	if found {
		out["id"], out["name"], out["url"] = o.ProductID, o.ProductName, fmt.Sprintf("/products/%d", o.ProductID)
		if o.PackID != 0 {
			if p, err := h.ProductService.GetProduct(r.Context(), workspaceID(r), o.ProductID); err == nil {
				for _, pk := range p.Packs {
					if pk.ID == o.PackID {
						out["pack"], out["units"] = pk.Name, pk.Units
					}
				}
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(out)
}

func moneyText(v float64) string { return strconv.FormatFloat(v, 'f', 2, 64) }

func optMoneyText(v *float64) string {
	if v == nil {
		return ""
	}
	return moneyText(*v)
}

// margin is the profit as a percent of the price, and markup the same profit
// as a percent of the cost. Neither is known without both a price and a cost.
func margin(price, cost float64) (int, bool) { return profitPercent(price, cost, price) }

func markup(price, cost float64) (int, bool) { return profitPercent(price, cost, cost) }

func profitPercent(price, cost, of float64) (int, bool) {
	if price <= 0 || cost <= 0 {
		return 0, false
	}
	return int(math.Round((price - cost) / of * 100)), true
}

func tierRows(ts []domain.PriceTier) []render.TierRow {
	var out []render.TierRow
	for _, t := range ts {
		out = append(out, render.TierRow{MinQty: t.MinQty, Price: t.Price})
	}
	return out
}

func productForm(p domain.Product) render.ProductFormData {
	return render.ProductFormData{
		Family: p.Family, Variant: p.Variant, Manufacturer: p.Manufacturer, PartNumber: p.PartNumber, Specifications: p.AttributeText(),
		SKU: p.SKU, Name: p.Name, Brand: p.Brand, Barcodes: strings.Join(p.Barcodes, "\n"),
		Description: p.Description, Category: p.Category, Unit: p.Unit,
		Price: moneyText(p.Price), WholesalePrice: optMoneyText(p.WholesalePrice), Cost: moneyText(p.Cost),
		StockQuantity: strconv.Itoa(p.StockQuantity), ReorderLevel: strconv.Itoa(p.ReorderLevel), Status: p.Status, MadeToOrder: p.MadeToOrder,
	}
}

// detail renders the product page. form, when not nil, replaces the saved
// details (to show what was typed after an error); section and msg place
// an error.
func (h *ProductsHandler) detail(w http.ResponseWriter, r *http.Request, id, status int, form *render.ProductFormData, section, msg string) {
	if h.ProductService == nil {
		http.Error(w, "Products are unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	askRelease := section == releaseSection
	if askRelease {
		section = "details"
	}
	ws := workspaceID(r)
	p, err := h.ProductService.GetProduct(r.Context(), ws, id)
	if errors.Is(err, services.ErrProductNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Println("❌ GetProduct error:", err)
		http.Error(w, "The product could not be loaded. Please try again.", http.StatusInternalServerError)
		return
	}
	act, err := h.ProductService.Activity(r.Context(), ws, p, nil)
	if err != nil {
		log.Println("❌ product Activity error:", err)
	}

	data := &render.RenderData{Title: p.Name, Description: "Product", Page: "product"}
	if status != http.StatusOK && section != "" {
		data.Errors = map[string]string{}
	}
	v := &data.ProductDetail
	v.ID, v.Name, v.Initial, v.ImageURL, v.Unit = p.ID, p.Name, initial(p.Name), productImageURL(p), p.Unit
	v.Status, v.StatusTag = productStatusLabel(p.Status), p.Status
	v.Form = productForm(p)
	if form != nil {
		v.Form = *form
	}
	v.Version = p.UpdatedAt.UTC().Format(time.RFC3339Nano)
	v.CanPrice = canPrice(r)
	if h.Locations != nil {
		v.Locations, err = repository.LocationBalances(r.Context(), h.Locations, p)
		v.LocationError = err != nil
	}
	data.ProductsCanSeeCost = v.CanPrice
	if v.CanPrice {
		chosen := p.TaxCategoryID
		if form != nil && form.TaxCategory != "" {
			chosen, _ = strconv.Atoi(form.TaxCategory)
		}
		v.Taxes, _ = taxChoices(r, h.TaxCategories, chosen)
	}
	for _, s := range domain.ProductStatuses {
		v.Statuses = append(v.Statuses, render.Choice{Key: s.Key, Label: s.Label, Selected: s.Key == v.Form.Status})
	}
	if v.CanPrice && p.MadeToOrder && h.Ingredients != nil {
		used, err := h.Ingredients.List(r.Context(), workspaceID(r), p.ID)
		if err != nil {
			log.Println("❌ dish ingredients error:", err)
		} else {
			v.CanUseIngredients, v.Ingredients = true, len(used)
		}
		if v.Ingredients > 0 {
			// From here on the page shows what a sale costs: the
			// ingredients, or nothing when one has no cost.
			cents, known := ingredientsCost(used)
			if p.Cost = 0; known {
				p.Cost = float64(cents) / 100
			}
		}
	}
	v.Price, v.Cost = p.Price, p.Cost
	v.Margin, v.HasMargin = margin(keptPrice(r, p.Price, p.Tax), p.Cost)
	if p.WholesalePrice != nil {
		v.WholesalePrice, v.HasWholesale = *p.WholesalePrice, true
		v.WMargin, v.HasWMg = margin(keptPrice(r, *p.WholesalePrice, p.Tax), p.Cost)
	}
	v.Tiers, v.TiersText = tierRows(p.Tiers), services.FormatTiers(p.Tiers)
	for _, pk := range p.Packs {
		row := render.PackRow{
			ID: pk.ID, Name: pk.Name, Units: pk.Units, Price: pk.Price, WholesalePrice: optMoneyText(pk.WholesalePrice),
			HasWholesale: pk.WholesalePrice != nil, PerUnit: math.Round(pk.Price/float64(pk.Units)*100) / 100,
			SKU: pk.SKU, Barcodes: strings.Join(pk.Barcodes, "\n"), Active: pk.Active,
			TiersText: services.FormatTiers(pk.Tiers), Tiers: tierRows(pk.Tiers), InStock: p.StockQuantity / pk.Units,
		}
		row.Margin, row.HasMargin = margin(keptPrice(r, pk.Price, p.Tax), p.Cost*float64(pk.Units))
		v.Packs = append(v.Packs, row)
	}
	v.AskRelease = askRelease
	v.Stock, v.Reorder = p.StockQuantity, p.ReorderLevel
	v.LowStock, v.OutOfStock = p.NeedsReorder(), p.OutOfStock()
	v.NotCounted = p.NotCounted
	v.MadeToOrder, v.SoldOut = p.MadeToOrder, p.SoldOut
	// "Receive a delivery" from the reorder list opens the stock form on
	// the received reason, so staff only enter the quantity.
	preselect := ""
	if r.URL.Query().Get("receive") == "1" {
		preselect = domain.StockReceived
	}
	v.ReceiptKey = newFormToken()
	for _, pk := range p.Packs {
		v.ReceivePacks = append(v.ReceivePacks, render.ReceivePack{ID: pk.ID, Name: pk.Name, Units: pk.Units})
	}
	for _, rs := range domain.StockReasons {
		v.Reasons = append(v.Reasons, render.Choice{Key: rs.Key, Label: rs.Label, Selected: rs.Key == preselect})
	}
	const when = "Jan 2, 3:04 PM"
	loc := businessLocation(r)
	for _, m := range act.Movements {
		note := m.Note
		if !v.CanPrice {
			note = noteWithoutCost(note)
		}
		row := render.MovementRow{
			When: m.CreatedAt.In(loc).Format(when), Balance: m.Balance, Reason: domain.StockReasonLabel(m.Reason),
			Note: note, Who: m.UserEmail, OrderID: m.OrderID, OrderCode: m.OrderCode, In: m.Change > 0,
		}
		if m.Change > 0 {
			row.Change = "+" + strconv.Itoa(m.Change)
		} else {
			row.Change = "−" + strconv.Itoa(-m.Change)
		}
		v.Movements = append(v.Movements, row)
	}
	for _, e := range act.Events {
		if !v.CanPrice && isCostEvent(e.Summary) {
			continue
		}
		v.Events = append(v.Events, render.EventRow{When: e.CreatedAt.In(loc).Format(when), Summary: e.Summary, Who: e.UserEmail})
	}
	v.Sales = salesRows([]domain.ProductSales{act.Last30, act.Last90}, v.CanPrice)

	if v.CanPrice && h.Online != nil {
		o, err := repository.GetProductOnline(r.Context(), h.Online, ws, p.ID)
		if err != nil {
			// The rest of the page still works without the store section.
			log.Println("❌ GetProductOnline error:", err)
		} else {
			price := float64(o.PriceCents) / 100
			if o.PriceCents == 0 && !o.Published {
				price = p.Price // not set yet: start from the register price
			}
			mode := o.Mode()
			if !o.Published && mode == repository.SellShow {
				mode = repository.SellOrder // nothing chosen yet
			}
			v.Online = &render.ProductOnlineView{
				Mode:      mode,
				Published: o.Published, Pickup: o.Pickup || (!o.Published && !o.Inquiry), Inquiry: o.Inquiry, Price: moneyText(price),
				Slug: o.Slug, StoreEnabled: o.StoreEnabled, Active: p.Status == "active",
			}
		}
		if age, err := repository.ProductMinAge(r.Context(), h.Online, ws, p.ID); err != nil {
			log.Println("❌ ProductMinAge error:", err)
		} else {
			v.Age = ageView(age)
			if v.Online != nil && v.Age.MinAge > 0 {
				v.Online.MinAge = v.Age.MinAge
			}
			if v.Online != nil && v.Age.MinAge == 0 && !v.Online.Published {
				v.Online.Look = string(domain.LooksAgeRestricted(p.Name, p.Category, p.Brand))
				if v.Online.Look != "" && section == "online" && r.Method == http.MethodPost {
					// Asked after Save: keep what the owner chose.
					v.Online.Price = r.PostFormValue("onlinePrice")
					v.Online.Published = r.PostFormValue("published") == "1"
					v.Online.AnyAge = r.PostFormValue("anyAge") == "1"
					v.Online.Pickup, v.Online.Inquiry = r.PostFormValue("pickup") == "1", r.PostFormValue("inquiry") == "1"
					if raw, sent := r.PostForm["mode"]; sent {
						if chosen, known := (repository.OnlinePublishing{}).WithMode(strings.Join(raw, "")); known {
							v.Online.Mode = chosen.Mode()
						}
					}
				}
			}
		}
	}

	if v.CanPrice && h.Online != nil {
		if m, err := repository.ProductPrepMinutes(r.Context(), h.Online, ws, p.ID); err != nil {
			log.Println("❌ ProductPrepMinutes error:", err)
		} else {
			v.Prep = &render.ProductPrepView{}
			if m != nil {
				v.Prep.Minutes, v.Prep.Saved = strconv.Itoa(*m), repository.PrepMinutesLabel(*m)
			}
			if section == "prep" && r.Method == http.MethodPost {
				v.Prep.Minutes = r.PostFormValue("prepMinutes") // keep what was typed
			}
		}
	}

	switch r.URL.Query().Get("msg") {
	case "saved":
		v.Notice = "Saved."
	case "sold-out":
		if p.SoldOut {
			v.Notice = "Marked sold out. Nobody can order it until you put it back."
		} else {
			v.Notice = "Back on sale."
		}
	case "pack":
		v.Notice = "Pack size saved."
	case "pack-removed":
		v.Notice = "Pack size removed."
	case "tiers":
		v.Notice = "Quantity prices saved."
	case "transfer":
		v.Notice = "Stock transferred. The total is unchanged."
	case "stock":
		v.Notice = "Stock updated."
	case "received", "received-again":
		// Say a delivery was received only when its receipt is this
		// product's, in this workspace.
		if h.Locations != nil {
			rid, err := strconv.ParseInt(r.URL.Query().Get("receipt"), 10, 64)
			if err == nil && rid > 0 {
				rc, err := repository.ReceiptByID(r.Context(), h.Locations, ws, p.ID, rid)
				switch {
				case err == nil:
					v.Notice = "Delivery received."
					v.Receipt = receiptView(rc, p, v.CanPrice, r.URL.Query().Get("msg") == "received-again")
				case !errors.Is(err, repository.ErrNotFound):
					log.Printf("read receipt %d: %v", rid, err)
				}
			}
		}
	case "online":
		v.Notice = "Online store updated."
	case "age":
		v.Notice = "Age restriction saved."
	case "prep":
		v.Notice = "Usual preparation time saved."
	}
	v.Error, v.Section = msg, section
	if acct, ok := AccountFrom(r.Context()); ok {
		data.Account = accountBar(acct)
	}
	h.Renderer.RenderStatus(w, status, "product", data)
}

// receiptView explains a recorded delivery: units added, the stock and
// reorder status after it and, for owners and admins, the cost change.
func receiptView(rc repository.Receipt, p domain.Product, canPrice, again bool) *render.ReceiptView {
	v := &render.ReceiptView{Again: again, Units: rc.Units, StockBefore: rc.StockBefore, StockAfter: rc.StockAfter, VendorRef: rc.VendorRef, Unit: p.Unit}
	if rc.PackName != "" {
		v.Counted = fmt.Sprintf("%d × %s", rc.Packs, rc.PackName)
		// An order's case is named by its size: "Case of 12" (#1743).
		if size := fmt.Sprintf(" of %d", rc.PackUnits); !strings.HasSuffix(rc.PackName, size) {
			v.Counted += size
		}
	}
	if p.ReorderLevel > 0 {
		v.ReorderLevel = p.ReorderLevel
		v.StillLow = p.StockQuantity <= p.ReorderLevel
	}
	if canPrice && rc.UnitCost != nil {
		v.HasCost = true
		v.UnitCost, v.CostBefore, v.CostAfter = *rc.UnitCost, rc.CostBefore, rc.CostAfter
	}
	return v
}

func productStatusLabel(key string) string {
	for _, s := range domain.ProductStatuses {
		if s.Key == key {
			return s.Label
		}
	}
	return key
}

// optAmount reads an optional money field: nil when blank.
func optAmount(s string) (*float64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, true
	}
	v := services.ParseAmount(s)
	if v == 0 && strings.Trim(s, "$0., ") != "" {
		return nil, false
	}
	return &v, true
}

func amount(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, true
	}
	v := services.ParseAmount(s)
	if v == 0 && strings.Trim(s, "$0., ") != "" {
		return 0, false
	}
	return v, true
}

// productError shows a save error on the product page in its section.
func (h *ProductsHandler) productError(w http.ResponseWriter, r *http.Request, id int, form *render.ProductFormData, section string, err error) {
	var pe services.ProductErrors
	var taken *services.CodeTakenError
	switch {
	case errors.As(err, &pe):
		h.detail(w, r, id, http.StatusUnprocessableEntity, form, section, pe.Error())
	case errors.As(err, &taken):
		h.detail(w, r, id, http.StatusUnprocessableEntity, form, section, taken.Error())
	case errors.Is(err, services.ErrPricesLocked):
		h.detail(w, r, id, http.StatusForbidden, form, section, "Only an owner or admin can change prices, cost, pack sizes or status.")
	case errors.Is(err, services.ErrEditConflict):
		h.detail(w, r, id, http.StatusConflict, nil, section, "Someone else saved this product while you were editing it. Here is the latest version: make your change again.")
	case errors.Is(err, services.ErrProductNotFound):
		http.NotFound(w, r)
	default:
		log.Println("❌ product save error:", err)
		h.detail(w, r, id, http.StatusInternalServerError, form, section, "That couldn't be saved. Please try again.")
	}
}

func (h *ProductsHandler) saveDetails(w http.ResponseWriter, r *http.Request, id int) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form submission.", http.StatusBadRequest)
		return
	}
	f := render.ProductFormData{
		SKU: r.PostFormValue("sku"), Name: r.PostFormValue("name"), Brand: r.PostFormValue("brand"),
		Barcodes: r.PostFormValue("barcodes"), Description: r.PostFormValue("description"),
		Category: r.PostFormValue("category"), Unit: r.PostFormValue("unit"), Status: r.PostFormValue("status"),
		Price: r.PostFormValue("price"), WholesalePrice: r.PostFormValue("wholesalePrice"), Cost: r.PostFormValue("cost"),
		ReorderLevel: r.PostFormValue("reorderLevel"), TaxCategory: r.PostFormValue("taxCategory"),
		MadeToOrder: r.PostFormValue("madeToOrder") == "1",
	}
	readMaster(r, &f)
	version, err := time.Parse(time.RFC3339Nano, r.PostFormValue("version"))
	if err != nil {
		h.detail(w, r, id, http.StatusBadRequest, &f, "details", "The page was out of date. Please try again.")
		return
	}
	e := services.ProductEdit{
		SKU: f.SKU, Name: f.Name, Brand: f.Brand, Description: f.Description, Category: f.Category,
		Unit: f.Unit, Status: f.Status, Barcodes: []string{f.Barcodes},
	}
	if r.PostForm.Has("family") {
		master, err := masterFromForm(f)
		if err != nil {
			h.detail(w, r, id, http.StatusUnprocessableEntity, &f, "details", "Please "+err.Error()+".")
			return
		}
		e.Master = &master
	}
	var ok1, ok2, ok3 bool
	price, err1 := typedMoney(r, f.Price)
	cost, err2 := typedMoney(r, f.Cost)
	wholesale, err3 := typedMoney(r, f.WholesalePrice)
	if err := cmp.Or(err1, err2, err3); err != nil {
		h.detail(w, r, id, http.StatusUnprocessableEntity, &f, "details", err.Error())
		return
	}
	e.Price, ok1 = amount(price)
	e.Cost, ok2 = amount(cost)
	e.WholesalePrice, ok3 = optAmount(wholesale)
	n, err := strconv.Atoi(strings.TrimSpace(f.ReorderLevel))
	if strings.TrimSpace(f.ReorderLevel) == "" {
		n, err = 0, nil
	}
	e.ReorderLevel, e.MadeToOrder = n, f.MadeToOrder
	if !ok1 || !ok2 || !ok3 || err != nil {
		h.detail(w, r, id, http.StatusUnprocessableEntity, &f, "details", "Enter prices as amounts such as 12.50, and the reorder level as a whole number.")
		return
	}
	tax, known := taxFromForm(r, h.TaxCategories)
	if !known {
		h.detail(w, r, id, http.StatusUnprocessableEntity, &f, "details", "That tax category is no longer offered. Choose another.")
		return
	}
	if e.Tax = tax; !canPrice(r) {
		e.Tax = nil // like the price, not a member's to change
	}
	if canPrice(r) && e.Cost > 0 && r.PostFormValue("confirmBelowCost") != "1" {
		// Only a change to the price or cost needs confirming; saving
		// other details of a product already priced below cost does not.
		// Its tax counts as the price: it may be inside it.
		cur, err := h.ProductService.GetProduct(r.Context(), workspaceID(r), id)
		if err != nil {
			h.productError(w, r, id, &f, "details", err)
			return
		}
		taxes := cur.Tax
		if e.Tax != nil {
			taxes = lineTax(e.Tax)
		}
		if belowCost(keptPrice(r, e.Price, taxes), e.Cost) &&
			(domain.Cents(cur.Price) != domain.Cents(e.Price) || domain.Cents(cur.Cost) != domain.Cents(e.Cost) || (e.Tax != nil && e.Tax.ID != cur.TaxCategoryID)) {
			h.detail(w, r, id, http.StatusUnprocessableEntity, &f, "details", belowCostMsg)
			return
		}
	}
	if !canPrice(r) {
		// Fields a member can't change come from the saved product (the
		// page doesn't offer them to members).
		cur, err := h.ProductService.GetProduct(r.Context(), workspaceID(r), id)
		if err != nil {
			h.productError(w, r, id, &f, "details", err)
			return
		}
		e.Price, e.Cost, e.WholesalePrice, e.Status = cur.Price, cur.Cost, cur.WholesalePrice, cur.Status
		e.MadeToOrder = cur.MadeToOrder
	}
	if released, err := h.released(r, id, e); err != nil {
		h.productError(w, r, id, &f, "details", err)
		return
	} else if len(released) > 0 && !canPrice(r) {
		h.detail(w, r, id, http.StatusForbidden, &f, "details", releasedMsg(released)+" Ask an owner or admin to make this change.")
		return
	} else if len(released) > 0 && r.PostFormValue("confirmRelease") != "1" {
		h.detail(w, r, id, http.StatusUnprocessableEntity, &f, releaseSection, releasedMsg(released)+" If it needs an age limit, set that first. If not, tick the box under Category and save again.")
		return
	}
	if _, err := h.ProductService.UpdateProduct(r.Context(), workspaceID(r), id, e, version, actor(r), canPrice(r)); err != nil {
		h.productError(w, r, id, &f, "details", err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/products/%d?msg=saved#details", id), http.StatusSeeOther)
}

// releaseSection is the details section with the box to agree to a release.
const releaseSection = "details-release"

// released names the products an edit would let "publish everything" take
// online although their category keeps them back now (#1703).
func (h *ProductsHandler) released(r *http.Request, id int, e services.ProductEdit) ([]string, error) {
	if h.Online == nil {
		return nil, nil
	}
	old, err := h.ProductService.GetProduct(r.Context(), workspaceID(r), id)
	if err != nil {
		return nil, err
	}
	p, _, err := services.PrepareEdit(old, e)
	if err != nil {
		return nil, nil // saving it says what is wrong
	}
	if p.Name == old.Name && p.Category == old.Category && p.Brand == old.Brand && p.Status == old.Status {
		return nil, nil
	}
	return repository.ReleasedByEdit(r.Context(), h.Online, workspaceID(r), domain.PublishState{
		ID: id, Name: p.Name, Category: p.Category, Brand: p.Brand, Active: p.Status == domain.ProductStatusActive,
	})
}

func releasedMsg(names []string) string {
	list := strings.Join(names[:min(len(names), 3)], ", ")
	if more := len(names) - 3; more > 0 {
		list += fmt.Sprintf(" and %d more", more)
	}
	return "Not saved yet. Publishing everything leaves out " + list + ", because much of the category looks like tobacco, vapor or alcohol. This change would end that, so the next time everything is published it could go online."
}

func (h *ProductsHandler) savePack(w http.ResponseWriter, r *http.Request, id int) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form submission.", http.StatusBadRequest)
		return
	}
	in := services.PackInput{
		Name: r.PostFormValue("packName"), SKU: r.PostFormValue("packSku"),
		Barcodes: []string{r.PostFormValue("packBarcodes")}, Active: r.PostFormValue("packActive") != "",
	}
	in.ID, _ = strconv.Atoi(r.PostFormValue("packId"))
	if in.ID == 0 {
		in.Active = true
	}
	units, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("units")))
	typedPrice, err1 := typedMoney(r, r.PostFormValue("packPrice"))
	typedWholesale, err2 := typedMoney(r, r.PostFormValue("packWholesale"))
	if err := cmp.Or(err1, err2); err != nil {
		h.detail(w, r, id, http.StatusUnprocessableEntity, nil, packSection(in.ID), err.Error())
		return
	}
	price, ok1 := amount(typedPrice)
	wp, ok2 := optAmount(typedWholesale)
	if err != nil || !ok1 || !ok2 || strings.TrimSpace(r.PostFormValue("packPrice")) == "" {
		h.detail(w, r, id, http.StatusUnprocessableEntity, nil, packSection(in.ID), "Enter how many units the pack holds and its price, such as 24 and 28.00.")
		return
	}
	in.Units, in.Price, in.WholesalePrice = units, price, wp
	if _, err := h.ProductService.SavePack(r.Context(), workspaceID(r), id, in, actor(r), canPrice(r)); err != nil {
		h.productError(w, r, id, nil, packSection(in.ID), err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/products/%d?msg=pack#packs", id), http.StatusSeeOther)
}

func packSection(id int) string {
	if id == 0 {
		return "pack-new"
	}
	return fmt.Sprintf("pack-%d", id)
}

func (h *ProductsHandler) deletePack(w http.ResponseWriter, r *http.Request, id, packID int) {
	if err := h.ProductService.DeletePack(r.Context(), workspaceID(r), id, packID, actor(r), canPrice(r)); err != nil {
		h.productError(w, r, id, nil, packSection(packID), err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/products/%d?msg=pack-removed#packs", id), http.StatusSeeOther)
}

func (h *ProductsHandler) saveTiers(w http.ResponseWriter, r *http.Request, id int) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form submission.", http.StatusBadRequest)
		return
	}
	packID, _ := strconv.Atoi(r.PostFormValue("pack"))
	section := "tiers"
	if packID != 0 {
		section = packSection(packID)
	}
	tiers, err := services.ParseTiersIn(businessCurrency(r), r.PostFormValue("tiers"))
	if errors.As(err, new(*currency.InputError)) {
		h.detail(w, r, id, http.StatusUnprocessableEntity, nil, section, err.Error())
		return
	}
	if err != nil {
		h.detail(w, r, id, http.StatusUnprocessableEntity, nil, section, "Write each quantity price as quantity and price, such as 10+ 11.50.")
		return
	}
	if err := h.ProductService.SetTiers(r.Context(), workspaceID(r), id, packID, tiers, actor(r), canPrice(r)); err != nil {
		h.productError(w, r, id, nil, section, err)
		return
	}
	anchor := "pricing"
	if packID != 0 {
		anchor = "packs"
	}
	http.Redirect(w, r, fmt.Sprintf("/products/%d?msg=tiers#%s", id, anchor), http.StatusSeeOther)
}

// saveOnline publishes the product to the online store or takes it down.
// Delivery and shipping are set on /online-store/products and kept as they are.
func (h *ProductsHandler) saveOnline(w http.ResponseWriter, r *http.Request, id int) {
	if !canPrice(r) {
		http.Error(w, "Only an owner or admin can change the online store.", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form submission.", http.StatusBadRequest)
		return
	}
	ws := workspaceID(r)
	current, err := repository.GetProductOnline(r.Context(), h.Online, ws, id)
	if errors.Is(err, pgx.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Println("❌ GetProductOnline error:", err)
		http.Error(w, "Please try again.", http.StatusInternalServerError)
		return
	}
	typed, err := typedMoney(r, r.PostFormValue("onlinePrice"))
	if err != nil {
		h.detail(w, r, id, http.StatusUnprocessableEntity, nil, "online", err.Error())
		return
	}
	price, ok := parseMoney(strings.TrimSpace(typed))
	if !ok || price < 0 || price > 9999999999 {
		h.detail(w, r, id, http.StatusUnprocessableEntity, nil, "online", "Enter the online price in dollars, such as 6.99.")
		return
	}
	p := current.OnlinePublishing
	p.PriceCents = int64(math.Round(price * 100))
	p.Published = r.PostFormValue("published") == "1"
	p.Pickup = r.PostFormValue("pickup") == "1"
	// A service takes quote requests instead of pickup orders (#1192 WP06).
	p.Inquiry = r.PostFormValue("inquiry") == "1"
	if raw, sent := r.PostForm["mode"]; sent {
		// The boxes above are what pages opened before the choice send (#1499).
		var known bool
		if p, known = p.WithMode(strings.Join(raw, "")); !known {
			h.detail(w, r, id, http.StatusUnprocessableEntity, nil, "online", "Choose how customers buy this.")
			return
		}
	}
	if p.Published && !p.Orderable() && !p.ShowOnly {
		h.detail(w, r, id, http.StatusUnprocessableEntity, nil, "online", "Choose how customers buy this to show it online.")
		return
	}
	// With quote requests only, no price means "price on request".
	if p.Published && p.PriceCents == 0 && p.Mode() != repository.SellQuote {
		h.detail(w, r, id, http.StatusUnprocessableEntity, nil, "online", "Enter a price above zero, or choose “Ask for a quote” to show “Price on request”.")
		return
	}
	// Asked once, when the product first goes online (#1594).
	if p.Published && r.PostFormValue("anyAge") != "1" {
		look, err := repository.AgeQuestion(r.Context(), h.Online, ws, id)
		if err != nil {
			log.Println("❌ AgeQuestion error:", err)
			h.detail(w, r, id, http.StatusInternalServerError, nil, "online", "That could not be saved. Please try again.")
			return
		}
		if look != "" {
			h.detail(w, r, id, http.StatusUnprocessableEntity, nil, "online", "Not online yet. Can customers of any age buy this? If so, tick the box below and save again. If not, set the age limit above.")
			return
		}
	}
	if err := repository.SaveOnlinePublishing(r.Context(), h.Online, ws, id, p); errors.Is(err, repository.ErrAgeRestrictedOnline) {
		h.detail(w, r, id, http.StatusUnprocessableEntity, nil, "online", "This product is age-restricted, so it's sold in your store only and can't be shown online.")
		return
	} else if err != nil {
		log.Println("❌ SaveOnlinePublishing error:", err)
		h.detail(w, r, id, http.StatusInternalServerError, nil, "online", "That could not be saved. Please try again.")
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/products/%d?msg=online#online", id), http.StatusSeeOther)
}

// ageChoices are the minimum ages an owner can pick (#1166). The database
// allows 18 to 21; these are the two that tobacco, vapor and alcohol use.
var ageChoices = []int{18, 21}

func ageView(minAge *int) *render.ProductAgeView {
	v := &render.ProductAgeView{}
	if minAge != nil {
		v.MinAge = *minAge
	}
	v.Choices = append(v.Choices, render.Choice{Key: "", Label: "No age limit", Selected: v.MinAge == 0})
	for _, a := range ageChoices {
		v.Choices = append(v.Choices, render.Choice{Key: strconv.Itoa(a), Label: fmt.Sprintf("%d and over", a), Selected: v.MinAge == a})
	}
	return v
}

// saveAge sets or clears the product's age restriction (#1166). Owners and
// admins only. Restricting a product takes it off the online store in the
// same statement, and the change is written to the product's history.
func (h *ProductsHandler) saveAge(w http.ResponseWriter, r *http.Request, id int) {
	if !canPrice(r) {
		http.Error(w, "Only an owner or admin can change the age restriction.", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form submission.", http.StatusBadRequest)
		return
	}
	var minAge *int
	summary := "Age restriction removed"
	if raw := strings.TrimSpace(r.PostFormValue("minAge")); raw != "" {
		n, err := strconv.Atoi(raw)
		ok := err == nil
		if ok {
			ok = false
			for _, a := range ageChoices {
				ok = ok || n == a
			}
		}
		if !ok {
			h.detail(w, r, id, http.StatusUnprocessableEntity, nil, "age", "Choose no age limit, 18 and over, or 21 and over.")
			return
		}
		minAge = &n
		summary = fmt.Sprintf("Age restriction set to %d and over (sold in store only)", n)
	}
	err := repository.SetProductMinAgeLogged(r.Context(), h.Online, workspaceID(r), id, minAge, actor(r), summary)
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, repository.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Println("❌ SetProductMinAge error:", err)
		h.detail(w, r, id, http.StatusInternalServerError, nil, "age", "That could not be saved. Please try again.")
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/products/%d?msg=age#age", id), http.StatusSeeOther)
}

// savePrep sets or clears the product's usual preparation time (#1555).
// Owners and admins only. An empty box clears it. Accepting an online
// pickup order then offers the longest usual time among its lines as the
// ready time; nothing else uses it.
func (h *ProductsHandler) savePrep(w http.ResponseWriter, r *http.Request, id int) {
	if !canPrice(r) {
		http.Error(w, "Only an owner or admin can change the preparation time.", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form submission.", http.StatusBadRequest)
		return
	}
	var minutes *int
	if raw := strings.TrimSpace(r.PostFormValue("prepMinutes")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || !repository.ValidPrepMinutes(n) {
			h.detail(w, r, id, http.StatusUnprocessableEntity, nil, "prep",
				fmt.Sprintf("Enter whole minutes from %d to %d, or leave it empty for no usual time.", repository.PrepMinutesLowest, repository.PrepMinutesHighest))
			return
		}
		minutes = &n
	}
	err := repository.SetProductPrepMinutes(r.Context(), h.Online, workspaceID(r), id, minutes, actor(r))
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, repository.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Println("❌ SetProductPrepMinutes error:", err)
		h.detail(w, r, id, http.StatusInternalServerError, nil, "prep", "That could not be saved. Please try again.")
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/products/%d?msg=prep#prep", id), http.StatusSeeOther)
}

func (h *ProductsHandler) adjustStock(w http.ResponseWriter, r *http.Request, id int) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form submission.", http.StatusBadRequest)
		return
	}
	q, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("quantity")))
	if err != nil {
		h.detail(w, r, id, http.StatusUnprocessableEntity, nil, "stock", "Enter how many, as a whole number.")
		return
	}
	if r.PostFormValue("reason") == domain.StockReceived && h.Locations != nil {
		h.receiveStock(w, r, id, q)
		return
	}
	// The stock form's one-time key (named for receiving, which shares it).
	c := services.StockChange{Reason: r.PostFormValue("reason"), Quantity: q, Note: r.PostFormValue("note"), Key: r.PostFormValue("receiptKey")}
	// Blank or unreadable means an older form: no version to compare.
	c.Version, _ = time.Parse(time.RFC3339Nano, r.PostFormValue("version"))
	_, err = h.ProductService.AdjustStock(r.Context(), workspaceID(r), id, c, actor(r))
	var moved *repository.ErrStockMoved
	switch {
	case errors.As(err, &moved):
		h.detail(w, r, id, http.StatusConflict, nil, "stock", fmt.Sprintf("This product changed after the page was opened, so nothing was saved. Stock is %d now. Check the shelf, then enter the total again.", moved.Now))
		return
	case errors.Is(err, repository.ErrFormKeyUsed):
		h.detail(w, r, id, http.StatusConflict, nil, "stock", "This form was already used for a different stock change, so nothing new was saved. Check the stock history, then try again.")
		return
	case errors.Is(err, repository.ErrFormKey):
		h.detail(w, r, id, http.StatusBadRequest, nil, "stock", "The page was out of date. Check the stock history, then try again.")
		return
	case err != nil:
		h.productError(w, r, id, nil, "stock", err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/products/%d?msg=stock#stock", id), http.StatusSeeOther)
}

// receiveStock records a delivery (#434): counted in single units or one
// of the product's pack sizes, with an optional vendor reference and cost.
// Only owners and admins enter a cost. The form's one-time key makes a
// repeated submission show the first receipt instead of adding stock twice.
func (h *ProductsHandler) receiveStock(w http.ResponseWriter, r *http.Request, id, packs int) {
	in := repository.ReceiptInput{Packs: packs, VendorRef: r.PostFormValue("vendorRef"), Note: r.PostFormValue("note"), Key: r.PostFormValue("receiptKey")}
	if in.Key == "" {
		in.Key = newFormToken() // an older form without a key: no retry protection
	}
	if p := strings.TrimSpace(r.PostFormValue("pack")); p != "" && p != "0" {
		pid, err := strconv.Atoi(p)
		if err != nil || pid <= 0 {
			h.detail(w, r, id, http.StatusUnprocessableEntity, nil, "stock", "Choose how the delivery was counted.")
			return
		}
		in.PackID = pid
	}
	if c := strings.TrimSpace(r.PostFormValue("packCost")); c != "" {
		if !canPrice(r) {
			h.detail(w, r, id, http.StatusForbidden, nil, "stock", "Only an owner or admin can record what a delivery cost. Leave the cost blank.")
			return
		}
		c, err := typedMoney(r, c)
		if err != nil {
			h.detail(w, r, id, http.StatusUnprocessableEntity, nil, "stock", err.Error())
			return
		}
		v, ok := optAmount(c)
		if !ok || v == nil || invalidMoney(*v) {
			h.detail(w, r, id, http.StatusUnprocessableEntity, nil, "stock", "Enter the cost as an amount, like 12.50, or leave it blank.")
			return
		}
		cents := int64(math.Round(*v * 100))
		in.PackCostCents = &cents
	}
	rc, err := repository.ReceiveStock(r.Context(), h.Locations, workspaceID(r), id, in, actor(r))
	switch {
	case err == nil:
		msg := "received"
		if rc.Duplicate {
			msg = "received-again"
		}
		http.Redirect(w, r, fmt.Sprintf("/products/%d?msg=%s&receipt=%d#stock", id, msg, rc.ID), http.StatusSeeOther)
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, repository.ErrReceiptQuantity):
		h.detail(w, r, id, http.StatusUnprocessableEntity, nil, "stock", fmt.Sprintf("Enter how many arrived, as a whole number above zero (up to %d units).", repository.MaxReceiptUnits))
	case errors.Is(err, repository.ErrStockNotTracked):
		h.detail(w, r, id, http.StatusUnprocessableEntity, nil, "stock", "This product is made to order, so its stock is not tracked.")
	case errors.Is(err, repository.ErrReceiptPack):
		h.detail(w, r, id, http.StatusUnprocessableEntity, nil, "stock", "That pack size is no longer on this product. Choose how the delivery was counted.")
	case errors.Is(err, repository.ErrReceiptCost):
		h.detail(w, r, id, http.StatusUnprocessableEntity, nil, "stock", "Enter the cost as an amount, like 12.50, or leave it blank.")
	case errors.Is(err, repository.ErrReceiptText):
		h.detail(w, r, id, http.StatusUnprocessableEntity, nil, "stock", "Keep the reference under 80 characters and the note under 500.")
	case errors.Is(err, repository.ErrReceiptKeyUsed):
		h.detail(w, r, id, http.StatusConflict, nil, "stock", "This form was already used to receive another product, so nothing was added. Check the stock history, then try again.")
	case errors.Is(err, repository.ErrReceiptKey):
		h.detail(w, r, id, http.StatusBadRequest, nil, "stock", "The page was out of date. Check the stock history, then try again.")
	default:
		log.Printf("receive stock: %v", err)
		h.detail(w, r, id, http.StatusInternalServerError, nil, "stock", "Could not confirm this delivery. Check the stock history before trying again.")
	}
}

func invalidMoney(v float64) bool {
	return math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 999_999_999.99
}

func (h *ProductsHandler) transferStock(w http.ResponseWriter, r *http.Request, id int) {
	acct, ok := AccountFrom(r.Context())
	if !ok || !acct.CanManageTeam() || acct.IsStore() {
		http.Error(w, "Only owners and admins can transfer stock.", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid transfer", http.StatusBadRequest)
		return
	}
	from, a := strconv.ParseInt(r.PostForm.Get("from"), 10, 64)
	to, b := strconv.ParseInt(r.PostForm.Get("to"), 10, 64)
	qty, c := strconv.Atoi(r.PostForm.Get("units"))
	version, d := time.Parse(time.RFC3339Nano, r.PostForm.Get("version"))
	newName := ""
	if to == -1 {
		newName = strings.TrimSpace(r.PostForm.Get("newLocation"))
		if newName != "" {
			to = 0
		}
	}
	if a != nil || b != nil || c != nil || d != nil || to < 0 {
		h.detail(w, r, id, http.StatusUnprocessableEntity, nil, "transfer", "Choose both locations and enter a whole quantity. Name the new location if creating one.")
		return
	}
	err := repository.TransferStock(r.Context(), h.Locations, workspaceID(r), id, repository.Transfer{From: from, To: to, NewLocation: newName, Quantity: qty, Version: version}, actor(r))
	switch {
	case err == nil:
		http.Redirect(w, r, fmt.Sprintf("/products/%d?msg=transfer#locations", id), http.StatusSeeOther)
	case errors.Is(err, repository.ErrDuplicate):
		h.detail(w, r, id, http.StatusConflict, nil, "transfer", "That location exists. Select it from the destination list.")
	case errors.Is(err, repository.ErrTransfer):
		h.detail(w, r, id, http.StatusUnprocessableEntity, nil, "transfer", "Choose different locations and a positive quantity available at the source. Main is reserved.")
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, repository.ErrEditConflict):
		h.detail(w, r, id, http.StatusConflict, nil, "transfer", "Stock or product details changed. Review the latest balances before transferring again.")
	default:
		log.Printf("stock transfer: %v", err)
		h.detail(w, r, id, http.StatusInternalServerError, nil, "transfer", "Could not confirm this transfer. Check the balances and history before trying again.")
	}
}

// salesRows builds the Sales section. Profit is worked out in integer cents
// from the cost recorded on each sale, less returns, and is filled in only
// when the member may see cost: a member gets no profit, margin or notice
// about missing costs. When a sold or returned line has no recorded cost the
// profit is unknown and is not estimated from today's cost.
func salesRows(sales []domain.ProductSales, canPrice bool) []render.SalesRow {
	var rows []render.SalesRow
	for _, s := range sales {
		if s.Days == 0 {
			continue
		}
		row := render.SalesRow{Label: fmt.Sprintf("Last %d days", s.Days), Units: s.Units, Orders: s.Orders, Revenue: s.Revenue}
		if canPrice && (s.RevenueCents != 0 || s.CostCents != 0 || s.MissingCost > 0) {
			if s.MissingCost > 0 {
				row.ProfitUnknown = true
			} else {
				row.Profit = float64(s.ProfitCents) / 100
				row.HasProfit = true
				if s.RevenueCents > 0 {
					row.Margin = int(math.Round(float64(s.ProfitCents) / float64(s.RevenueCents) * 100))
				}
				row.HasMargin = s.RevenueCents > 0
			}
		}
		rows = append(rows, row)
	}
	return rows
}
