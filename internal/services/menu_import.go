package services

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"aumkeeper/internal/aispend"
	"aumkeeper/internal/assistant"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/menufetch"
	"aumkeeper/internal/repository"
)

// Menus (#1103). A menu's web page, PDF or photos are read in the background
// into a product import, so the owner's check, the adding, the history and
// the undo are those of any import (#627).
//
// Menu products are made to order (#1158): they need no stock count, and a
// sale takes none. One is for sale at the counter only once it has a price
// and the owner has said the prices are right. Every other one is added as a
// draft, so nothing is ever sold for a misread price or for nothing. Nothing
// goes on the online store here.

const (
	// MaxMenuPhotos is how many photos one menu may have.
	MaxMenuPhotos = 4
	// MaxMenuUpload is the most one menu's files may weigh together. Each is
	// held several times over while it is sent to the model, on a 1 GB
	// machine; the page makes phone photos far smaller than this.
	MaxMenuUpload = 12 << 20
	// menuBudget is how long one menu may take, from the owner's tap.
	menuBudget = 90 * time.Second
)

// MenuReader reads a menu into items (assistant.Claude).
type MenuReader interface {
	ReadMenu(context.Context, domain.MenuSource) (domain.MenuDraft, error)
}

type menuReading struct {
	reader  MenuReader
	fetch   func(ctx context.Context, address string) ([]byte, error)
	running sync.WaitGroup
}

// maxMenuPages is how long a PDF may be; pages in a compressed PDF can't be
// counted here, and the spending guard sets aside this many (aispend).
const maxMenuPages = 20

var pdfPage = regexp.MustCompile(`/Type\s*/Page[^s]`)

// readingMenus limits how many menus this machine holds in memory at once.
var readingMenus = make(chan struct{}, 2)

// WithMenus turns on reading menus.
func (s *ProductImports) WithMenus(r MenuReader) *ProductImports {
	s.menus.reader, s.menus.fetch = r, menufetch.Fetcher{}.Get
	return s
}

// Menus reports whether menus can be read here.
func (s *ProductImports) Menus() bool { return s != nil && s.menus.reader != nil }

// MenuUpload is a menu as the owner gave it: an address, or files.
type MenuUpload struct {
	Address  string
	FileName string
	Files    [][]byte
	// WordingAllowed: the owner said they may use the menu's descriptions.
	WordingAllowed bool
}

// ReadMenu starts reading a menu and returns the import that will hold it.
// The files stay in this machine's memory only and are never stored. Errors
// the owner can act on wrap ErrImportFile.
func (s *ProductImports) ReadMenu(ctx context.Context, ws domain.Workspace, by domain.User, up MenuUpload) (int64, error) {
	if ws.ID <= 0 {
		return 0, ErrNoWorkspace
	}
	if !s.Menus() {
		return 0, fmt.Errorf("%w: reading menus is off right now", ErrImportFile)
	}
	name := up.FileName
	var src domain.MenuSource
	if len(up.Files) == 0 {
		u, err := menufetch.Address(up.Address)
		if err != nil {
			return 0, menuProblem(err)
		}
		// Not the query: it can hold something private.
		name = u.Hostname() + u.EscapedPath()
	} else {
		var err error
		if src, err = menuFiles(up.Files); err != nil {
			return 0, err
		}
	}
	select {
	case readingMenus <- struct{}{}:
	default:
		return 0, fmt.Errorf("%w: we are reading several menus right now. Try again in a minute", ErrImportFile)
	}
	name, _ = cutRunes(strings.ToValidUTF8(strings.Join(strings.Fields(name), " "), ""), 200)
	id, err := s.repo.AddReading(ctx, domain.ProductImport{WorkspaceID: ws.ID, User: by, FileName: name, WordingAllowed: up.WordingAllowed})
	if err != nil {
		<-readingMenus
		return 0, err
	}
	// The owner's page only watches; closing it must not stop the reading.
	work, cancel := context.WithTimeout(aispend.WithWorkspace(context.WithoutCancel(ctx), ws), menuBudget)
	s.menus.running.Add(1)
	go func() {
		defer s.menus.running.Done()
		defer func() { <-readingMenus }()
		defer cancel()
		began := time.Now()
		lines, note, err := s.readMenu(work, ws, src, up)
		end, stop := context.WithTimeout(context.WithoutCancel(work), 10*time.Second)
		defer stop()
		if err == nil {
			var stored []byte
			if stored, err = packMenu(lines); err == nil {
				err = s.repo.SaveReading(end, ws.ID, id, stored, note)
			}
		}
		if err != nil {
			why, expected := menuFailure(err)
			if !expected {
				log.Printf("❌ menu import %d (workspace %d): %v", id, ws.ID, err)
			}
			if err := s.repo.FailReading(end, ws.ID, id, why); err != nil {
				log.Printf("❌ menu import %d: %v", id, err)
			}
			return
		}
		// The 90-second target is judged from these lines.
		log.Printf("📋 menu import %d (workspace %d): %d products read in %.1fs", id, ws.ID, len(lines), time.Since(began).Seconds())
	}()
	return id, nil
}

