package services

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-pdf/fpdf"
	"golang.org/x/image/draw"

	"aumkeeper/internal/brand"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/repository"
)

// Catalog limits.
const (
	maxCatalogProducts   = 500
	catalogImageSide     = 600      // pixels; pictures are shrunk for the PDF
	maxCatalogEmailBytes = 15 << 20 // most email services take 20-25 MB
	CatalogEmailsPerHour = 30       // per workspace
)

// SendLimiter counts catalog emails per workspace. In production it is the
// rate limiter backed by the shared database store, so every app machine
// counts against the same limit; Allow reports whether one more send fits.
type SendLimiter interface {
	Allow(key string) bool
}

var (
	ErrCatalogEmpty     = errors.New("no products match, so there is nothing to put in the catalog")
	ErrCatalogTooLarge  = errors.New("the catalog is too large to email; download it instead, or pick one category")
	ErrNoCustomerEmail  = errors.New("this customer has no email address; add one on their profile first")
	ErrCustomerInactive = errors.New("this customer is inactive")
	ErrCatalogRateLimit = errors.New("too many catalogs sent in the last hour; please try again later")
	ErrCatalogMailOff   = errors.New("email is not set up on this server")
)

// CatalogOptions choose what goes in a catalog.
type CatalogOptions struct {
	Category  string // empty: every category
	ShowStock bool   // print stock on hand
	// IncludeOutOfStock keeps products with no stock.
	IncludeOutOfStock bool
	// Locale is the business's, from its workspace: it sets the currency
	// prices are printed in and the paper size.
	Locale currency.Locale
}

// CatalogService builds product catalogs as PDFs and emails them.
type CatalogService struct {
	products  repository.ProductRepository
	customers *CustomerService
	mailer    mail.Mailer
	loc       *time.Location
	now       func() time.Time

	// Limit, when set, is the shared per-workspace send limit. Without it
	// sends are counted in this machine's memory only (tests, local runs).
	Limit SendLimiter

	mu   sync.Mutex
	sent map[int][]time.Time // workspace -> recent send times
}

func NewCatalogService(products repository.ProductRepository, customers *CustomerService, mailer mail.Mailer, loc *time.Location) *CatalogService {
	if loc == nil {
		loc = time.UTC
	}
	return &CatalogService{products: products, customers: customers, mailer: mailer, loc: loc, now: time.Now, sent: map[int][]time.Time{}}
}

// Catalog is a generated PDF.
type Catalog struct {
	PDF      []byte
	Products int
	FileName string // e.g. "rivera-coffee-catalog-2026-12-08.pdf"
}

// Build makes a PDF catalog of the workspace's active products.
func (s *CatalogService) Build(ctx context.Context, workspaceID int, business string, opts CatalogOptions) (Catalog, error) {
	if workspaceID <= 0 {
		return Catalog{}, ErrNoWorkspace
	}
	all, err := s.products.List(ctx, workspaceID)
	if err != nil {
		return Catalog{}, err
	}
	var items []domain.Product
	for _, p := range all {
		if p.Status != domain.ProductStatusActive {
			continue
		}
		if opts.Category != "" && !strings.EqualFold(strings.TrimSpace(p.Category), strings.TrimSpace(opts.Category)) {
			continue
		}
		if !opts.IncludeOutOfStock && p.StockQuantity <= 0 {
			continue
		}
		items = append(items, p)
		if len(items) == maxCatalogProducts {
			break
		}
	}
	if len(items) == 0 {
		return Catalog{}, ErrCatalogEmpty
	}

	pictures := map[int][]byte{}
	for _, p := range items {
		if p.ImageUpdatedAt == nil {
			continue
		}
		img, err := s.products.Image(ctx, workspaceID, p.ID)
		if err != nil {
			continue // a missing picture should not stop the catalog
		}
		if small, err := shrinkJPEG(img.Data, catalogImageSide); err == nil {
			pictures[p.ID] = small
		}
	}

	today := s.now().In(s.loc)
	pdf, err := renderCatalog(business, opts, items, pictures, today)
	if err != nil {
		return Catalog{}, err
	}
	return Catalog{
		PDF:      pdf,
		Products: len(items),
		FileName: fileSlug(business) + "-catalog-" + today.Format("2006-01-02") + ".pdf",
	}, nil
}

