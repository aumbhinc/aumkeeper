package services

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/config"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/sheetimport"
	"aumkeeper/internal/shopifyorders"
)

// MaxShopifyBytes limits one uploaded order file.
const MaxShopifyBytes = 5 << 20

const shopifySource = "shopify"

// ImportedOrderService brings drafts and past orders in from Shopify
// (#1756): it reads the file, matches customers and products, and keeps what
// the owner approves. Only Confirm makes an order of one.
type ImportedOrderService struct {
	Repo      *repository.ImportedOrders
	Customers *CustomerService
	Products  *ProductService
	Location  *time.Location
	Now       func() time.Time
}

// What to do about a customer or product that isn't on file.
const (
	ChooseLater = "later" // keep the name from the file, decide later
	ChooseNew   = "new"   // add it
)

// ImportChoices are the owner's answers on the check page. Pick is by a
// Missing's Key: ChooseLater, ChooseNew or "id:12". Typed is what the owner
// typed to find a record instead, and wins over Pick.
type ImportChoices struct {
	Pick, Typed map[string]string
	// AllProducts is the answer for every product without one of its own.
	AllProducts string
}

// Suggestion is a record a missing one could be.
type Suggestion struct {
	ID    int
	Label string
}

// Missing is a customer or product of the file that isn't certain.
type Missing struct {
	Key     string
	Label   string
	Detail  string
	Orders  int // how many orders it is on
	Like    []Suggestion
	Pick    string // the answer that applies now
	Typed   string
	Problem string
}

// ImportedRow is one order of the file and what importing it would do.
type ImportedRow struct {
	Order    shopifyorders.Order
	Money    shopifyorders.Amounts
	Outcome  string // ListAdd, ListSkip or ListFix
	Reasons  []string
	Notes    []string
	Customer string // the customer it goes to, or the file's name for it
	MatchBy  string // "email", "company" ... or "" when not matched
	// NewCustomer is set when the customer will be added.
	NewCustomer bool
	Matched     int // lines whose product is known or will be added
	// Products says, for each line, which product it goes to and why.
	Products   []string
	ExistingID int // the imported order that is there already

	save repository.NewImportedOrder
}

// ImportedPlan is what importing a file would do. Nothing is saved yet.
type ImportedPlan struct {
	Kind           string
	Rows           []ImportedRow
	Add, Skip, Fix int
	Lines          int // product lines in the orders to add
	Customers      []Missing
	Products       []Missing
	NewCustomers   int
	NewProducts    int
	AllProducts    string
	Ignored        []string
	Removed        bool // a private number was taken out
	Problem        bool // an answer on the page needs another look
	Text           string

	customers []domain.Customer
	products  []plannedProduct
}

type plannedProduct struct {
	key     string
	product domain.Product
}

// ImportedResult is what an import did.
type ImportedResult struct {
	Orders, Customers, Products, Already int
	// ProductsLeft could not be added; their lines are kept without one.
	ProductsLeft int
}

func shortKey(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:8])
}

// looksLikeShopifyOrders reports whether a list is Shopify's own export: its
// prices and dates would be lost if it were read as new orders.
func looksLikeShopifyOrders(src []byte) bool {
	line, _, _ := strings.Cut(strings.ToLower(string(src[:min(len(src), 4096)])), "\n")
	return strings.Contains(line, "lineitem quantity") && strings.Contains(line, "lineitem price") || shopifyorders.HasNotedPrices(string(src[:min(len(src), 4096)]))
}

func (s *ImportedOrderService) today(ctx context.Context) time.Time {
	return config.BusinessDate(s.Now(), config.BusinessLocation(ctx, s.Location))
}

// Today is the business's own day.
func (s *ImportedOrderService) Today(ctx context.Context) time.Time { return s.today(ctx) }

// readShopify reads the file's orders from its first sheet that has some.
func (s *ImportedOrderService) readShopify(ctx context.Context, src []byte) (shopifyorders.File, error) {
	var f shopifyorders.File
	if len(src) > MaxShopifyBytes {
		return f, listError("The file is too large. Export fewer orders from Shopify at once.")
	}
	sheets, err := sheetimport.ReadContext(ctx, src)
	if errors.Is(err, sheetimport.ErrUnreadable) {
		return f, listError("The file could not be read: " + strings.TrimPrefix(err.Error(), sheetimport.ErrUnreadable.Error()+": ") + ".")
	}
	if err != nil {
		return f, err
	}
	for _, sheet := range sheets {
		rows := make([]shopifyorders.Row, len(sheet.Rows))
		for i, r := range sheet.Rows {
			if slices.Contains(r.Cells, sheetimport.NoFormulaValue) {
				return f, listError(fmt.Sprintf("Line %d has a formula without a saved result. Choose the file from Shopify as it was exported.", r.Line))
			}
			rows[i] = shopifyorders.Row{Line: r.Line, Cells: r.Cells}
		}
		f, err = shopifyorders.Read(rows, config.BusinessLocation(ctx, s.Location), config.BusinessCountry(ctx))
		if errors.Is(err, shopifyorders.ErrNotOrders) {
			continue
		}
		var whole shopifyorders.Error
		if errors.As(err, &whole) {
			return f, listError(whole.Error())
		}
		return f, err
	}
	return f, listError("This isn't an order file from Shopify: it needs an order number, and a product, quantity and price on each line. For a list of new orders, use New orders.")
}