// highPrices names up to six products at ten times the usual price or more:
// "899" where the menu says 8.99.
func highPrices(lines []menuLine) (names []string) {
	var all []float64
	price := func(l menuLine) float64 { f, _ := strconv.ParseFloat(l.Price, 64); return f }
	for _, l := range lines {
		if f := price(l); f > 0 {
			all = append(all, f)
		}
	}
	if len(all) < 3 {
		return nil
	}
	slices.Sort(all)
	for _, l := range lines {
		if len(names) < 6 && price(l) >= 10*all[(len(all)-1)/2] {
			names = append(names, strings.TrimSpace(l.Name+" "+l.Variant)+" "+l.Price)
		}
	}
	return names
}

// withoutExif drops a photo's camera data, which can say where it was taken.
// Anything it doesn't understand is returned as it is.
func withoutExif(b []byte) []byte {
	const png = "\x89PNG\r\n\x1a\n"
	switch {
	case bytes.HasPrefix(b, []byte(png)):
		out := append(make([]byte, 0, len(b)), png...)
		for i := len(png); i+12 <= len(b); {
			end := i + 12 + int(binary.BigEndian.Uint32(b[i:]))
			if end > len(b) || end < i+12 {
				return b
			}
			switch string(b[i+4 : i+8]) {
			case "eXIf", "tEXt", "zTXt", "iTXt":
			default:
				out = append(out, b[i:end]...)
			}
			i = end
		}
		return out
	case len(b) > 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		out := append(make([]byte, 0, len(b)), b[:12]...)
		for i := 12; i+8 <= len(b); {
			end := i + 8 + int(binary.LittleEndian.Uint32(b[i+4:]))
			end += (end - i) % 2 // chunks are padded to an even length
			if end > len(b) || end < i+8 {
				return b
			}
			if kind := string(b[i : i+4]); kind != "EXIF" && kind != "XMP " {
				at := len(out)
				if out = append(out, b[i:end]...); kind == "VP8X" && end > i+8 {
					out[at+8] &^= 0x0C // it no longer has either
				}
			}
			i = end
		}
		binary.LittleEndian.PutUint32(out[4:], uint32(len(out)-8))
		return out
	case !bytes.HasPrefix(b, []byte{0xFF, 0xD8}):
		return b
	}
	out := append(make([]byte, 0, len(b)), b[:2]...)
	for i := 2; i+4 <= len(b) && b[i] == 0xFF; {
		if b[i+1] == 0xDA { // the picture itself
			return append(out, b[i:]...)
		}
		end := i + 2 + int(b[i+2])<<8 + int(b[i+3])
		if end > len(b) || end < i+4 {
			break
		}
		if b[i+1] != 0xE1 && b[i+1] != 0xED { // Exif and XMP, IPTC
			out = append(out, b[i:end]...)
		}
		i = end
	}
	return b
}

