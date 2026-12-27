package services

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/sheetimport"

	"github.com/jackc/pgx/v5/pgconn"
)

const (
	// MaxUploadBytes is the largest product file accepted.
	MaxUploadBytes = 10 << 20
	// MaxUploadRows is the most products one file may hold.
	MaxUploadRows = 10_000

	importBatch       = 100 // rows added between saves of progress
	undoBatch         = 200
	maxImportAttempts = 5 // turns without progress before it stops
	// A worker that hasn't saved progress for this long stops adding, well
	// before its 2-minute lease ends and another takes over.
	importStall = time.Minute
)

// readingFiles lets this machine read one file at a time. An ordinary file
// takes a fraction of a second; the largest that are accepted take seconds
// and up to 200 MB of the 1 GB it has.
var readingFiles = make(chan struct{}, 1)

// ProductImports takes a product file from upload, through the owner's
// check, to products added in the background (#627).
type ProductImports struct {
	repo     *repository.ProductImportRepository
	products *ProductService
	menus    menuReading
}

func NewProductImports(repo *repository.ProductImportRepository, products *ProductService) *ProductImports {
	return &ProductImports{repo: repo, products: products}
}

// ImportReview is what the page shows before anything is added.
type ImportReview struct {
	ImportPreview
	Columns []ImportColumn
	Mapping ImportMapping
	// NeedsName: no column gives the product's name yet.
	NeedsName bool
	// Sheet is the worksheet that is read, and OtherSheets those that
	// aren't; empty for a CSV file.
	Sheet       string
	OtherSheets []string
	// What the products to add bring in.
	Units int
	Value float64 // at cost
	// Menu lists everything on a menu for the owner to check and correct.
	Menu []MenuLine
}

