package services

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

type ProductService struct {
	repo repository.ProductRepository
	now  func() time.Time
	// currency is what imported amounts are read in; see InCurrency.
	currency currency.Currency
}

// InCurrency returns the service for a business in c: its product files are
// read in that currency (#1337). Without it they are read as US dollars.
func (s *ProductService) InCurrency(c currency.Currency) *ProductService {
	in := *s
	in.currency = c
	return &in
}

func NewProductService(repo repository.ProductRepository) *ProductService {
	return &ProductService{repo: repo, now: time.Now}
}

// MaxBarcodes caps the barcodes on one product or pack.
const MaxBarcodes = 10

// ProductErrors maps product form fields to messages.
type ProductErrors map[string]string

func (e ProductErrors) Error() string {
	for _, k := range []string{"form", "sku", "barcodes", "name"} {
		if m, ok := e[k]; ok {
			return m
		}
	}
	for _, m := range e {
		return m
	}
	return "the product is not valid"
}

// ErrPricesLocked is returned when someone who isn't an owner or admin
// tries to change prices, cost, packs or status.
var ErrPricesLocked = errors.New("only an owner or admin can change prices, cost, pack sizes or status")

// CodeTakenError says a SKU or barcode already belongs to another product.
type CodeTakenError struct {
	Code        string
	ProductID   int
	ProductName string
}

func (e *CodeTakenError) Error() string {
	if e.ProductName != "" {
		return fmt.Sprintf("%s is already used by %s.", e.Code, e.ProductName)
	}
	return fmt.Sprintf("A product with SKU %s already exists.", e.Code)
}

// normalizeCodes trims codes, drops blanks and repeats (in any case) and
// splits on commas or new lines.
func normalizeCodes(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, raw := range in {
		for _, c := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '\n' || r == '\r' || r == ' ' || r == '\t' }) {
			k := strings.ToUpper(c)
			if !seen[k] {
				seen[k] = true
				out = append(out, c)
			}
		}
	}
	return out
}

// normalizeProduct tidies a product's fields in place.
func normalizeProduct(p *domain.Product) {
	for _, v := range []*string{&p.Family, &p.Variant, &p.Manufacturer, &p.PartNumber} {
		*v = strings.Join(strings.Fields(*v), " ")
	}
	p.Name = strings.Join(strings.Fields(p.Name), " ")
	p.Brand = strings.Join(strings.Fields(p.Brand), " ")
	p.Description = strings.TrimSpace(p.Description)
	p.Category = strings.Join(strings.Fields(p.Category), " ")
	p.Unit = strings.TrimSpace(p.Unit)
	p.SKU = strings.ToUpper(strings.TrimSpace(p.SKU))
	p.Status = strings.ToLower(strings.TrimSpace(p.Status))
	p.Barcodes = normalizeCodes(p.Barcodes)
	if p.Unit == "" {
		p.Unit = "each"
	}
	p.Price = math.Round(p.Price*100) / 100
	p.Cost = math.Round(p.Cost*100) / 100
	if p.WholesalePrice != nil {
		v := math.Round(*p.WholesalePrice*100) / 100
		p.WholesalePrice = &v
	}
}