// menuFiles checks uploaded files: one PDF, or a few photos.
func menuFiles(files [][]byte) (src domain.MenuSource, err error) {
	if len(files) > MaxMenuPhotos {
		return src, fmt.Errorf("%w: choose up to %d photos at a time", ErrImportFile, MaxMenuPhotos)
	}
	for _, f := range files {
		if bytes.HasPrefix(f, []byte("%PDF")) {
			if len(files) > 1 {
				return src, fmt.Errorf("%w: upload one PDF at a time, without photos", ErrImportFile)
			}
			if len(f) > MaxUploadBytes {
				return src, fmt.Errorf("%w: the PDF is larger than 10 MB", ErrImportFile)
			}
			if bytes.Contains(f, []byte("/Encrypt")) {
				return src, fmt.Errorf("%w: the PDF is protected with a password. Save a copy without one, or take a photo of the menu", ErrImportFile)
			}
			if n := len(pdfPage.FindAllIndex(f, maxMenuPages+1)); n > maxMenuPages {
				return src, fmt.Errorf("%w: the PDF has more than %d pages. Upload only the menu's pages", ErrImportFile, maxMenuPages)
			}
			src.PDF = f
			return src, nil
		}
		img, err := CheckProductImage(f)
		if err != nil {
			var bad *ImageError
			if errors.As(err, &bad) {
				return src, fmt.Errorf("%w: use a PDF, or a JPEG, PNG or WebP photo of up to 5 MB", ErrImportFile)
			}
			return src, err
		}
		// Where a photo was taken is nobody else's business. The page's
		// script already drops it; this is for a browser that can't.
		img.Data = withoutExif(img.Data)
		src.Photos = append(src.Photos, img)
	}
	return src, nil
}

// MenuSourceOf is what the model is given for a menu: its files, or what is at
// address. notes say what of it is not read.
func MenuSourceOf(ctx context.Context, fetch func(context.Context, string) ([]byte, error), address string, files [][]byte) (src domain.MenuSource, notes []string, err error) {
	if len(files) > 0 {
		src, err = menuFiles(files)
		return src, nil, err
	}
	data, err := fetch(ctx, address)
	if err != nil {
		return src, nil, menuProblem(err)
	}
	if !strings.HasPrefix(http.DetectContentType(data), "text/") {
		src, err = menuFiles([][]byte{data})
		return src, nil, err
	}
	src.Text = menufetch.Text(data, assistant.MaxMenuText+1000)
	if len(src.Text) < 100 {
		return src, nil, fmt.Errorf("%w: the page's menu isn't in its text. Upload the menu as a PDF or photo instead", ErrImportFile)
	}
	if len(src.Text) > assistant.MaxMenuText {
		src.Text = strings.ToValidUTF8(src.Text[:assistant.MaxMenuText], "")
		notes = append(notes, "The page is very long, so only its first part was read.")
	}
	return src, notes, nil
}

// readMenu does the reading. A panic on one menu is an error of that menu.
func (s *ProductImports) readMenu(ctx context.Context, ws domain.Workspace, src domain.MenuSource, up MenuUpload) (lines []menuLine, note string, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v\n%s", p, debug.Stack())
		}
	}()
	var notes []string
	if len(up.Files) == 0 {
		if src, notes, err = MenuSourceOf(ctx, s.menus.fetch, up.Address, nil); err != nil {
			return nil, "", err
		}
	}
	src.Descriptions = up.WordingAllowed
	draft, err := s.menus.reader.ReadMenu(ctx, src)
	if err != nil {
		return nil, "", err
	}
	notes = append(notes, draft.Notes...)
	if src.Text == "" {
		notes = append(notes, "This was read from a picture or PDF, so nothing could be checked against text. Compare every name and price with your menu.")
	}
	prices := sameCurrency(draft.Currency, ws.Currency)
	if !prices {
		notes = append(notes, fmt.Sprintf("The menu's prices are in %s and your business uses %s, so they are left blank.", draft.Currency, currency.For(ws.Currency).Code))
	}
	lines = linesOfMenu(draft, prices)
	if high := highPrices(lines); len(high) > 0 {
		notes = append(notes, "Much higher than the rest, so check for a missing decimal point: "+strings.Join(high, ", ")+".")
	}
	return lines, strings.Join(notes, "\n"), nil
}