// Plan says what importing the file would do. It saves nothing.
func (s *ImportedOrderService) Plan(ctx context.Context, workspaceID int, kind string, src []byte, cur currency.Currency, choose ImportChoices) (ImportedPlan, error) {
	plan := ImportedPlan{Kind: kind, AllProducts: ChooseLater}
	if workspaceID <= 0 {
		return plan, ErrNoWorkspace
	}
	if kind != domain.ImportedHistorical {
		plan.Kind = domain.ImportedDraft
	}
	if choose.AllProducts == ChooseNew {
		plan.AllProducts = ChooseNew
	}
	file, err := s.readShopify(ctx, src)
	if err != nil {
		return plan, err
	}
	plan.Ignored = file.Ignored
	for i := range file.Orders {
		var found bool
		if file.Orders[i].Notes, found = dropPrivateLines(file.Orders[i].Notes); found {
			plan.Removed = true
		}
	}
	plan.Text = shopifyorders.Write(file.Orders)

	keys := make([]string, len(file.Orders))
	for i, o := range file.Orders {
		keys[i] = shopifyorders.NumberKey(o.Number)
	}
	known, err := s.Repo.Known(ctx, workspaceID, shopifySource, keys)
	if err != nil {
		return plan, err
	}
	today := s.today(ctx)
	for i, o := range file.Orders {
		row := ImportedRow{Order: o, Money: o.Settle(), Outcome: ListAdd, Customer: cmpName(o)}
		fix := func(msg string) { row.Outcome, row.Reasons = ListFix, append(row.Reasons, msg) }
		for _, p := range o.Problems {
			fix(p)
		}
		if o.Currency != "" && o.Currency != cur.Code {
			fix(fmt.Sprintf("It is in %s, and your business uses %s. Amounts are never converted.", o.Currency, cur.Code))
		}
		if plan.Kind == domain.ImportedDraft {
			switch o.Payment {
			case "paid", "refunded", "partially_refunded", "partially refunded", "voided":
				fix("Shopify says this order is " + strings.ReplaceAll(o.Payment, "_", " ") + ", so it isn't a draft. Import it under Past orders.")
			}
			if o.Status == shopifyorders.StatusCompleted && row.Outcome == ListAdd {
				row.Outcome = ListSkip
				row.Reasons = append(row.Reasons, "This draft already became an order in Shopify. To keep a record of it, import it under Past orders.")
			}
		} else if o.Date.After(today) {
			fix("Its date is in the future, so it isn't a past order.")
		}
		if id := known[keys[i]]; id != 0 {
			row.Outcome, row.ExistingID, row.Reasons = ListSkip, id, []string{"This order is already imported."}
		}
		if row.Outcome == ListAdd && !row.Money.Adds {
			row.Notes = append(row.Notes, fmt.Sprintf("Its lines, discount, shipping and tax come to %s, but the file's total is %s. The file's total is kept.", cur.Cents(row.Money.Sum()), cur.Cents(row.Money.Total)))
		}
		plan.Rows = append(plan.Rows, row)
	}

	if err := s.planCustomers(ctx, workspaceID, &plan, choose); err != nil {
		return plan, err
	}
	if err := s.planProducts(ctx, workspaceID, &plan, choose); err != nil {
		return plan, err
	}
	for i := range plan.Rows {
		switch r := &plan.Rows[i]; r.Outcome {
		case ListAdd:
			plan.Add++
			plan.Lines += len(r.Order.Lines)
			r.save.ImportedOrder = importedFrom(plan.Kind, *r, r.save.ImportedOrder)
			r.save.WorkspaceID = workspaceID
		case ListSkip:
			plan.Skip++
		default:
			plan.Fix++
		}
	}
	return plan, nil
}