// validateProduct checks a normalized product's fields.
func validateProduct(p domain.Product) ProductErrors {
	errs := ProductErrors{}
	if (p.Family == "") != (p.Variant == "") {
		errs["master"] = "Enter both a family and a variant, or leave both blank."
	}
	if utf8.RuneCountInString(p.Family) > 120 || utf8.RuneCountInString(p.Variant) > 120 || utf8.RuneCountInString(p.Manufacturer) > 120 || utf8.RuneCountInString(p.PartNumber) > 80 {
		errs["master"] = "Use up to 120 characters per field and 80 for the part number."
	}
	if p.Name == "" {
		errs["name"] = "Enter the product's name."
	} else if utf8.RuneCountInString(p.Name) > 200 {
		errs["name"] = "Keep the name under 200 characters."
	}
	if strings.ContainsAny(p.SKU, " \t") {
		errs["sku"] = "A SKU can't contain spaces."
	} else if len(p.SKU) > 64 {
		errs["sku"] = "Keep the SKU under 64 characters."
	}
	if utf8.RuneCountInString(p.Brand) > 100 {
		errs["brand"] = "Keep the brand under 100 characters."
	}
	if utf8.RuneCountInString(p.Category) > 100 {
		errs["category"] = "Keep the category under 100 characters."
	}
	if len(p.Barcodes) > MaxBarcodes {
		errs["barcodes"] = fmt.Sprintf("A product can have up to %d barcodes.", MaxBarcodes)
	}
	for _, b := range p.Barcodes {
		if len(b) > 64 {
			errs["barcodes"] = "Each barcode must be under 64 characters."
		}
		if strings.EqualFold(b, p.SKU) {
			errs["barcodes"] = "The SKU already scans to this product, so it doesn't need adding as a barcode."
		}
	}
	if invalidAmount(p.Price) {
		errs["price"] = "Enter a price of zero or more."
	}
	if p.WholesalePrice != nil && invalidAmount(*p.WholesalePrice) {
		errs["wholesalePrice"] = "Enter a wholesale price of zero or more, or leave it blank."
	}
	if invalidAmount(p.Cost) {
		errs["cost"] = "Enter a cost of zero or more."
	}
	if p.StockQuantity < 0 {
		errs["stockQuantity"] = "Stock can't be below zero."
	}
	if p.ReorderLevel < 0 {
		errs["reorderLevel"] = "Enter a reorder level of zero or more."
	}
	if !domain.ValidProductStatus(p.Status) {
		errs["status"] = "Choose a status."
	}
	if len(errs) == 0 {
		return nil
	}
	return errs
}

// codeError turns a repository code clash into a CodeTakenError.
func codeError(err error, fallback string) error {
	if errors.Is(err, repository.ErrVariantTaken) {
		return ProductErrors{"master": "That variant already exists in this family. Choose another variant or open the existing product."}
	}
	var taken *repository.ErrCodeTaken
	if errors.As(err, &taken) {
		return &CodeTakenError{Code: taken.Code, ProductID: taken.ProductID, ProductName: taken.ProductName}
	}
	if errors.Is(err, repository.ErrDuplicate) {
		return &CodeTakenError{Code: fallback}
	}
	return err
}

// CreateProduct validates, normalises and stores a new product (as no one
// in particular). Validation errors wrap ErrInvalidInput.
func (s *ProductService) CreateProduct(ctx context.Context, p domain.Product) (domain.Product, error) {
	return s.CreateProductAs(ctx, p, domain.User{})
}

// CreateProductAs is CreateProduct recording who added it. Validation
// errors wrap ErrInvalidInput; a SKU or barcode in use is a
// *CodeTakenError (which also wraps ErrInvalidInput).
func (s *ProductService) CreateProductAs(ctx context.Context, p domain.Product, by domain.User) (domain.Product, error) {
	if p.WorkspaceID <= 0 {
		return domain.Product{}, ErrNoWorkspace
	}
	normalizeProduct(&p)
	if p.Status == "" {
		p.Status = domain.ProductStatusActive
	}
	if p.SKU == "" {
		p.SKU = generateSKU()
	}
	if p.MadeToOrder {
		// Nothing to count or reorder for a dish made when it is ordered.
		p.StockQuantity, p.ReorderLevel = 0, 0
	}
	if errs := validateProduct(p); errs != nil {
		return domain.Product{}, fmt.Errorf("%w: %w", ErrInvalidInput, errs)
	}
	created, err := s.repo.Create(ctx, p, by)
	if errors.Is(err, repository.ErrTaxCategory) {
		return domain.Product{}, fmt.Errorf("%w: %w", ErrInvalidInput, ProductErrors{"tax": taxCategoryGone})
	}
	if err != nil {
		err = codeError(err, p.SKU)
		var taken *CodeTakenError
		if errors.As(err, &taken) {
			return domain.Product{}, fmt.Errorf("%w: %w", ErrInvalidInput, taken)
		}
		return domain.Product{}, err
	}
	created.Barcodes = p.Barcodes
	return created, nil
}

// ListProducts returns a workspace's product catalog ordered by name.
func (s *ProductService) ListProducts(ctx context.Context, workspaceID int) ([]domain.Product, error) {
	if workspaceID <= 0 {
		return nil, ErrNoWorkspace
	}
	return s.repo.List(ctx, workspaceID)
}

// A catalog of up to SmallCatalog products is sent whole, as the products
// and New sale pages always did. A larger one is sent a page of ProductPage
// at a time, and the server searches it (#1391).
const (
	SmallCatalog = 300
	ProductPage  = 100
)