// sameCurrency reports whether a printed mark can mean the business's own
// currency. Prices are never converted.
func sameCurrency(mark, code string) bool {
	c := currency.For(code)
	plain := func(s string) string {
		return strings.Trim(strings.ToUpper(strings.ReplaceAll(s, " ", "")), ".")
	}
	m := plain(mark)
	if strings.HasPrefix(m, "रु") || strings.HasPrefix(m, "रू") {
		return c.Code == "NPR" || c.Code == "INR"
	}
	return m == "" || m == plain(c.Code) || m == plain(c.Symbol) || m == plain(c.Symbol)+plain(c.Code) || c.Code == "USD" && m == "US$"
}

// menuMark is kept on every product from a menu, so they can be found.
const menuMark = "Source: Menu"

// menuLine is one product of a menu as it is stored.
type menuLine struct {
	Name, Variant, Category, Price, Description string
	// Read: the price is as the menu was read, not typed by the owner.
	Read bool
	// Confirmed: the owner said this price is right.
	Confirmed bool
}

func linesOfMenu(d domain.MenuDraft, prices bool) (out []menuLine) {
	add := func(x domain.MenuItem, variant, price string) {
		if !prices {
			price = ""
		}
		out = append(out, menuLine{Name: x.Name, Variant: variant, Category: x.Category, Price: price, Description: x.Description, Read: price != ""})
	}
	for _, x := range d.Items {
		if len(x.Variants) == 0 {
			add(x, "", x.Price)
		}
		for _, v := range x.Variants {
			add(x, v.Name, v.Price)
		}
	}
	return out
}

// A menu is stored as a list, where a spreadsheet's rows are an object. A
// machine still running the release before menus can't read it: it hands the
// import back, instead of adding its products by that release's rules.
func packMenu(lines []menuLine) ([]byte, error) { return packJSON(lines) }

func unpackMenu(stored []byte) (lines []menuLine, err error) {
	err = unpackJSON(stored, &lines)
	return lines, err
}

// menuTable is a menu as an import table.
func menuTable(lines []menuLine) importTable {
	fields := []string{"name", "variant", "family", "category", "price", "description", "specifications", "status", "made to order"}
	t := importTable{cols: map[string]int{}, byName: true}
	for i, f := range fields {
		t.cols[f] = i
	}
	for i, l := range lines {
		family, status := "", domain.ProductStatusDraft
		if l.Variant != "" {
			family = l.Name
		}
		if f, problem := importMoney(l.Price, ""); problem == "" && f > 0 && l.Confirmed {
			status = domain.ProductStatusActive
		}
		t.body = append(t.body, []string{l.Name, l.Variant, family, l.Category, l.Price, l.Description, menuMark, status, "1"})
		t.lines = append(t.lines, i+1)
	}
	return t
}

// reviewMenu is review for a menu.
func (s *ProductImports) reviewMenu(ctx context.Context, i domain.ProductImport) (out ImportReview, err error) {
	lines, err := unpackMenu(i.File)
	if err != nil {
		return out, err
	}
	if out.ImportPreview, err = s.products.planTable(ctx, i.WorkspaceID, menuTable(lines)); err != nil {
		return out, err
	}
	for n, l := range lines {
		out.Menu = append(out.Menu, MenuLine{Index: n, Name: l.Name, Variant: l.Variant, Category: l.Category, Price: l.Price, Description: l.Description,
			Read: l.Read, Confirmed: l.Confirmed, Outcome: out.Rows[n].Outcome, Reason: out.Rows[n].Reason})
	}
	return out, nil
}

// MenuLine is one product of a menu on the owner's check.
type MenuLine struct {
	Index                                       int // position among the menu's products
	Name, Variant, Category, Price, Description string
	Read                                        bool // the price is read, not typed
	Confirmed                                   bool // the owner said the prices are right
	Outcome, Reason                             string
}