func cmpName(o shopifyorders.Order) string {
	switch {
	case o.Name != "" && o.Company != "" && !strings.EqualFold(o.Name, o.Company):
		return o.Name + ", " + o.Company
	case o.Company != "":
		return o.Company
	case o.Name != "":
		return o.Name
	case o.Email != "":
		return o.Email
	}
	return o.Phone
}

// dropPrivateLines is dropPrivate for text on several lines.
func dropPrivateLines(s string) (string, bool) {
	lines, removed := strings.Split(s, "\n"), false
	for i, l := range lines {
		if v, found := dropPrivate(l); found {
			lines[i], removed = v, true
		}
	}
	return strings.TrimSpace(strings.Join(lines, "\n")), removed
}

// importedFrom is the record an order of the file is saved as. have holds
// the customer and lines already matched.
func importedFrom(kind string, r ImportedRow, have domain.ImportedOrder) domain.ImportedOrder {
	o, m := r.Order, r.Money
	have.Kind, have.Source, have.Number, have.NumberKey, have.Date = kind, shopifySource, o.Number, shopifyorders.NumberKey(o.Number), o.Date
	have.SourceStatus, have.InvoiceSent, have.PaymentStatus, have.FulfillmentStatus = o.Status, o.InvoiceSent, o.Payment, o.Fulfillment
	have.Name, have.Company, have.Email, have.Phone, have.Notes = o.Name, o.Company, o.Email, o.Phone, o.Notes
	have.Discount, have.Shipping, have.Tax, have.TaxInclusive, have.Total = m.Discount, m.Shipping, m.Tax, m.Inclusive, m.Total
	have.Original = domain.ImportedOriginal{Date: o.Created, Subtotal: o.Subtotal, Discount: o.Discount, Shipping: o.Shipping, Tax: o.Tax, Total: o.Total}
	for _, l := range o.Lines {
		have.Original.Lines = append(have.Original.Lines, domain.ImportedLine{Name: l.Name, SKU: l.SKU, Barcode: l.Barcode,
			Quantity: l.Quantity, Unit: l.Unit, Discount: l.Discount, NotTaxable: l.NotTaxable})
	}
	return have
}

func matchCustomers(list []domain.Customer) ([]shopifyorders.Customer, map[int]string) {
	out, names := make([]shopifyorders.Customer, 0, len(list)), map[int]string{}
	for _, c := range list {
		if c.WalkIn {
			continue
		}
		name := CustomerName(c)
		names[c.ID] = name
		if c.Company != "" && c.Company != name {
			names[c.ID] += ", " + c.Company
		}
		// A one-word contact is kept in the notes of a business (see
		// newCustomer), and still says whose order it is.
		if c.Notes != "" && c.FirstName == "" {
			if first, _, _ := strings.Cut(c.Notes, "\n"); strings.HasPrefix(first, contactNote) {
				name = strings.TrimPrefix(first, contactNote)
			}
		}
		out = append(out, shopifyorders.Customer{ID: c.ID, Name: name, Company: c.Company, Email: c.Email, Phone: c.PhoneNumber})
	}
	return out, names
}

const contactNote = "Contact: "