// SearchProducts returns one page of a workspace's catalog and how many
// products match in all. A page is at most SmallCatalog products.
func (s *ProductService) SearchProducts(ctx context.Context, workspaceID int, q repository.ProductQuery) ([]domain.Product, int, error) {
	if workspaceID <= 0 {
		return nil, 0, ErrNoWorkspace
	}
	if q.Limit <= 0 || q.Limit > SmallCatalog {
		q.Limit = ProductPage
	}
	if q.IDs != nil {
		q.Limit = len(q.IDs)
	}
	q.Offset = max(q.Offset, 0)
	// Postgres refuses text it can't store; nothing could match it.
	clean := func(s string) string { return strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "\uFFFD") }
	q.Text, q.Category, q.Family = clean(q.Text), clean(q.Category), clean(q.Family)
	return s.repo.Search(ctx, workspaceID, q)
}

// ProductTotals counts and values a workspace's whole catalog.
func (s *ProductService) ProductTotals(ctx context.Context, workspaceID int) (repository.ProductTotals, error) {
	if workspaceID <= 0 {
		return repository.ProductTotals{}, ErrNoWorkspace
	}
	return s.repo.Totals(ctx, workspaceID)
}

// ProductCategories lists a workspace's product categories in order; with
// forSale, those of active products.
func (s *ProductService) ProductCategories(ctx context.Context, workspaceID int, forSale bool) ([]string, error) {
	if workspaceID <= 0 {
		return nil, ErrNoWorkspace
	}
	return s.repo.Categories(ctx, workspaceID, forSale)
}

// GetProduct returns one product with its barcodes, packs and tiers.
func (s *ProductService) GetProduct(ctx context.Context, workspaceID, id int) (domain.Product, error) {
	if workspaceID <= 0 {
		return domain.Product{}, ErrNoWorkspace
	}
	p, err := s.repo.Get(ctx, workspaceID, id)
	if errors.Is(err, repository.ErrNotFound) {
		return domain.Product{}, ErrProductNotFound
	}
	return p, err
}

// LookupCode says which product (and pack) a SKU or barcode belongs to.
func (s *ProductService) LookupCode(ctx context.Context, workspaceID int, code string) (repository.CodeOwner, bool, error) {
	if workspaceID <= 0 {
		return repository.CodeOwner{}, false, ErrNoWorkspace
	}
	code = strings.TrimSpace(code)
	if code == "" || len(code) > 64 {
		return repository.CodeOwner{}, false, nil
	}
	return s.repo.Lookup(ctx, workspaceID, code)
}

// ScanCode is LookupCode for a code read by a scanner or camera, which may
// send a 12-digit UPC-A as the 13-digit EAN-13 with a leading 0, or the
// reverse. The code as read wins. Only the Count stock scan uses this: the
// checks for a code already in use stay exact, as saving does.
func (s *ProductService) ScanCode(ctx context.Context, workspaceID int, code string) (repository.CodeOwner, bool, error) {
	o, found, err := s.LookupCode(ctx, workspaceID, code)
	if err != nil || found {
		return o, found, err
	}
	if other := otherBarcodeForm(strings.TrimSpace(code)); other != "" {
		return s.LookupCode(ctx, workspaceID, other)
	}
	return o, false, nil
}

// otherBarcodeForm is the UPC-A or EAN-13 spelling of the same barcode, or
// "" when code is neither.
func otherBarcodeForm(code string) string {
	if strings.Trim(code, "0123456789") != "" {
		return ""
	}
	switch {
	case len(code) == 12:
		return "0" + code
	case len(code) == 13 && code[0] == '0':
		return code[1:]
	}
	return ""
}

func optMoney(cur currency.Currency, v *float64) string {
	if v == nil {
		return "same as retail"
	}
	return cur.Format(*v)
}

func statusLabel(key string) string {
	for _, s := range domain.ProductStatuses {
		if s.Key == key {
			return s.Label
		}
	}
	return key
}