func readSlot(ctx context.Context) (func(), error) {
	select {
	case readingFiles <- struct{}{}:
		return func() { <-readingFiles }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Upload reads a file and keeps its rows for the owner to check. Errors the
// owner can act on wrap ErrImportFile.
func (s *ProductImports) Upload(ctx context.Context, workspaceID int, by domain.User, fileName string, file io.Reader) (int64, error) {
	if workspaceID <= 0 {
		return 0, ErrNoWorkspace
	}
	stored, err := readUploaded(ctx, file)
	if err != nil {
		return 0, err
	}
	fileName, _ = cutRunes(strings.ToValidUTF8(strings.Join(strings.Fields(fileName), " "), ""), 200)
	return s.repo.Add(ctx, domain.ProductImport{WorkspaceID: workspaceID, User: by, FileName: fileName, File: stored})
}

// readUploaded turns a file into rows to store. The file is only taken into
// memory once it is its turn.
func readUploaded(ctx context.Context, file io.Reader) ([]byte, error) {
	done, err := readSlot(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	src, err := io.ReadAll(io.LimitReader(file, MaxUploadBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read upload: %w", err)
	}
	if len(src) > MaxUploadBytes {
		return nil, fmt.Errorf("%w: the file is larger than 10 MB", ErrImportFile)
	}
	sheets, err := sheetimport.ReadContext(ctx, src)
	if errors.Is(err, sheetimport.ErrUnreadable) {
		return nil, fmt.Errorf("%w: %s", ErrImportFile, strings.TrimPrefix(err.Error(), sheetimport.ErrUnreadable.Error()+": "))
	}
	if err != nil {
		return nil, err
	}
	var f importFile
	f.Sheet, f.Others = chooseSheet(sheets)
	if read, _ := readImport(f.Sheet.Rows, ImportMapping{}); read.broken != "" {
		return nil, fmt.Errorf("%w: %s", ErrImportFile, read.broken)
	}
	return f.pack()
}

// importFile is what is stored of an upload.
type importFile struct {
	Sheet  sheetimport.Sheet
	Others []string `json:",omitempty"` // worksheets that aren't imported
}

func (f importFile) pack() ([]byte, error) { return packJSON(f) }

func packJSON(v any) ([]byte, error) {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	if err := json.NewEncoder(z).Encode(v); err != nil {
		return nil, err
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func unpackFile(stored []byte) (f importFile, err error) {
	return f, unpackJSON(stored, &f)
}

func unpackJSON(stored []byte, v any) error {
	z, err := gzip.NewReader(bytes.NewReader(stored))
	if err != nil {
		return fmt.Errorf("read stored import: %w", err)
	}
	if err := json.NewDecoder(z).Decode(v); err != nil {
		return fmt.Errorf("read stored import: %w", err)
	}
	return nil
}

// Get returns one of the business's imports, or repository.ErrNotFound.
func (s *ProductImports) Get(ctx context.Context, workspaceID int, id int64) (domain.ProductImport, error) {
	return s.repo.Get(ctx, workspaceID, id)
}

// Recent lists the business's latest imports.
func (s *ProductImports) Recent(ctx context.Context, workspaceID int) ([]domain.ProductImport, error) {
	return s.repo.Recent(ctx, workspaceID, 20)
}

// Problems lists the rows that were not added, up to limit.
func (s *ProductImports) Problems(ctx context.Context, workspaceID int, id int64, limit int) ([]domain.ProductImportRow, error) {
	return s.repo.Rows(ctx, workspaceID, id, limit, domain.ImportRowFailed, domain.ImportRowSkipped)
}

// ForSale is how many of the products an import added can be sold now.
func (s *ProductImports) ForSale(ctx context.Context, workspaceID int, id int64) (int, error) {
	return s.repo.ForSale(ctx, workspaceID, id)
}

// Review works out what a draft would do. It changes nothing.
func (s *ProductImports) Review(ctx context.Context, i domain.ProductImport) (ImportReview, error) {
	done, err := readSlot(ctx)
	if err != nil {
		return ImportReview{}, err
	}
	defer done()
	return s.review(ctx, i)
}

func (s *ProductImports) review(ctx context.Context, i domain.ProductImport) (ImportReview, error) {
	if i.Kind == domain.ImportKindMenu {
		return s.reviewMenu(ctx, i)
	}
	file, err := unpackFile(i.File)
	if err != nil {
		return ImportReview{}, err
	}
	var m ImportMapping
	if err := json.Unmarshal(i.Mapping, &m); err != nil {
		return ImportReview{}, fmt.Errorf("read import columns: %w", err)
	}
	read, ok := readImport(file.Sheet.Rows, m)
	out := ImportReview{Columns: read.columns, Mapping: read.mapping, NeedsName: !ok, Sheet: file.Sheet.Name, OtherSheets: file.Others}
	if read.broken != "" {
		return out, fmt.Errorf("%w: %s", ErrImportFile, read.broken)
	}
	if !ok {
		return out, nil
	}
	if len(read.table.body) > MaxUploadRows {
		return out, fmt.Errorf("%w: it has more than 10,000 products. Split it into smaller files", ErrImportFile)
	}
	if len(read.table.marks) > 0 {
		code, err := s.repo.Currency(ctx, i.WorkspaceID)
		if err != nil {
			return out, err
		}
		if foreign := otherCurrencies(read.table.marks, code); len(foreign) > 0 {
			read.table.notes = append(read.table.notes, "Some amounts are marked "+strings.Join(foreign, ", ")+". They are added as the same figures in your business's currency, "+code+". Nothing is converted.")
		}
	}
	if out.ImportPreview, err = s.products.planTable(ctx, i.WorkspaceID, read.table); err != nil {
		return out, err
	}
	// Without names and without one known code, the likelier reading is that
	// the name is in a column we didn't recognise.
	out.NeedsName = read.table.nameless && out.Matched == 0
	for _, r := range out.Rows {
		if r.Outcome == ImportCreate {
			out.Units += r.product.StockQuantity
			out.Value += float64(r.product.StockQuantity) * r.product.Cost
		}
	}
	return out, nil
}

// otherCurrencies are the marks that don't stand for the currency code.
func otherCurrencies(marks []string, code string) []string {
	own := map[string][]string{
		"USD": {"$", "USD", "US$", "US $"}, "CAD": {"$", "CAD", "CA$", "CA $"}, "AUD": {"$", "AUD"},
		"NPR": {"RS", "NPR"}, "INR": {"RS", "INR", "₹"}, "EUR": {"€", "EUR"}, "GBP": {"£", "GBP"},
	}[code]
	return slices.DeleteFunc(slices.Clone(marks), func(m string) bool { return slices.Contains(own, m) })
}

// SetColumns saves the owner's choice of columns for a draft. A choice that
// is what the page showed changes nothing: AumKeeper may read more into a
// file than the choices can say.
func (s *ProductImports) SetColumns(ctx context.Context, workspaceID int, id int64, m ImportMapping) error {
	i, err := s.repo.Get(ctx, workspaceID, id)
	if errors.Is(err, repository.ErrNotFound) {
		return repository.ErrImportChanged
	}
	if err != nil {
		return err
	}
	var now ImportMapping
	if err := json.Unmarshal(i.Mapping, &now); err != nil {
		return fmt.Errorf("read import columns: %w", err)
	}
	if m.Only == nil { // choosing columns leaves this choice alone
		m.Only = now.Only
	}
	if m.Menu == nil { // and the answer about a menu (#1432)
		m.Menu = now.Menu
	}
	if i.Status == domain.ImportDraft {
		same, err := s.sameColumns(ctx, i, m)
		if err != nil || same {
			return err
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return s.repo.SetMapping(ctx, workspaceID, id, b)
}

// Updates are the details of existing products that an import changes.
func (s *ProductImports) Updates(i domain.ProductImport) map[string]bool {
	var m ImportMapping
	_ = json.Unmarshal(i.Mapping, &m)
	return m.Update
}

// SetUpdates saves which details of products already in the catalog a draft
// changes. ImportUpdateOnly among the fields says whether it may add new
// ones; without it that stays as it is.
func (s *ProductImports) SetUpdates(ctx context.Context, i domain.ProductImport, fields map[string]bool) error {
	var m ImportMapping
	if err := json.Unmarshal(i.Mapping, &m); err != nil {
		return fmt.Errorf("read import columns: %w", err)
	}
	if only, chosen := fields[ImportUpdateOnly]; chosen {
		m.Only = &only
	}
	m.Update = nil
	for _, f := range ImportUpdatable {
		if fields[f] {
			if m.Update == nil {
				m.Update = map[string]bool{}
			}
			m.Update[f] = true
		}
	}
	return s.SetColumns(ctx, i.WorkspaceID, i.ID, m)
}

// ErrImportStale: products changed after the owner was shown what the import
// would do to them.
var ErrImportStale = errors.New("products changed since the import was checked")

// ErrImportFreeDish: the import makes a product a dish that sells at 0 with
// no stock limit, and the owner didn't confirm it (#1432).
var ErrImportFreeDish = errors.New("a dish made to order would sell at 0")

// sameColumns reports whether m reads the draft's file as it is read now, and
// updates the same details.
func (s *ProductImports) sameColumns(ctx context.Context, i domain.ProductImport, m ImportMapping) (bool, error) {
	done, err := readSlot(ctx)
	if err != nil {
		return false, err
	}
	defer done()
	file, err := unpackFile(i.File)
	if err != nil {
		return false, err
	}
	var now ImportMapping
	if err := json.Unmarshal(i.Mapping, &now); err != nil {
		return false, fmt.Errorf("read import columns: %w", err)
	}
	if !maps.Equal(now.Update, m.Update) || !sameChoice(now.Only, m.Only) || !sameChoice(now.Menu, m.Menu) {
		return false, nil
	}
	read, _ := readImport(file.Sheet.Rows, now)
	return read.mapping.NoHeader == m.NoHeader && maps.Equal(read.mapping.Columns, m.Columns), nil
}

// sameChoice reports whether two yes-or-no choices are the same, nil being
// none.
func sameChoice(a, b *bool) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

// SetMenu saves the owner's answer to "Is this a food menu, made to order?"
// for a draft (#1432). Yes adds the file's products as dishes that sell at
// once and keep no stock, unless a row's own made-to-order cell says no.
// Products already in the catalog change only if the owner also ticks
// Made to order among the details to update.
func (s *ProductImports) SetMenu(ctx context.Context, i domain.ProductImport, menu bool) error {
	var m ImportMapping
	if err := json.Unmarshal(i.Mapping, &m); err != nil {
		return fmt.Errorf("read import columns: %w", err)
	}
	m.Menu = &menu
	return s.SetColumns(ctx, i.WorkspaceID, i.ID, m)
}

// Start has the products of a draft, as shown at revision, added in the
// background, or continues an import that stopped. seen is the Digest of the
// changes to existing products that the owner was shown. free is the owner's
// tick that the dishes it names in FreeDishes may sell at 0 (#1432): the
// Digest includes them, so a page opened before can't approve them.
func (s *ProductImports) Start(ctx context.Context, i domain.ProductImport, revision int, seen string, free bool) error {
	if i.Status != domain.ImportDraft {
		return s.repo.Start(ctx, i.WorkspaceID, i.ID, revision, nil)
	}
	review, err := s.Review(ctx, i)
	if err != nil {
		return err
	}
	if review.Update == 0 && seen == "" {
		return s.repo.Start(ctx, i.WorkspaceID, i.ID, revision, nil)
	}
	if review.Digest() != seen {
		return ErrImportStale
	}
	if len(review.FreeDishes()) > 0 && !free {
		return ErrImportFreeDish
	}
	basis, err := packJSON(review.changes())
	if err != nil {
		return err
	}
	return s.repo.Start(ctx, i.WorkspaceID, i.ID, revision, basis)
}

// changes are the approved changes by row position.
func (r ImportReview) changes() map[int]domain.ImportChange {
	out := map[int]domain.ImportChange{}
	for n, row := range r.Rows {
		if row.Outcome == ImportUpdate {
			out[n] = *row.Change
		}
	}
	return out
}

// FreeDishes are the products, by name as in the catalog, that the review
// makes dishes made to order that will sell at 0 with no stock limit (#1432).
func (r ImportReview) FreeDishes() (names []string) {
	for _, row := range r.Rows {
		if row.Outcome == ImportUpdate && row.Change.FreeDish() {
			names = append(names, row.Name)
		}
	}
	return names
}

// Digest stands for the changes to existing products that a review shows, ""
// for none. A sale or delivery after the page was opened changes it too, so
// that a count can't silently write over units the owner never saw.
func (r ImportReview) Digest() string {
	if r.Update == 0 {
		return ""
	}
	h := sha256.New()
	for n, row := range r.Rows {
		if c := row.Change; row.Outcome == ImportUpdate {
			fmt.Fprintf(h, "%d:%d", n, c.ProductID)
			for _, v := range []*[2]int64{c.Price, c.Cost, c.Stock} {
				if v != nil {
					fmt.Fprintf(h, ",%d>%d", v[0], v[1])
				} else {
					fmt.Fprint(h, ",")
				}
			}
			for _, t := range c.Texts() {
				fmt.Fprintf(h, ",%s %q>%q", t.Key, t.Value[0], t.Value[1])
			}
			if c.MadeToOrder != nil {
				fmt.Fprintf(h, ",made to order %t>%t", c.MadeToOrder[0], c.MadeToOrder[1])
			}
			if c.Counted != nil {
				fmt.Fprintf(h, ",counted %d", *c.Counted)
			}
			if c.Priced != nil {
				fmt.Fprintf(h, ",priced %d", *c.Priced)
			}
			if c.FreeDish() {
				fmt.Fprint(h, ",free")
			}
			fmt.Fprint(h, ";")
		}
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// Undo has an import's untouched products deleted in the background.
func (s *ProductImports) Undo(ctx context.Context, workspaceID int, id int64) error {
	return s.repo.Undo(ctx, workspaceID, id)
}

// Run works on approved imports until ctx ends. Every machine runs it; an
// import is worked on by one at a time and continues on another if that one
// stops.
func (s *ProductImports) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	var cleaned time.Time
	for {
		for ctx.Err() == nil {
			worked, err := s.Work(ctx)
			if err != nil && ctx.Err() == nil {
				log.Printf("❌ product import: %v", err)
			}
			if !worked {
				break
			}
		}
		if time.Since(cleaned) > time.Hour {
			cleaned = time.Now()
			if err := s.repo.DropOldDrafts(ctx); err != nil && ctx.Err() == nil {
				log.Printf("❌ product import drafts: %v", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Work takes one waiting import as far as it goes. worked is false when
// there was none.
func (s *ProductImports) Work(ctx context.Context) (worked bool, err error) {
	if n, err := s.repo.GiveUp(ctx, maxImportAttempts); err != nil {
		return false, err
	} else if n > 0 {
		log.Printf("❌ product import: gave up on %d after %d attempts without progress", n, maxImportAttempts)
	}
	i, err := s.repo.Claim(ctx, rand.Text())
	if errors.Is(err, repository.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	done := domain.ImportDone
	if i.Status == domain.ImportUndoing {
		done = domain.ImportUndone
	}
	err = s.turn(ctx, &i)
	if err == nil {
		return true, s.repo.Finish(ctx, i, done)
	}
	if errors.Is(err, repository.ErrImportLeaseLost) {
		return true, err
	}
	err = fmt.Errorf("import %d, attempt %d: %w", i.ID, i.Attempts, err)
	// The app may be stopping, so ctx may be over: hand the import back
	// regardless, for another machine to continue at once.
	end, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	switch {
	case ctx.Err() != nil:
		return true, errors.Join(err, s.repo.Release(end, i, 0))
	case i.Attempts >= maxImportAttempts:
		if i.Status == domain.ImportUndoing {
			// Back to finished, so the owner can ask for the undo again.
			return true, errors.Join(err, s.repo.Finish(end, i, domain.ImportDone))
		}
		return true, errors.Join(err, s.repo.Finish(end, i, domain.ImportFailed))
	}
	return true, errors.Join(err, s.repo.Release(end, i, time.Duration(i.Attempts)*10*time.Second))
}

// turn does a claimed import's work. A panic on one file is an error of that
// import, not the end of the app for everyone.
func (s *ProductImports) turn(ctx context.Context, i *domain.ProductImport) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v\n%s", p, debug.Stack())
		}
	}()
	if i.Status == domain.ImportUndoing {
		return s.undo(ctx, i)
	}
	return s.add(ctx, i)
}

// add creates the import's products. Each row has its own one-time key, so
// a row whose product was saved just before a crash is not added again.
func (s *ProductImports) add(ctx context.Context, i *domain.ProductImport) error {
	plan, err := s.Review(ctx, *i)
	if err != nil {
		return err
	}
	if err := s.repo.SetTotal(ctx, *i, len(plan.Rows)); err != nil {
		return err
	}
	recorded, err := s.repo.DonePositions(ctx, *i)
	if err != nil {
		return err
	}
	approved := map[int]domain.ImportChange{}
	if len(i.Basis) > 0 {
		if err := unpackJSON(i.Basis, &approved); err != nil {
			return err
		}
	}
	saved := time.Now().Round(0) // wall clock: it also runs while a machine sleeps
	for from := 0; from < len(plan.Rows); from += importBatch {
		to := min(from+importBatch, len(plan.Rows))
		var keys []string
		for n := from; n < to; n++ {
			if !recorded[n] {
				keys = append(keys, importRowKey(i.ID, n))
			}
		}
		if len(keys) == 0 {
			continue
		}
		made, err := s.products.repo.ByRequestKeys(ctx, i.WorkspaceID, keys)
		if err != nil {
			return err
		}
		var batch []domain.ProductImportRow
		for n := from; n < to; n++ {
			if recorded[n] {
				continue
			}
			if time.Now().Round(0).Sub(saved) > importStall {
				return repository.ErrImportLeaseLost
			}
			if change, ok := approved[n]; ok {
				// Saved together with its result, so it is done once.
				if err := s.repo.ApplyChange(ctx, *i, importedRow(n, plan.Rows[n]), change); err != nil {
					return err
				}
				saved = time.Now().Round(0)
				i.Attempts = 1
				continue
			}
			row, err := s.addRow(ctx, *i, n, plan.Rows[n], made)
			if err != nil {
				// Keep what this batch did add on record.
				if len(batch) > 0 {
					if saveErr := s.repo.SaveRows(context.WithoutCancel(ctx), *i, batch); saveErr == nil {
						i.Attempts = 1
					}
				}
				return err
			}
			batch = append(batch, row)
		}
		if err := s.repo.SaveRows(ctx, *i, batch); err != nil {
			return err
		}
		saved = time.Now().Round(0)
		i.Attempts = 1 // it moved on, so earlier failures no longer count
	}
	return nil
}

func importRowKey(id int64, position int) string {
	return repository.ImportKeyPrefix(id) + strconv.Itoa(position)
}

func importedRow(position int, r ImportRow) domain.ProductImportRow {
	out := domain.ProductImportRow{Position: position, Line: r.Line, Reason: r.Reason}
	out.Name, _ = cutRunes(r.Name, 200)
	out.SKU, _ = cutRunes(r.SKU, 64)
	return out
}

func (s *ProductImports) addRow(ctx context.Context, i domain.ProductImport, position int, r ImportRow, made map[string]int) (domain.ProductImportRow, error) {
	out := importedRow(position, r)
	key := importRowKey(i.ID, position)
	if id, ok := made[key]; ok {
		out.Outcome, out.Reason, out.ProductID = domain.ImportRowCreated, "", id
		return out, nil
	}
	switch r.Outcome {
	case ImportUpdate: // not among the changes that were approved
		out.Outcome, out.Reason = domain.ImportRowSkipped, "This product changed after you checked the file. It is left as it is."
		return out, nil
	case ImportSkip:
		out.Outcome = domain.ImportRowSkipped
		return out, nil
	case ImportError:
		out.Outcome = domain.ImportRowFailed
		return out, nil
	}
	p := r.product
	p.RequestKey = key
	// Added since the check, by hand or on another page.
	if owner, err := s.repo.BarcodeOwner(ctx, i.WorkspaceID, sameBarcodes(p.Barcodes), key); err != nil {
		return out, err
	} else if owner != "" {
		out.Outcome, out.Reason = domain.ImportRowSkipped, "Barcode is already used by "+owner+". Existing products are not changed."
		return out, nil
	}
	created, err := s.products.CreateProductAs(ctx, p, i.User)
	var taken *CodeTakenError
	var invalid ProductErrors
	var pgErr *pgconn.PgError
	switch {
	case err == nil:
		out.Outcome, out.SKU, out.ProductID = domain.ImportRowCreated, created.SKU, created.ID
	case errors.As(err, &taken):
		out.Outcome, out.Reason = domain.ImportRowSkipped, taken.Error()+" Existing products are not changed."
	case errors.As(err, &invalid):
		out.Outcome, out.Reason = domain.ImportRowFailed, invalid.Error()
	case errors.As(err, &pgErr) && (strings.HasPrefix(pgErr.Code, "22") || strings.HasPrefix(pgErr.Code, "23")):
		// The database refuses this row's values. It would every time, so
		// the rest of the file goes on without it.
		log.Printf("❌ import %d line %d: %v", i.ID, r.Line, err)
		out.Outcome, out.Reason = domain.ImportRowFailed, "This row could not be saved. Check its values."
	default:
		return out, err // the database is away: try again later
	}
	return out, nil
}

func (s *ProductImports) undo(ctx context.Context, i *domain.ProductImport) error {
	for {
		if more, err := s.repo.RestoreNext(ctx, *i); err != nil {
			return err
		} else if !more {
			break
		}
		i.Attempts = 1
	}
	for {
		n, err := s.repo.UndoBatch(ctx, *i, undoBatch)
		if err != nil || n == 0 {
			return err
		}
		i.Attempts = 1
	}
}