// planCustomers finds each order's customer, and applies the owner's answers
// for the ones that aren't certain.
func (s *ImportedOrderService) planCustomers(ctx context.Context, workspaceID int, plan *ImportedPlan, choose ImportChoices) error {
	list, err := s.Customers.ListCustomers(ctx, workspaceID)
	if err != nil {
		return err
	}
	have, names := matchCustomers(list)
	index := shopifyorders.NewCustomers(have)
	local := currency.LocalFor(config.BusinessCountry(ctx))

	at := map[string]int{} // Missing by its key
	var asked []shopifyorders.Customer
	newAt := map[int]int{} // Missing -> its place in plan.customers
	for i := range plan.Rows {
		row := &plan.Rows[i]
		row.save.NewCustomer = -1
		if row.Outcome != ListAdd {
			continue
		}
		o := row.Order
		m := index.Find(o)
		if m.ID != 0 {
			row.save.CustomerID, row.Customer, row.MatchBy = m.ID, names[m.ID], m.By
			continue
		}
		k := shopifyorders.CustomerKey(o)
		if k == "" {
			row.Notes = append(row.Notes, "The file doesn't say who the customer is. You can choose one after the import.")
			continue
		}
		n, ok := at[k]
		unsure := false
		if !ok {
			// The same new customer on two orders, one with an email and one
			// without, is asked about and added once.
			if same := shopifyorders.NewCustomers(asked).Find(o); same.ID != 0 {
				n, ok = same.ID-1, true
				at[k] = n
				// What this order adds about them tells the next one apart.
				asked[n].Email, asked[n].Phone = cmp.Or(asked[n].Email, o.Email), cmp.Or(asked[n].Phone, o.Phone)
				if c, ok := newAt[n]; ok {
					if more, why := newCustomer(o, local); why == "" {
						plan.customers[c].Email = cmp.Or(plan.customers[c].Email, more.Email)
						plan.customers[c].PhoneNumber = cmp.Or(plan.customers[c].PhoneNumber, more.PhoneNumber)
					}
				}
			} else {
				// It could be one of several new ones and has nothing of its
				// own to tell, so nobody is added for it unasked.
				unsure = len(same.Like) > 0 && o.Email == "" && o.Phone == ""
			}
		}
		if !ok {
			n = len(plan.Customers)
			at[k] = n
			asked = append(asked, shopifyorders.Customer{ID: n + 1, Name: o.Name, Company: o.Company, Email: o.Email, Phone: o.Phone})
			miss := Missing{Key: "c" + shortKey(k), Label: cmpName(o), Detail: strings.Join(slices.DeleteFunc([]string{o.Email, o.Phone, o.City}, func(v string) bool { return v == "" }), " · ")}
			for _, id := range m.Like {
				miss.Like = append(miss.Like, Suggestion{id, names[id]})
			}
			// Someone who could be on file is asked about; nobody is added
			// twice without the owner saying so.
			miss.Pick = ChooseNew
			if len(m.Like) > 0 || unsure {
				miss.Pick = ChooseLater
			}
			answer(&miss, choose, index.Named, func(id int) bool { return names[id] != "" }, "customer")
			if miss.Pick == ChooseNew {
				c, why := newCustomer(o, local)
				if why != "" {
					miss.Problem, miss.Pick = why, ChooseLater
				} else {
					newAt[n] = len(plan.customers)
					plan.customers = append(plan.customers, c)
				}
			}
			plan.Problem = plan.Problem || miss.Problem != ""
			plan.Customers = append(plan.Customers, miss)
		}
		miss := &plan.Customers[n]
		miss.Orders++
		if c, ok := newAt[n]; ok {
			row.save.NewCustomer, row.NewCustomer = c, true
		} else if id := pickedID(miss.Pick); id != 0 {
			row.save.CustomerID, row.Customer, row.MatchBy = id, names[id], "your choice"
		}
	}
	plan.NewCustomers = len(plan.customers)
	return nil
}

// answer applies the owner's answer to a missing record.
func answer(m *Missing, choose ImportChoices, find func(string) int, exists func(int) bool, what string) {
	if v := strings.TrimSpace(choose.Typed[m.Key]); v != "" {
		m.Typed = v
		if id := find(v); id != 0 {
			m.Pick = fmt.Sprintf("id:%d", id)
			return
		}
		m.Pick, m.Problem = ChooseLater, "No single "+what+" matches what you typed. Check it, or choose from the list."
		return
	}
	switch v := choose.Pick[m.Key]; {
	case v == ChooseLater || v == ChooseNew:
		m.Pick = v
	case pickedID(v) != 0 && exists(pickedID(v)):
		m.Pick = v
	}
}

func pickedID(v string) int {
	s, ok := strings.CutPrefix(v, "id:")
	if !ok || len(s) == 0 || len(s) > 18 || strings.Trim(s, "0123456789") != "" {
		return 0
	}
	return atoi(s)
}

// newCustomer is the customer an order of the file would add. A detail that
// isn't valid is left out; the order keeps it as written.
func newCustomer(o shopifyorders.Order, local currency.Local) (domain.Customer, string) {
	c := domain.Customer{Company: o.Company, Email: o.Email, PhoneNumber: o.Phone, Street: o.Street, City: o.City, State: o.State, ZipCode: o.Zip,
		Status: domain.CustomerActive}
	if o.Name != "" && !strings.EqualFold(o.Name, o.Company) {
		c.FirstName, c.LastName = splitName(o.Name)
		if c.FirstName == "" || c.LastName == "" {
			// Customers need a last name; one word is still worth keeping.
			c.FirstName, c.LastName = "", ""
			if c.Company == "" {
				c.Company = o.Name
			} else {
				c.Notes = contactNote + o.Name
			}
		}
	}
	if full, ok := usStates[strings.ToUpper(c.State)]; ok && local.HasRegion(full) {
		c.State = full
	}
	normalizeCustomer(&c, local)
	errs := validateCustomer(c, local)
	for field, v := range map[string]*string{"email": &c.Email, "phoneNumber": &c.PhoneNumber, "state": &c.State, "zipCode": &c.ZipCode, "street": &c.Street, "city": &c.City} {
		if _, bad := errs[field]; bad {
			*v = ""
			delete(errs, field)
		}
	}
	if len(errs) > 0 {
		return c, "This customer can't be added from the file: " + errs.Error()
	}
	return c, ""
}