// productChanges describes what changed from old to p, for the history.
func productChanges(old, p domain.Product) []string {
	var out []string
	cur := currency.For(old.Currency)
	str := func(label, a, b string) {
		if a != b {
			switch {
			case a == "":
				out = append(out, fmt.Sprintf("%s set to “%s”", label, b))
			case b == "":
				out = append(out, fmt.Sprintf("%s cleared (was “%s”)", label, a))
			default:
				out = append(out, fmt.Sprintf("%s “%s” → “%s”", label, a, b))
			}
		}
	}
	str("Name", old.Name, p.Name)
	str("SKU", old.SKU, p.SKU)
	str("Brand", old.Brand, p.Brand)
	str("Family", old.Family, p.Family)
	str("Variant", old.Variant, p.Variant)
	str("Manufacturer", old.Manufacturer, p.Manufacturer)
	str("Part number", old.PartNumber, p.PartNumber)
	if old.AttributeText() != p.AttributeText() {
		out = append(out, "Specifications changed")
	}
	str("Category", old.Category, p.Category)
	str("Unit", old.Unit, p.Unit)
	if old.Description != p.Description {
		out = append(out, "Description changed")
	}
	if domain.Cents(old.Price) != domain.Cents(p.Price) {
		out = append(out, fmt.Sprintf("Price %s → %s", cur.Format(old.Price), cur.Format(p.Price)))
	}
	if (old.WholesalePrice == nil) != (p.WholesalePrice == nil) ||
		(old.WholesalePrice != nil && domain.Cents(*old.WholesalePrice) != domain.Cents(*p.WholesalePrice)) {
		out = append(out, fmt.Sprintf("Wholesale price %s → %s", optMoney(cur, old.WholesalePrice), optMoney(cur, p.WholesalePrice)))
	}
	if domain.Cents(old.Cost) != domain.Cents(p.Cost) {
		out = append(out, fmt.Sprintf("Cost %s → %s", cur.Format(old.Cost), cur.Format(p.Cost)))
	}
	if old.TaxCategoryID != p.TaxCategoryID {
		out = append(out, fmt.Sprintf("Tax %s → %s", taxWords(old.Tax), taxWords(p.Tax)))
	}
	if old.ReorderLevel != p.ReorderLevel {
		out = append(out, fmt.Sprintf("Reorder level %d → %d", old.ReorderLevel, p.ReorderLevel))
	}
	if old.MadeToOrder != p.MadeToOrder {
		if p.MadeToOrder {
			out = append(out, "Made to order: stock is no longer tracked")
		} else {
			out = append(out, "Stock is tracked again")
		}
	}
	if old.Status != p.Status {
		out = append(out, fmt.Sprintf("Status %s → %s", statusLabel(old.Status), statusLabel(p.Status)))
	}
	if strings.Join(old.Barcodes, ",") != strings.Join(p.Barcodes, ",") {
		out = append(out, "Barcodes changed to "+orNone(strings.Join(p.Barcodes, ", ")))
	}
	return out
}