// PricedMenu is how many of a menu's products to add have a price.
func (r ImportReview) PricedMenu() (n int) {
	for _, l := range r.Menu {
		if l.Outcome == ImportCreate && l.Price != "" {
			n++
		}
	}
	return n
}

// MenuEdit is the owner's version of one line.
type MenuEdit struct {
	Keep        bool
	Name, Price string
}

// typedPrice is a price as the owner may type it. "12.345" is refused, not
// rounded: what they confirm is exactly what is sold for.
var typedPrice = regexp.MustCompile(`^(?:\d{1,7}|\d{1,3}(?:,\d{3})+)?(?:\.\d{1,2})?$`)

// EditMenu saves the owner's corrections to the menu as shown at revision,
// and returns the new revision. A line without an edit stays as it is; one
// that isn't kept is taken off the list. confirmed: the owner says every
// price on it is right.
func (s *ProductImports) EditMenu(ctx context.Context, i domain.ProductImport, revision int, edits map[int]MenuEdit, confirmed bool) (int, error) {
	if i.Kind != domain.ImportKindMenu || i.Status != domain.ImportDraft || i.Revision != revision {
		return 0, repository.ErrImportChanged
	}
	lines, err := unpackMenu(i.File)
	if err != nil {
		return 0, err
	}
	kept := []menuLine{}
	for n, l := range lines {
		// Only a price the page sent back can be confirmed.
		l.Confirmed = false
		if e, ok := edits[n]; ok {
			if !e.Keep {
				continue
			}
			clean := func(v string) string { v, _ = cutRunes(strings.Join(strings.Fields(v), " "), maxImportShort); return v }
			price := currencyMark.ReplaceAllString(strings.TrimSuffix(clean(e.Price), " (unclear)"), "$1")
			if price != l.Price {
				l.Read = false
			}
			if price != "" && !typedPrice.MatchString(price) {
				price += " (unclear)" // refused on the page, never rounded
			}
			l.Name, l.Price, l.Confirmed = clean(e.Name), price, confirmed
		}
		kept = append(kept, l)
	}
	stored, err := packMenu(kept)
	if err != nil {
		return 0, err
	}
	return s.repo.SetFile(ctx, i.WorkspaceID, i.ID, revision, stored)
}

// menuProblem makes a fetch error one the owner can act on.
func menuProblem(err error) error {
	var bad *menufetch.Error
	if errors.As(err, &bad) {
		return &menuError{bad.Message}
	}
	return err
}

// menuError is an ErrImportFile whose message is a whole sentence.
type menuError struct{ message string }

func (e *menuError) Error() string { return ErrImportFile.Error() + ": " + e.message }
func (e *menuError) Unwrap() error { return ErrImportFile }

// ImportSentence is an ErrImportFile's message in the owner's words.
func ImportSentence(err error) string {
	var m *menuError
	if errors.As(err, &m) {
		return m.message
	}
	return "This can't be used: " + strings.TrimSuffix(strings.TrimPrefix(err.Error(), ErrImportFile.Error()+": "), ".") + "."
}

// menuFailure is why a menu wasn't read, for the owner. expected is false
// for a fault of ours that belongs in the log.
func menuFailure(err error) (why string, expected bool) {
	limit, limited := aispend.IsLimit(err)
	switch {
	case errors.Is(err, ErrImportFile):
		return ImportSentence(err), true
	case errors.Is(err, assistant.ErrUnreadable):
		return "We couldn't find any menu items. Take the photo flat, in good light, with the whole menu in the frame, or upload a PDF.", true
	case errors.Is(err, assistant.ErrMenuTooLong):
		return "This menu is too long to read at once. Upload one page or section at a time.", true
	case limited:
		return limit.Message, true
	case errors.Is(err, context.DeadlineExceeded):
		return "Reading this menu took too long. Try again, or upload one page or section at a time.", false
	}
	return "Reading the menu didn't work this time. Nothing was added. Try again in a moment.", false
}