// planProducts finds each line's product, and applies the owner's answers.
func (s *ImportedOrderService) planProducts(ctx context.Context, workspaceID int, plan *ImportedPlan, choose ImportChoices) error {
	list, err := s.Products.ListProducts(ctx, workspaceID)
	if err != nil {
		return err
	}
	have, names := matchProducts(list)
	index := shopifyorders.NewProducts(have)
	packs := map[string]string{}
	for _, p := range list {
		for _, k := range p.Packs {
			for _, code := range append([]string{k.SKU}, k.Barcodes...) {
				packs[strings.ToLower(code)] = p.Name + ", " + k.Name
			}
		}
	}

	at := map[string]int{}
	newAt := map[int]int{}
	for i := range plan.Rows {
		row := &plan.Rows[i]
		if row.Outcome != ListAdd {
			continue
		}
		on := map[int]bool{}
		for _, l := range row.Order.Lines {
			line := domain.ImportedLine{Name: l.Name, SKU: l.SKU, Barcode: l.Barcode, Quantity: l.Quantity, Unit: l.Unit, Discount: l.Discount, NotTaxable: l.NotTaxable}
			k := shopifyorders.ProductKey(l)
			n, ok := at[k]
			if !ok {
				m := index.Find(l)
				if m.ID != 0 {
					line.ProductID = m.ID
					row.Matched++
					row.Products = append(row.Products, names[m.ID]+", found by "+m.By)
					row.save.Lines = append(row.save.Lines, line)
					continue
				}
				n = len(plan.Products)
				at[k] = n
				miss := Missing{Key: "p" + shortKey(k), Label: l.Name, Pick: plan.AllProducts}
				if l.SKU != "" {
					miss.Detail = "SKU " + l.SKU
				}
				if pack := packs[strings.ToLower(l.SKU)]; l.SKU != "" && pack != "" {
					miss.Detail += " · here this is the code of " + pack + ", and a draft can't count in packs yet"
				}
				for _, id := range m.Like {
					miss.Like = append(miss.Like, Suggestion{id, names[id]})
				}
				if len(m.Like) > 0 && plan.AllProducts == ChooseNew {
					// It could be one of these, so "add them all" doesn't cover it.
					miss.Pick = ChooseLater
				}
				answer(&miss, choose, index.Named, func(id int) bool { return names[id] != "" }, "product")
				if miss.Pick == ChooseNew {
					p, why := newProduct(workspaceID, l, k)
					if why != "" {
						miss.Problem, miss.Pick = why, ChooseLater
					} else {
						newAt[n] = len(plan.products)
						plan.products = append(plan.products, plannedProduct{miss.Key, p})
					}
				}
				plan.Problem = plan.Problem || miss.Problem != ""
				plan.Products = append(plan.Products, miss)
			}
			miss := &plan.Products[n]
			if !on[n] {
				on[n] = true
				miss.Orders++
			}
			if p, ok := newAt[n]; ok {
				// Its ID is known once it is added; until then the line
				// points at its place in the plan.
				line.ProductID = -(p + 1)
				row.Matched++
				row.Products = append(row.Products, "a new product")
				// The catalog price is the highest one it was offered at.
				plan.products[p].product.Price = max(plan.products[p].product.Price, domain.Dollars(l.Unit))
			} else if id := pickedID(miss.Pick); id != 0 {
				line.ProductID = id
				row.Matched++
				row.Products = append(row.Products, names[id]+", your choice")
			} else {
				row.Products = append(row.Products, "")
			}
			row.save.Lines = append(row.save.Lines, line)
		}
	}
	plan.NewProducts = len(plan.products)
	return nil
}

// generatedSKU is a SKU AumKeeper made up (shortSKU), which says nothing about
// the product's code elsewhere.
var generatedSKU = regexp.MustCompile(`^SKU-[0-9A-Z]{8}$`)