// SendRequest is who gets a catalog and what it says.
type SendRequest struct {
	WorkspaceID int
	Business    string // the workspace's name
	ReplyTo     string // the sender's own email, for replies
	CustomerID  int
	Message     string // optional note from the sender
	Options     CatalogOptions
}

// Send builds a catalog and emails it to one of the workspace's customers.
// It returns the customer it was sent to.
func (s *CatalogService) Send(ctx context.Context, req SendRequest) (domain.Customer, Catalog, error) {
	if s.mailer == nil {
		return domain.Customer{}, Catalog{}, ErrCatalogMailOff
	}
	c, err := s.customers.GetCustomer(ctx, req.WorkspaceID, req.CustomerID)
	if err != nil {
		return domain.Customer{}, Catalog{}, err
	}
	if c.Status == domain.CustomerInactive {
		return c, Catalog{}, ErrCustomerInactive
	}
	if c.Email == "" {
		return c, Catalog{}, ErrNoCustomerEmail
	}
	if !s.allow(req.WorkspaceID) {
		return c, Catalog{}, ErrCatalogRateLimit
	}

	cat, err := s.Build(ctx, req.WorkspaceID, req.Business, req.Options)
	if err != nil {
		return c, Catalog{}, err
	}
	if len(cat.PDF) > maxCatalogEmailBytes {
		return c, cat, ErrCatalogTooLarge
	}

	business := oneLine(req.Business, 80)
	if business == "" {
		business = "Our"
	}
	greeting := "Hello"
	if c.FirstName != "" {
		greeting = "Hi " + c.FirstName
	}
	var body strings.Builder
	fmt.Fprintf(&body, "%s,\n\n", greeting)
	if note := strings.TrimSpace(req.Message); note != "" {
		body.WriteString(note + "\n\n")
	}
	fmt.Fprintf(&body, "Attached is our product catalog with %d %s and current prices.\n", cat.Products, plural(cat.Products, "product", "products"))
	if req.ReplyTo != "" {
		body.WriteString("Just reply to this email to place an order or ask a question.\n")
	}
	fmt.Fprintf(&body, "\n%s\n", business)

	err = s.mailer.Send(ctx, mail.Message{
		To:       c.Email,
		Subject:  business + " product catalog",
		Body:     body.String(),
		FromName: business + " via AumKeeper",
		ReplyTo:  req.ReplyTo,
		Attachments: []mail.Attachment{{
			Name: cat.FileName, ContentType: "application/pdf", Data: cat.PDF,
		}},
	})
	if errors.Is(err, mail.ErrNotConfigured) {
		return c, cat, ErrCatalogMailOff
	}
	return c, cat, err
}

// allow records a send for the workspace unless it has hit the hourly
// limit. The limit keeps a compromised or careless account from using
// AumKeeper to send bulk mail.
func (s *CatalogService) allow(workspaceID int) bool {
	if s.Limit != nil {
		return s.Limit.Allow(strconv.Itoa(workspaceID))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cutoff := s.now().Add(-time.Hour)
	recent := s.sent[workspaceID][:0]
	for _, t := range s.sent[workspaceID] {
		if t.After(cutoff) {
			recent = append(recent, t)
		}
	}
	if len(recent) >= CatalogEmailsPerHour {
		s.sent[workspaceID] = recent
		return false
	}
	s.sent[workspaceID] = append(recent, s.now())
	return true
}

// shrinkJPEG makes a JPEG of a stored picture no larger than side pixels
// on its longest edge (for PDFs and thumbnails). GIF, PNG and WebP become
// JPEG on a white background.
func shrinkJPEG(data []byte, side int) ([]byte, error) {
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil, errors.New("empty image")
	}
	scale := float64(side) / float64(max(w, h))
	if scale > 1 {
		scale = 1
	}
	dw, dh := max(1, int(float64(w)*scale)), max(1, int(float64(h)*scale))
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	draw.Draw(dst, dst.Bounds(), image.White, image.Point{}, draw.Src) // flatten transparency
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, b, draw.Over, nil)
	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: 80}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// renderCatalog lays out the products two per row, three rows per page.
