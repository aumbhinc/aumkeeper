package services

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"aumkeeper/internal/aispend"
	"aumkeeper/internal/assistant"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/menufetch"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/sheetimport"
)

// Menus (#1103). A menu's web page, PDF or photos are read in the background
// into the same stored rows as an uploaded spreadsheet, so the owner's check,
// the adding, the history and the undo are those of any import (#627).
//
// Menu products are added as drafts. A dish has no stock, so it can't be sold
// until made-to-order products exist (#1158), and as an active product it
// would only sit on the reorder list. A dish with no price must never be sold
// for nothing.

const (
	// MaxMenuPhotos is how many photos one menu may have.
	MaxMenuPhotos = 4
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

// readingMenus limits how many menus this machine holds in memory at once.
var readingMenus = make(chan struct{}, 4)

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
		return 0, repository.ErrImportBusy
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
		rows, note, err := s.readMenu(work, ws, src, up)
		end, stop := context.WithTimeout(context.WithoutCancel(work), 10*time.Second)
		defer stop()
		if err == nil {
			var stored []byte
			if stored, err = packRows(rows); err == nil {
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
		log.Printf("📋 menu import %d (workspace %d): %d products read in %.1fs", id, ws.ID, len(rows)-1, time.Since(began).Seconds())
	}()
	return id, nil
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
		src.Photos = append(src.Photos, img)
	}
	return src, nil
}

// readMenu does the reading. A panic on one menu is an error of that menu.
func (s *ProductImports) readMenu(ctx context.Context, ws domain.Workspace, src domain.MenuSource, up MenuUpload) (rows []sheetimport.Row, note string, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v\n%s", p, debug.Stack())
		}
	}()
	var notes []string
	if len(up.Files) == 0 {
		data, err := s.menus.fetch(ctx, up.Address)
		if err != nil {
			return nil, "", menuProblem(err)
		}
		if kind := http.DetectContentType(data); strings.HasPrefix(kind, "text/") {
			src.Text = menufetch.Text(data)
			if len(src.Text) < 100 {
				return nil, "", fmt.Errorf("%w: the page's menu isn't in its text. Upload the menu as a PDF or photo instead", ErrImportFile)
			}
			if len(src.Text) > assistant.MaxMenuText {
				src.Text = strings.ToValidUTF8(src.Text[:assistant.MaxMenuText], "")
				notes = append(notes, "The page is very long, so only its first part was read.")
			}
		} else if src, err = menuFiles([][]byte{data}); err != nil {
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
		notes = append(notes, "This was read from a picture or PDF, so compare every name and price with your menu.")
	}
	prices := sameCurrency(draft.Currency, ws.Currency)
	if !prices {
		notes = append(notes, fmt.Sprintf("The menu's prices are in %s and your business uses %s, so they are left blank.", draft.Currency, currency.For(ws.Currency).Code))
	}
	return menuRows(draft, prices), strings.Join(notes, "\n"), nil
}

// sameCurrency reports whether a printed mark can mean the business's own
// currency. Prices are never converted.
func sameCurrency(mark, code string) bool {
	c := currency.For(code)
	plain := func(s string) string {
		return strings.Trim(strings.ToUpper(strings.ReplaceAll(s, " ", "")), ".")
	}
	m := plain(mark)
	return m == "" || m == plain(c.Code) || m == plain(c.Symbol) || m == plain(c.Symbol)+plain(c.Code) || c.Code == "USD" && m == "US$"
}

var menuHeadings = []string{"Name", "Category", "Price", "Description", "Family", "Variant", "Specifications"}

const (
	menuName = iota
	menuCategory
	menuPrice
	menuDescription
	menuFamily
	menuVariant
	menuSpecs
)

// menuMark is kept on every product from a menu, so they can be found and,
// once made-to-order products exist (#1158), switched together.
const menuMark = "Source: Menu"

func menuRows(d domain.MenuDraft, prices bool) []sheetimport.Row {
	rows := []sheetimport.Row{{Line: 1, Cells: menuHeadings}}
	add := func(x domain.MenuItem, family, variant, price string) {
		if !prices {
			price = ""
		}
		rows = append(rows, sheetimport.Row{Line: len(rows), Cells: []string{x.Name, x.Category, price, x.Description, family, variant, menuMark}})
	}
	for _, x := range d.Items {
		if len(x.Variants) == 0 {
			add(x, "", "", x.Price)
		}
		for _, v := range x.Variants {
			add(x, x.Name, v.Name, v.Price)
		}
	}
	return rows
}

// asMenu makes every product of the table a draft.
func (t *importTable) asMenu() {
	at := 0
	for _, c := range t.cols {
		at = max(at, c+1)
	}
	t.cols["status"] = at
	for i, rec := range t.body {
		t.body[i] = append(rec, make([]string, at+1-len(rec))...)
		t.body[i][at] = domain.ProductStatusDraft
	}
	// A draft without a price isn't for sale at 0, as that note would say.
	var notes []string
	for _, n := range t.notes {
		if !strings.Contains(n, "no price in your file") {
			notes = append(notes, n)
		}
	}
	t.notes = notes
	t.ignored = nil
}

// MenuLine is one product of a menu on the owner's check.
type MenuLine struct {
	Index                                       int // position among the menu's products
	Name, Variant, Category, Price, Description string
	Outcome, Reason                             string
}

func menuLines(t importTable, rows []ImportRow) []MenuLine {
	var out []MenuLine
	for i, rec := range t.body {
		cell := func(f string) string { return rec[t.cols[f]] }
		out = append(out, MenuLine{Index: i, Name: cell("name"), Variant: cell("variant"), Category: cell("category"),
			Price: cell("price"), Description: cell("description"), Outcome: rows[i].Outcome, Reason: rows[i].Reason})
	}
	return out
}

// MenuEdit is the owner's version of one line.
type MenuEdit struct {
	Keep        bool
	Name, Price string
}

// EditMenu saves the owner's corrections to the menu as shown at revision,
// and returns the new revision. A line without an edit stays as it is; one
// that isn't kept is taken off the list.
func (s *ProductImports) EditMenu(ctx context.Context, i domain.ProductImport, revision int, edits map[int]MenuEdit) (int, error) {
	if i.Kind != domain.ImportKindMenu || i.Status != domain.ImportDraft || i.Revision != revision {
		return 0, repository.ErrImportChanged
	}
	rows, err := unpackRows(i.File)
	if err != nil {
		return 0, err
	}
	if len(rows) == 0 {
		return 0, repository.ErrImportChanged
	}
	kept := rows[:1:1]
	for n, row := range rows[1:] {
		if e, ok := edits[n]; ok {
			if !e.Keep {
				continue
			}
			clean := func(v string) string { v, _ = cutRunes(strings.Join(strings.Fields(v), " "), maxImportShort); return v }
			row.Cells[menuName], row.Cells[menuPrice] = clean(e.Name), clean(e.Price)
			if row.Cells[menuVariant] != "" {
				row.Cells[menuFamily] = row.Cells[menuName]
			}
		}
		kept = append(kept, row)
	}
	stored, err := packRows(kept)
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