func matchProducts(list []domain.Product) ([]shopifyorders.Product, map[int]string) {
	out, names := make([]shopifyorders.Product, 0, len(list)), map[int]string{}
	for _, p := range list {
		x := shopifyorders.Product{ID: p.ID, Names: []string{p.Name}, Codes: append([]string{p.SKU}, p.Barcodes...), Inactive: p.Status != domain.ProductStatusActive}
		names[p.ID] = p.Name
		if p.SKU != "" && !generatedSKU.MatchString(p.SKU) {
			x.OwnSKU = p.SKU
		}
		if v := strings.ToLower(p.Variant); v != "" && v != "default" && v != "default title" {
			// Shopify writes "Tray - Blue"; here Blue is the variant of Tray.
			x.Names = []string{p.Name + " " + p.Variant}
			if strings.Contains(strings.ToLower(p.Name), strings.ToLower(p.Variant)) {
				x.Names = append(x.Names, p.Name)
			} else {
				names[p.ID] += " - " + p.Variant
			}
		}
		if p.SKU != "" {
			names[p.ID] += " (" + p.SKU + ")"
		}
		out = append(out, x)
	}
	return out, names
}

// newProduct is the product a line of the file would add: its name, SKU and
// price, with no stock, so nothing is counted that nobody counted.
func newProduct(workspaceID int, l shopifyorders.Line, key string) (domain.Product, string) {
	p := domain.Product{WorkspaceID: workspaceID, Name: l.Name, SKU: strings.Join(strings.Fields(l.SKU), "-"), Price: domain.Dollars(l.Unit),
		Status: domain.ProductStatusActive, RequestKey: "shopify-order-" + shortKey(key)}
	if l.Barcode != "" && !strings.EqualFold(l.Barcode, p.SKU) {
		p.Barcodes = []string{l.Barcode}
	}
	check := p
	normalizeProduct(&check)
	if check.SKU == "" {
		check.SKU = "X"
	}
	if errs := validateProduct(check); errs != nil {
		return p, "This product can't be added from the file: " + errs.Error()
	}
	return p, ""
}

// Import saves what Plan would add. Sending the same file again, even at the
// same moment, adds nothing twice.
func (s *ImportedOrderService) Import(ctx context.Context, workspaceID int, kind string, src []byte, cur currency.Currency, choose ImportChoices, by domain.User) (ImportedPlan, ImportedResult, error) {
	var res ImportedResult
	plan, err := s.Plan(ctx, workspaceID, kind, src, cur, choose)
	if err != nil || plan.Problem || plan.Add == 0 {
		return plan, res, err
	}
	// Products first. Each has a key of its own, so one that was added by an
	// import that then failed is found again, not added again.
	ids := make([]int, len(plan.products))
	for i, p := range plan.products {
		made, err := s.Products.CreateProductAs(ctx, p.product, by)
		if errors.Is(err, ErrInvalidInput) || errors.Is(err, repository.ErrDuplicate) {
			res.ProductsLeft++ // its code is another product's pack, say: decided later
			continue
		}
		if err != nil {
			return plan, res, fmt.Errorf("add product of imported order: %w", err)
		}
		ids[i] = made.ID
		res.Products++
	}
	var save []repository.NewImportedOrder
	for _, r := range plan.Rows {
		if r.Outcome != ListAdd {
			continue
		}
		for i := range r.save.Lines {
			if id := r.save.Lines[i].ProductID; id < 0 {
				r.save.Lines[i].ProductID = ids[-id-1]
			}
		}
		save = append(save, r.save)
	}
	res.Orders, res.Customers, err = s.Repo.Add(ctx, workspaceID, plan.customers, save, by)
	res.Already = len(save) - res.Orders
	return plan, res, err
}

// importedListLimit is how many orders one list shows.
const importedListLimit = 200

// List returns the imported orders of one kind.
func (s *ImportedOrderService) List(ctx context.Context, workspaceID int, kind string, page int) ([]domain.ImportedOrder, bool, error) {
	if workspaceID <= 0 {
		return nil, false, ErrNoWorkspace
	}
	return s.Repo.List(ctx, workspaceID, kind, importedListLimit, importedListLimit*(min(max(page, 1), 10000)-1))
}

// Get returns one imported order, or repository.ErrNotFound.
func (s *ImportedOrderService) Get(ctx context.Context, workspaceID, id int) (domain.ImportedOrder, error) {
	if workspaceID <= 0 {
		return domain.ImportedOrder{}, ErrNoWorkspace
	}
	return s.Repo.Get(ctx, workspaceID, id)
}

// ImportedEditLine is one line as typed. Index is the line it changes, or -1
// for a new one. A quantity of 0 or "" takes the line off.
type ImportedEditLine struct {
	Index                              int
	Product, Quantity, Price, Discount string
}

// ImportedEdit is the edit form as typed.
type ImportedEdit struct {
	Version                 int
	Date, Notes, Customer   string // Customer "" keeps the one it has
	AddCustomer             bool   // add the customer named in the file
	Discount, Shipping, Tax string
	Lines                   []ImportedEditLine
}