func taxWords(t *domain.LineTax) string {
	if t == nil {
		return "standard rate"
	}
	return fmt.Sprintf("“%s” (%s)", t.Category, t.Treatment())
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

const taxCategoryGone = "That tax category is no longer offered. Choose another."

// ProductEdit is the editable part of a product.
type ProductEdit struct {
	Master                                                *domain.ProductMaster
	SKU, Name, Brand, Description, Category, Unit, Status string
	Barcodes                                              []string
	Price, Cost                                           float64
	WholesalePrice                                        *float64
	// Tax is the tax category chosen, with ID 0 for the business's standard
	// rate; nil leaves the product as it is (#1536).
	Tax          *domain.TaxCategory
	ReorderLevel int
	// MadeToOrder sells the product without tracking stock (#1158).
	MadeToOrder bool
}

// PrepareEdit applies e to old: the normalized, validated product and the
// history lines for what changed. It saves nothing and checks no
// permission, for a caller that writes inside its own transaction.
// ProductErrors for bad fields.
func PrepareEdit(old domain.Product, e ProductEdit) (domain.Product, []string, error) {
	p := old
	if e.Master != nil {
		p.ProductMaster = *e.Master
	}
	p.SKU, p.Name, p.Brand, p.Description, p.Category, p.Unit = e.SKU, e.Name, e.Brand, e.Description, e.Category, e.Unit
	p.Status, p.Barcodes, p.Price, p.Cost, p.WholesalePrice, p.ReorderLevel = e.Status, e.Barcodes, e.Price, e.Cost, e.WholesalePrice, e.ReorderLevel
	p.MadeToOrder = e.MadeToOrder
	if e.Tax != nil && e.Tax.ID != old.TaxCategoryID {
		p.TaxCategoryID, p.Tax = e.Tax.ID, nil
		if e.Tax.ID != 0 {
			tax := e.Tax.Tax()
			p.Tax = &tax
		}
	}
	normalizeProduct(&p)
	if p.SKU == "" {
		p.SKU = old.SKU
	}
	if errs := validateProduct(p); errs != nil {
		return domain.Product{}, nil, errs
	}
	return p, productChanges(old, p), nil
}

// UpdateProduct saves changes to a product loaded at version (its
// UpdatedAt). Only owners and admins (canPrice) may change prices, cost
// or status: ErrPricesLocked. ErrEditConflict when someone else saved it
// first; ProductErrors for bad fields; *CodeTakenError.
func (s *ProductService) UpdateProduct(ctx context.Context, workspaceID, id int, e ProductEdit, version time.Time, by domain.User, canPrice bool) (domain.Product, error) {
	old, err := s.GetProduct(ctx, workspaceID, id)
	if err != nil {
		return domain.Product{}, err
	}
	p, changes, err := PrepareEdit(old, e)
	if err != nil {
		return domain.Product{}, err
	}
	if !canPrice {
		cur := currency.For(old.Currency)
		changed := domain.Cents(p.Price) != domain.Cents(old.Price) || domain.Cents(p.Cost) != domain.Cents(old.Cost) ||
			optMoney(cur, p.WholesalePrice) != optMoney(cur, old.WholesalePrice) || p.Status != old.Status || p.TaxCategoryID != old.TaxCategoryID || p.MadeToOrder != old.MadeToOrder
		if changed {
			return domain.Product{}, ErrPricesLocked
		}
	}
	if len(changes) == 0 {
		return old, nil
	}
	saved, err := s.repo.Update(ctx, p, version, by, changes)
	switch {
	case errors.Is(err, repository.ErrEditConflict):
		return domain.Product{}, ErrEditConflict
	case errors.Is(err, repository.ErrNotFound):
		return domain.Product{}, ErrProductNotFound
	case errors.Is(err, repository.ErrTaxCategory):
		return domain.Product{}, ProductErrors{"tax": taxCategoryGone}
	case err != nil:
		return domain.Product{}, codeError(err, p.SKU)
	}
	return saved, nil
}

// ErrEditConflict means someone else saved the product after it was
// opened; reload and make the change again.
var ErrEditConflict = errors.New("someone else changed this record while you were editing it")

// PackInput is a pack size as entered.
type PackInput struct {
	ID             int
	Name           string
	Units          int
	Price          float64
	WholesalePrice *float64
	SKU            string
	Barcodes       []string
	Active         bool
}

// SavePack adds or changes a pack size (owners and admins). ProductErrors
// for bad fields; *CodeTakenError.
func (s *ProductService) SavePack(ctx context.Context, workspaceID, productID int, in PackInput, by domain.User, canPrice bool) (domain.Pack, error) {
	if workspaceID <= 0 {
		return domain.Pack{}, ErrNoWorkspace
	}
	if !canPrice {
		return domain.Pack{}, ErrPricesLocked
	}
	p, err := s.GetProduct(ctx, workspaceID, productID)
	if err != nil {
		return domain.Pack{}, err
	}
	pk := domain.Pack{
		ID: in.ID, Name: strings.Join(strings.Fields(in.Name), " "), Units: in.Units,
		Price: math.Round(in.Price*100) / 100, SKU: strings.ToUpper(strings.TrimSpace(in.SKU)),
		Barcodes: normalizeCodes(in.Barcodes), Active: in.Active,
	}
	if in.WholesalePrice != nil {
		v := math.Round(*in.WholesalePrice*100) / 100
		pk.WholesalePrice = &v
	}
	errs := ProductErrors{}
	if pk.Units < 2 || pk.Units > 100000 {
		errs["units"] = "A pack holds 2 or more units."
	}
	if pk.Name == "" {
		pk.Name = fmt.Sprintf("Pack of %d", pk.Units)
	}
	if utf8.RuneCountInString(pk.Name) > 60 {
		errs["packName"] = "Keep the pack name under 60 characters."
	}
	if invalidAmount(pk.Price) {
		errs["packPrice"] = "Enter the pack's price."
	}
	if pk.WholesalePrice != nil && invalidAmount(*pk.WholesalePrice) {
		errs["packWholesale"] = "Enter a wholesale price of zero or more, or leave it blank."
	}
	if strings.ContainsAny(pk.SKU, " \t") || len(pk.SKU) > 64 {
		errs["packSku"] = "A SKU can't contain spaces and must be under 64 characters."
	}
	if len(pk.Barcodes) > MaxBarcodes {
		errs["packBarcodes"] = fmt.Sprintf("A pack can have up to %d barcodes.", MaxBarcodes)
	}
	if len(errs) > 0 {
		return domain.Pack{}, errs
	}
	cur := currency.For(p.Currency)
	var summary string
	if pk.ID == 0 {
		summary = fmt.Sprintf("Added %s (%d %s) at %s", pk.Name, pk.Units, p.Unit, cur.Format(pk.Price))
	} else {
		var before *domain.Pack
		for i := range p.Packs {
			if p.Packs[i].ID == pk.ID {
				before = &p.Packs[i]
			}
		}
		if before == nil {
			return domain.Pack{}, ErrProductNotFound
		}
		var parts []string
		if before.Name != pk.Name || before.Units != pk.Units {
			parts = append(parts, fmt.Sprintf("now %s (%d)", pk.Name, pk.Units))
		}
		if domain.Cents(before.Price) != domain.Cents(pk.Price) {
			parts = append(parts, fmt.Sprintf("price %s → %s", cur.Format(before.Price), cur.Format(pk.Price)))
		}
		if optMoney(cur, before.WholesalePrice) != optMoney(cur, pk.WholesalePrice) {
			parts = append(parts, fmt.Sprintf("wholesale %s → %s", optMoney(cur, before.WholesalePrice), optMoney(cur, pk.WholesalePrice)))
		}
		if before.Active != pk.Active {
			parts = append(parts, map[bool]string{true: "back on sale", false: "taken off sale"}[pk.Active])
		}
		if before.SKU != pk.SKU || strings.Join(before.Barcodes, ",") != strings.Join(pk.Barcodes, ",") {
			parts = append(parts, "codes changed")
		}
		if len(parts) == 0 {
			return *before, nil
		}
		summary = "Changed " + before.Name + ": " + strings.Join(parts, ", ")
	}
	saved, err := s.repo.SavePack(ctx, workspaceID, productID, pk, by, summary)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return domain.Pack{}, ErrProductNotFound
	case errors.Is(err, repository.ErrDuplicate):
		return domain.Pack{}, ProductErrors{"units": fmt.Sprintf("There's already a pack of %d.", pk.Units)}
	case err != nil:
		return domain.Pack{}, codeError(err, pk.SKU)
	}
	saved.SKU, saved.Barcodes = pk.SKU, pk.Barcodes
	return saved, nil
}