func renderCatalog(business string, opts CatalogOptions, items []domain.Product, pictures map[int][]byte, today time.Time) ([]byte, error) {
	pdf := fpdf.New("P", "mm", paperSize(opts.Locale.Country), "")
	cur := currency.For(opts.Locale.Currency)
	tr := pdf.UnicodeTranslatorFromDescriptor("") // UTF-8 -> the core fonts' encoding
	const (
		margin = 14.0
		gap    = 8.0
		cols   = 2
		rows   = 3
		header = 24.0
	)
	pageW, pageH := pdf.GetPageSize()
	cardW := (pageW - 2*margin - gap*(cols-1)) / cols
	cardH := (pageH - margin - header - documentContentMargin - gap*(rows-1)) / rows
	// Allow room for the product name, SKU, three description lines and price.
	picH := cardH - 44

	title := oneLine(business, 80)
	if title == "" {
		title = "Product Catalog"
	}
	subtitle := "Product catalog"
	if opts.Category != "" {
		subtitle += " - " + oneLine(opts.Category, 60)
	}
	subtitle += " - " + today.Format("January 2, 2006")

	pdf.SetTitle(title+" product catalog", true)
	pdf.SetCreator("AumKeeper", true)
	pdf.SetAutoPageBreak(false, 0)
	pdf.AliasNbPages("{nb}")
	pdf.SetFooterFuncLpi(func(lastPage bool) {
		priceNote := "Prices as of " + today.Format("Jan 2, 2006") + " and subject to change."
		drawDocumentFooter(pdf, margin, priceNote, fmt.Sprintf("Page %d of {nb}", pdf.PageNo()), lastPage)
	})

	newPage := func() {
		pdf.AddPage()
		setFillColor(pdf, brand.Brand)
		pdf.Rect(0, 0, pageW, 2.5, "F")
		pdf.SetXY(margin, margin)
		pdf.SetFont("Helvetica", "B", 20)
		setTextColor(pdf, brand.Text)
		pdf.CellFormat(0, 9, tr(title), "", 1, "L", false, 0, "")
		pdf.SetX(margin)
		pdf.SetFont("Helvetica", "", 10)
		setTextColor(pdf, brand.TextMuted)
		line := subtitle
		if cur.Code != currency.DefaultCode && pdf.PageNo() == 1 {
			line += " - prices in " + cur.Code
		}
		pdf.CellFormat(0, 6, tr(line), "", 1, "L", false, 0, "")
	}

	for i, p := range items {
		slot := i % (cols * rows)
		if slot == 0 {
			newPage()
		}
		x := margin + float64(slot%cols)*(cardW+gap)
		y := margin + header + float64(slot/cols)*(cardH+gap)

		// Card
		setDrawColor(pdf, brand.Line)
		setFillColor(pdf, brand.Bg)
		pdf.RoundedRect(x, y, cardW, cardH, 3, "1234", "D")

		// Picture area
		setFillColor(pdf, brand.Bg2)
		pdf.RoundedRect(x+3, y+3, cardW-6, picH, 2, "1234", "F")
		if data, ok := pictures[p.ID]; ok {
			name := fmt.Sprintf("p%d", p.ID)
			info := pdf.RegisterImageOptionsReader(name, fpdf.ImageOptions{ImageType: "JPG"}, bytes.NewReader(data))
			if info != nil && pdf.Ok() {
				iw, ih := info.Width(), info.Height()
				bw, bh := cardW-6, picH
				s := min(bw/iw, bh/ih)
				dw, dh := iw*s, ih*s
				pdf.ImageOptions(name, x+3+(bw-dw)/2, y+3+(bh-dh)/2, dw, dh, false, fpdf.ImageOptions{ImageType: "JPG"}, 0, "")
			}
		} else {
			pdf.SetFont("Helvetica", "B", 28)
			setTextColor(pdf, brand.TextMuted)
			pdf.SetXY(x+3, y+3+picH/2-6)
			pdf.CellFormat(cardW-6, 12, tr(strings.ToUpper(firstRune(p.Name))), "", 0, "C", false, 0, "")
		}

		// Text
		tx, tw := x+5, cardW-10
		ty := y + 3 + picH + 4
		pdf.SetXY(tx, ty)
		pdf.SetFont("Helvetica", "B", 11.5)
		setTextColor(pdf, brand.Text)
		pdf.CellFormat(tw, 6, tr(fit(pdf, tr(oneLine(p.Name, 200)), tw)), "", 1, "L", false, 0, "")

		pdf.SetX(tx)
		pdf.SetFont("Helvetica", "", 8.5)
		setTextColor(pdf, brand.TextMuted)
		meta := "SKU " + oneLine(p.SKU, 64)
		if c := oneLine(p.Category, 60); c != "" {
			meta += "  |  " + c
		}
		pdf.CellFormat(tw, 5, fit(pdf, tr(meta), tw), "", 1, "L", false, 0, "")

		if d := strings.TrimSpace(p.Description); d != "" {
			pdf.SetX(tx)
			pdf.SetFont("Helvetica", "", 9)
			setTextColor(pdf, brand.TextMuted)
			lines := pdf.SplitText(tr(strings.Join(strings.Fields(d), " ")), tw)
			if len(lines) > 3 {
				lines = lines[:3]
				lines[2] = fit(pdf, lines[2]+"...", tw)
			}
			for _, l := range lines {
				pdf.SetX(tx)
				pdf.CellFormat(tw, 4.4, l, "", 1, "L", false, 0, "")
			}
		}

		// Price (and stock) along the bottom of the card.
		by := y + cardH - 10
		pdf.SetXY(tx, by)
		pdf.SetFont("Helvetica", "B", 14)
		setTextColor(pdf, brand.Text)
		price := cur.Format(p.Price)
		if u := oneLine(p.Unit, 20); u != "" {
			price += " / " + u
		}
		amountCell(pdf, cur, tw*0.6, 7, tr(price), "", 0, "L", false)
		if opts.ShowStock {
			pdf.SetFont("Helvetica", "", 8.5)
			stock := fmt.Sprintf("%d in stock", p.StockQuantity)
			if p.StockQuantity <= 0 {
				setTextColor(pdf, brand.Problem)
				stock = "Out of stock"
			} else {
				setTextColor(pdf, brand.Done)
			}
			pdf.CellFormat(tw*0.4, 7, tr(stock), "", 0, "R", false, 0, "")
		}
	}

	var out bytes.Buffer
	if err := pdf.Output(&out); err != nil {
		return nil, fmt.Errorf("render catalog: %w", err)
	}
	return out.Bytes(), nil
}

// fit shortens s with "..." until it fits width w at the current font.
func fit(pdf *fpdf.Fpdf, s string, w float64) string {
	if pdf.GetStringWidth(s) <= w {
		return s
	}
	r := []rune(s)
	for len(r) > 0 && pdf.GetStringWidth(string(r)+"...") > w {
		r = r[:len(r)-1]
	}
	return string(r) + "..."
}

func money(v float64) string {
	neg := v < 0
	if neg {
		v = -v
	}
	cents := int64(v*100 + 0.5)
	whole, frac := cents/100, cents%100
	s := fmt.Sprintf("%d", whole)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	out := fmt.Sprintf("$%s.%02d", s, frac)
	if neg {
		out = "-" + out
	}
	return out
}

// oneLine collapses whitespace (line breaks included) and caps the length.
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		s = string(r[:n])
	}
	return s
}

func firstRune(s string) string {
	for _, r := range strings.TrimSpace(s) {
		return string(r)
	}
	return "?"
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// fileSlug makes a safe file name part: lower-case letters, digits, dashes.
func fileSlug(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		case !dash && b.Len() > 0:
			b.WriteByte('-')
			dash = true
		}
		if b.Len() >= 40 {
			break
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "product"
	}
	return out
}