// Edit changes a draft or past order. A problem with what was typed is a
// *FieldError and nothing is saved. removed is whether a private number was
// taken out of the notes.
func (s *ImportedOrderService) Edit(ctx context.Context, workspaceID, id int, in ImportedEdit) (removed bool, err error) {
	err = s.edit(ctx, workspaceID, id, in, &removed)
	return removed && err == nil, err
}

func (s *ImportedOrderService) edit(ctx context.Context, workspaceID, id int, in ImportedEdit, removed *bool) error {
	o, err := s.Get(ctx, workspaceID, id)
	if err != nil {
		return err
	}
	if o.State != domain.ImportedKept {
		return repository.ErrImportedClosed
	}
	if o.Version != in.Version {
		return repository.ErrEditConflict
	}
	before := o
	if o.Date, err = time.Parse(time.DateOnly, strings.TrimSpace(in.Date)); err != nil || o.Date.Year() < 2000 || o.Date.Year() > 2100 {
		return &FieldError{"date", "Enter the order's date."}
	}
	if o.Kind == domain.ImportedHistorical && o.Date.After(s.today(ctx)) {
		return &FieldError{"date", "A past order can't have a date in the future."}
	}
	o.Notes, *removed = dropPrivateLines(strings.ReplaceAll(in.Notes, "\r\n", "\n"))
	if len([]rune(o.Notes)) > 2000 {
		return &FieldError{"notes", "Keep the notes under 2000 characters."}
	}
	for _, m := range []struct {
		field, typed string
		to           *int64
	}{{"discount", in.Discount, &o.Discount}, {"shipping", in.Shipping, &o.Shipping}, {"tax", in.Tax, &o.Tax}} {
		if strings.TrimSpace(m.typed) == "" {
			*m.to = 0
			continue
		}
		c, ok := shopifyorders.Money(m.typed)
		if !ok || c > shopifyorders.MaxCents {
			return &FieldError{m.field, "Enter the " + m.field + " as an amount, such as 12.50."}
		}
		*m.to = c
	}

	if v := strings.TrimSpace(in.Customer); v != "" {
		list, err := s.Customers.ListCustomers(ctx, workspaceID)
		if err != nil {
			return err
		}
		have, _ := matchCustomers(list)
		if o.CustomerID = shopifyorders.NewCustomers(have).Named(v); o.CustomerID == 0 {
			return &FieldError{"customer", "No single customer matches " + v + ". Use their email or phone number."}
		}
	}

	var products *shopifyorders.Products
	o.Lines = nil
	for n, l := range in.Lines {
		field := fmt.Sprintf("line%d", n)
		var line domain.ImportedLine
		if l.Index >= 0 {
			if l.Index >= len(before.Lines) {
				return &FieldError{"form", "The lines changed since you opened this page. Open it again."}
			}
			line = before.Lines[l.Index]
		}
		product, quantity := strings.TrimSpace(l.Product), strings.TrimSpace(l.Quantity)
		if quantity == "" || quantity == "0" {
			if l.Index < 0 && product != "" {
				return &FieldError{field, "Enter how many of " + product + "."}
			}
			continue
		}
		if product != "" {
			if products == nil {
				list, err := s.Products.ListProducts(ctx, workspaceID)
				if err != nil {
					return err
				}
				have, _ := matchProducts(list)
				products = shopifyorders.NewProducts(have)
			}
			if line.ProductID = products.Named(product); line.ProductID == 0 {
				return &FieldError{field, "No single product matches " + product + ". Use its SKU or barcode."}
			}
			if line.Name == "" {
				line.Name = product
			}
		} else if l.Index < 0 {
			return &FieldError{field, "Enter the product of the new line."}
		}
		q := 0
		if len(quantity) <= 6 && strings.Trim(quantity, "0123456789") == "" {
			q = atoi(quantity)
		}
		if q < 1 || q > MaxOrderQuantity {
			return &FieldError{field, fmt.Sprintf("Quantities must be whole numbers between 1 and %d, without a comma.", MaxOrderQuantity)}
		}
		line.Quantity = q
		var ok bool
		if line.Unit, ok = shopifyorders.Money(l.Price); !ok {
			return &FieldError{field, "Enter the price of " + line.Name + ", such as 4.50."}
		}
		line.Discount = 0
		if strings.TrimSpace(l.Discount) != "" {
			if line.Discount, ok = shopifyorders.Money(l.Discount); !ok {
				return &FieldError{field, "Enter the discount on " + line.Name + " as an amount, such as 1.50."}
			}
		}
		if line.Unit > shopifyorders.MaxCents/int64(q) {
			return &FieldError{field, "The amount for " + line.Name + " is too large to be right."}
		}
		if line.Total() < 0 {
			return &FieldError{field, "The discount on " + line.Name + " is more than the line."}
		}
		o.Lines = append(o.Lines, line)
	}
	if len(o.Lines) == 0 {
		return &FieldError{"form", "Keep at least one product. To take the whole order off, use Discard."}
	}
	if len(o.Lines) > shopifyorders.MaxOrderLines+10 {
		return &FieldError{"form", "That is too many lines for one order."}
	}
	if o.Discount > o.Subtotal() {
		return &FieldError{"discount", "The discount can't be more than the products come to."}
	}
	// The total follows the parts once one of them changes. Until then the
	// file's own total stands, even where its parts didn't add up.
	if sameMoney(before, o) {
		o.Total = before.Total
	} else {
		o.Total = o.Sum()
	}
	var add *domain.Customer
	if in.AddCustomer && o.CustomerID == 0 {
		c, why := newCustomer(shopifyorders.Order{Name: o.Name, Company: o.Company, Email: o.Email, Phone: o.Phone}, currency.LocalFor(config.BusinessCountry(ctx)))
		if why != "" {
			return &FieldError{"customer", why}
		}
		add = &c
	}
	return s.Repo.Save(ctx, o, add)
}