// DeletePack removes a pack size (owners and admins).
func (s *ProductService) DeletePack(ctx context.Context, workspaceID, productID, packID int, by domain.User, canPrice bool) error {
	if !canPrice {
		return ErrPricesLocked
	}
	p, err := s.GetProduct(ctx, workspaceID, productID)
	if err != nil {
		return err
	}
	name := ""
	for _, pk := range p.Packs {
		if pk.ID == packID {
			name = pk.Name
		}
	}
	if name == "" {
		return ErrProductNotFound
	}
	err = s.repo.DeletePack(ctx, workspaceID, productID, packID, by, "Removed "+name)
	if errors.Is(err, repository.ErrNotFound) {
		return ErrProductNotFound
	}
	return err
}

// ParseTiers reads quantity prices as typed, one per line or comma:
// "10+ 11.50", "24: 10", "10 = 11.50". Blank means none.
func ParseTiers(s string) ([]domain.PriceTier, error) {
	var out []domain.PriceTier
	for _, line := range strings.FieldsFunc(s, func(r rune) bool { return r == '\n' || r == ',' || r == ';' }) {
		line = strings.NewReplacer("+", " ", ":", " ", "=", " ", "$", " ", "@", " ").Replace(line)
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if len(f) != 2 {
			return nil, fmt.Errorf("write each price as quantity and price, such as 10+ 11.50")
		}
		q, err1 := strconv.Atoi(f[0])
		v, err2 := strconv.ParseFloat(f[1], 64)
		if err1 != nil || err2 != nil {
			return nil, fmt.Errorf("write each price as quantity and price, such as 10+ 11.50")
		}
		out = append(out, domain.PriceTier{MinQty: q, Price: v})
	}
	return out, nil
}

var tierBreak = regexp.MustCompile(`[\n;]|,(?:\s|$)`)

// ParseTiersIn reads quantity prices for a business in c. In US dollars it is
// ParseTiers. In any other currency the price may have the currency's mark
// and commas ("10+ Rs 1,250"), so only a comma before a space or at the end
// starts another price. A price that can't be read is a *currency.InputError.
func ParseTiersIn(c currency.Currency, s string) ([]domain.PriceTier, error) {
	if c.UsesUSReaders() {
		return ParseTiers(s)
	}
	var plain []string
	for _, line := range tierBreak.Split(s, -1) {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		end := strings.IndexFunc(line, func(r rune) bool { return r < '0' || r > '9' })
		if end <= 0 {
			return nil, errors.New("write each price as quantity and price, such as 10+ 11.50")
		}
		price, err := c.PlainTyped(strings.TrimLeft(line[end:], "+:=@ \t"))
		if err != nil {
			return nil, err
		}
		plain = append(plain, line[:end]+" "+price)
	}
	return ParseTiers(strings.Join(plain, "\n"))
}

// FormatTiers writes tiers the way ParseTiers reads them.
func FormatTiers(tiers []domain.PriceTier) string {
	var b strings.Builder
	for i, t := range tiers {
		if i > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "%d+ %s", t.MinQty, strconv.FormatFloat(t.Price, 'f', 2, 64))
	}
	return b.String()
}

// SetTiers replaces the quantity prices of a product (packID 0) or one of
// its packs (owners and admins). Each must be below the regular price.
func (s *ProductService) SetTiers(ctx context.Context, workspaceID, productID, packID int, tiers []domain.PriceTier, by domain.User, canPrice bool) error {
	if !canPrice {
		return ErrPricesLocked
	}
	p, err := s.GetProduct(ctx, workspaceID, productID)
	if err != nil {
		return err
	}
	cur := currency.For(p.Currency)
	regular, name := p.Price, "single "+p.Unit
	if packID != 0 {
		found := false
		for _, pk := range p.Packs {
			if pk.ID == packID {
				regular, name, found = pk.Price, pk.Name, true
			}
		}
		if !found {
			return ErrProductNotFound
		}
	}
	sort.Slice(tiers, func(i, j int) bool { return tiers[i].MinQty < tiers[j].MinQty })
	var parts []string
	for i, t := range tiers {
		t.Price = math.Round(t.Price*100) / 100
		tiers[i] = t
		switch {
		case t.MinQty < 2 || t.MinQty > 100000:
			return ProductErrors{"tiers": "Quantity prices start at 2 or more."}
		case i > 0 && tiers[i-1].MinQty == t.MinQty:
			return ProductErrors{"tiers": fmt.Sprintf("%d+ is listed twice.", t.MinQty)}
		case invalidAmount(t.Price) || domain.Cents(t.Price) >= domain.Cents(regular):
			return ProductErrors{"tiers": fmt.Sprintf("The %d+ price must be below the regular price of %s.", t.MinQty, cur.Format(regular))}
		case i > 0 && domain.Cents(t.Price) >= domain.Cents(tiers[i-1].Price):
			return ProductErrors{"tiers": "Each larger quantity should have a lower price."}
		}
		parts = append(parts, fmt.Sprintf("%d+ %s", t.MinQty, cur.Format(t.Price)))
	}
	if len(tiers) > 10 {
		return ProductErrors{"tiers": "Up to 10 quantity prices."}
	}
	summary := "Quantity prices for " + name + ": " + orNone(strings.Join(parts, ", "))
	err = s.repo.SetTiers(ctx, workspaceID, productID, packID, tiers, by, summary)
	if errors.Is(err, repository.ErrNotFound) {
		return ErrProductNotFound
	}
	return err
}

// StockChange is a stock adjustment as entered: Quantity received,
// removed, or counted (the new total), with a reason from
// domain.StockReasons.
type StockChange struct {
	Reason   string
	Quantity int
	Note     string
	// Key is the form's one-time key, so that a repeated submit is applied
	// once; "" means none.
	Key string
	// Version is the product's UpdatedAt when the form was shown. A count
	// or correction with a Key is refused if the product changed since, as
	// the total typed may include units sold meanwhile. Zero means unknown.
	Version time.Time
}