func sameMoney(a, b domain.ImportedOrder) bool {
	if a.Discount != b.Discount || a.Shipping != b.Shipping || a.Tax != b.Tax || len(a.Lines) != len(b.Lines) {
		return false
	}
	for i := range a.Lines {
		if x, y := a.Lines[i], b.Lines[i]; x.Quantity != y.Quantity || x.Unit != y.Unit || x.Discount != y.Discount {
			return false
		}
	}
	return true
}

// ToConfirm is what still stops a draft from becoming an order, in words for
// the owner, or nil. Stock is checked when it is confirmed.
func ToConfirm(o domain.ImportedOrder, cur currency.Currency) []string {
	var out []string
	if o.CustomerID == 0 {
		out = append(out, "Choose the customer.")
	}
	if o.Unmatched == 1 {
		out = append(out, "Choose the product for 1 line.")
	} else if o.Unmatched > 1 {
		out = append(out, fmt.Sprintf("Choose the products for %d lines.", o.Unmatched))
	}
	if o.Shipping != 0 {
		out = append(out, "Orders can't hold a shipping charge yet, and this draft has one of "+cur.Cents(o.Shipping)+". Set it to 0 to confirm without it, or keep the draft.")
	}
	if o.Sum() != o.Total {
		out = append(out, fmt.Sprintf("Its parts come to %s, but the total from Shopify is %s. Correct a price, the discount or the tax.", cur.Cents(o.Sum()), cur.Cents(o.Total)))
	}
	return out
}

// Confirm places a draft as an order to be paid later, dated day.
func (s *ImportedOrderService) Confirm(ctx context.Context, workspaceID, id, version int, day string, by domain.User) (domain.Order, error) {
	d, err := s.Get(ctx, workspaceID, id)
	if err != nil {
		return domain.Order{}, err
	}
	when, err := time.Parse(time.DateOnly, day)
	if err != nil || when.Year() < 2000 {
		return domain.Order{}, &FieldError{"day", "Enter the date of the order."}
	}
	if today := s.today(ctx); when.After(today.AddDate(1, 0, 0)) {
		return domain.Order{}, &FieldError{"day", "This date is more than a year away. Check it."}
	}
	note := fmt.Sprintf("Shopify draft %s of %s.", d.Number, d.Date.Format("Jan 2, 2006"))
	if d.Notes != "" {
		note += "\n" + d.Notes
	}
	o, err := s.Repo.Confirm(ctx, workspaceID, id, version, when, note, by)
	switch {
	case errors.Is(err, domain.ErrFixedPrice):
		return o, &FieldError{"form", "The tax in this draft can't be worked out for its products. Correct the tax, then confirm it."}
	case errors.Is(err, repository.ErrNotFound):
		return o, &FieldError{"form", "Its customer or one of its products is no longer active. Make it active, or choose another."}
	case errors.Is(err, accounting.ErrPeriodClosed):
		return o, &FieldError{"day", "The books are closed for that date. Choose a later one."}
	case err != nil:
		return o, orderError(err)
	}
	return o, nil
}

// Discard takes an imported order off the lists.
func (s *ImportedOrderService) Discard(ctx context.Context, workspaceID, id, version int, by domain.User) error {
	if workspaceID <= 0 {
		return ErrNoWorkspace
	}
	return s.Repo.Discard(ctx, workspaceID, id, version, by)
}