// AdjustStock records a stock change (anyone on the team). A count sets
// the total; other reasons add or remove Quantity. ProductErrors for bad
// input, including taking out more than is on hand.
func (s *ProductService) AdjustStock(ctx context.Context, workspaceID, productID int, c StockChange, by domain.User) (domain.StockMovement, error) {
	if workspaceID <= 0 {
		return domain.StockMovement{}, ErrNoWorkspace
	}
	idx := slices.IndexFunc(domain.StockReasons, func(r struct {
		Key, Label string
		Sign       int
	}) bool {
		return r.Key == c.Reason
	})
	if idx < 0 {
		return domain.StockMovement{}, ProductErrors{"reason": "Choose why the stock is changing."}
	}
	sign := domain.StockReasons[idx].Sign
	note := strings.TrimSpace(c.Note)
	if utf8.RuneCountInString(note) > 500 {
		return domain.StockMovement{}, ProductErrors{"note": "Keep the note under 500 characters."}
	}
	if c.Quantity < 0 || c.Quantity > 10_000_000 || (sign != 0 && c.Quantity == 0) {
		return domain.StockMovement{}, ProductErrors{"quantity": "Enter how many, as a whole number."}
	}
	if c.Reason == domain.StockCorrection && note == "" {
		return domain.StockMovement{}, ProductErrors{"note": "Say what the correction is for."}
	}
	var m domain.StockMovement
	var err error
	switch {
	case sign == 0 && c.Key != "":
		m, err = s.repo.SetStockOnce(ctx, workspaceID, productID, c.Quantity, c.Key, c.Version, c.Reason, note, by)
	case sign == 0:
		total := c.Quantity
		m, err = s.repo.AdjustStock(ctx, workspaceID, productID, 0, &total, c.Reason, note, by)
	case c.Key != "":
		m, err = s.repo.AdjustStockOnce(ctx, workspaceID, productID, sign*c.Quantity, c.Key, c.Reason, note, by)
	default:
		m, err = s.repo.AdjustStock(ctx, workspaceID, productID, sign*c.Quantity, nil, c.Reason, note, by)
	}
	var below *repository.ErrStockBelowZero
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return domain.StockMovement{}, ErrProductNotFound
	case errors.Is(err, repository.ErrStockNotTracked):
		return domain.StockMovement{}, ProductErrors{"form": "This product is made to order, so its stock is not tracked."}
	case errors.As(err, &below):
		return domain.StockMovement{}, ProductErrors{"quantity": fmt.Sprintf("Only %d on hand, so you can't take out %d.", below.Available, c.Quantity)}
	}
	return m, err
}

// ProductActivity is a product's stock history, change log and sales.
type ProductActivity struct {
	Movements []domain.StockMovement
	Events    []domain.ProductEvent
	Last30    domain.ProductSales
	Last90    domain.ProductSales
}

// Activity loads a product's recent history and sales.
func (s *ProductService) Activity(ctx context.Context, workspaceID int, p domain.Product, loc *time.Location) (ProductActivity, error) {
	var a ProductActivity
	var err error
	if a.Movements, err = s.repo.Movements(ctx, workspaceID, p.ID, 50); err != nil {
		return a, err
	}
	if a.Events, err = s.repo.Events(ctx, workspaceID, p.ID, 50); err != nil {
		return a, err
	}
	if loc == nil {
		loc = time.UTC
	}
	y, m, d := s.now().In(loc).Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	for _, w := range []struct {
		days int
		into *domain.ProductSales
	}{{30, &a.Last30}, {90, &a.Last90}} {
		sales, err := s.repo.Sales(ctx, workspaceID, p.ID, today.AddDate(0, 0, -(w.days-1)))
		if err != nil {
			return a, err
		}
		sales.Days = w.days
		*w.into = sales
	}
	return a, nil
}

// NUMERIC(12,2) holds at most 10 digits before the decimal point.
const maxAmount = 9_999_999_999.99

func invalidAmount(v float64) bool {
	return math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > maxAmount
}

// Simple generator, same approach as generateEmployeeCode.
func generateSKU() string {
	return shortSKU(rand.Uint64())
}

// SetSoldOut takes a made-to-order product off sale for now, or puts it back.
func (s *ProductService) SetSoldOut(ctx context.Context, workspaceID, id int, soldOut bool, by domain.User) error {
	if workspaceID <= 0 {
		return ErrNoWorkspace
	}
	err := s.repo.SetSoldOut(ctx, workspaceID, id, soldOut, by)
	if errors.Is(err, repository.ErrNotFound) {
		return ErrProductNotFound
	}
	return err
}
