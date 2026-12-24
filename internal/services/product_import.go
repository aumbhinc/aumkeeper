package services

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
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
	MaxUploadBytes = 20 << 20
	// MaxUploadRows is the most products one file may hold.
	MaxUploadRows = 100_000

	importBatch       = 100 // rows added or changed at once; a sale waits for them
	undoBatch         = 200
	maxImportAttempts = 5 // turns without progress before it stops
	// A worker that hasn't saved progress for this long stops adding, well
	// before its 2-minute lease ends and another takes over.
	importStall = time.Minute
)

// importTurn is how long an import is worked on before another that waits
// gets its turn. Taking it up again costs the seconds of reading its file.
var importTurn = 10 * time.Second

// Reading a file and working out what it would do takes a fraction of a
// second for an ordinary one, but seconds and hundreds of megabytes for the
// largest. This machine takes one large file at a time, and one ordinary one
// beside it, so that nobody waits for someone else's large file (#1415).
var readingLarge, readingFile = make(chan struct{}, 1), make(chan struct{}, 1)

// largeFile is where a file counts as large, in bytes of unpacked data:
// about 20,000 products.
const largeFile = 4 << 20

// ProductImports takes a product file from upload, through the owner's
// check, to products added in the background (#627).
type ProductImports struct {
	repo     *repository.ProductImportRepository
	products *ProductService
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
}

// readSlot waits for this machine's turn to read a file of weight bytes.
func readSlot(ctx context.Context, weight int64) (func(), error) {
	if weight > largeFile {
		return takeSlot(ctx, readingLarge)
	}
	return takeSlot(ctx, readingFile)
}

func takeSlot(ctx context.Context, slot chan struct{}) (func(), error) {
	select {
	case slot <- struct{}{}:
		return func() { <-slot }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// uploadSlot is readSlot for a file that isn't measured yet. Measuring a
// workbook takes memory too, so it is done one at a time, in the turn of an
// ordinary file.
func uploadSlot(ctx context.Context, file io.ReaderAt, size int64) (func(), error) {
	done, err := takeSlot(ctx, readingFile)
	if err != nil {
		return nil, err
	}
	weight, err := sheetimport.Weight(file, size)
	if err == nil && weight <= largeFile {
		return done, nil
	}
	done()
	if err != nil {
		return nil, err
	}
	return takeSlot(ctx, readingLarge)
}

// UploadedFile is a file that can be measured before it is taken into
// memory, such as a multipart.File.
type UploadedFile interface {
	io.ReadSeeker
	io.ReaderAt
}

// Upload reads a file and keeps its rows for the owner to check. Errors the
// owner can act on wrap ErrImportFile.
func (s *ProductImports) Upload(ctx context.Context, workspaceID int, by domain.User, fileName string, file UploadedFile) (int64, error) {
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
func readUploaded(ctx context.Context, file UploadedFile) ([]byte, error) {
	size, err := file.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, fmt.Errorf("read upload: %w", err)
	}
	if size > MaxUploadBytes {
		return nil, fmt.Errorf("%w: the file is larger than 20 MB", ErrImportFile)
	}
	done, err := uploadSlot(ctx, file, size)
	if err != nil {
		return nil, fileProblem(err)
	}
	defer done()
	src := make([]byte, size)
	if _, err := io.ReadFull(io.NewSectionReader(file, 0, size), src); err != nil {
		return nil, fmt.Errorf("read upload: %w", err)
	}
	sheets, err := sheetimport.Read(src)
	if err != nil {
		return nil, fileProblem(err)
	}
	var f importFile
	f.Sheet, f.Others = chooseSheet(sheets)
	if read, _ := readImport(f.Sheet.Rows, ImportMapping{}); read.broken != "" {
		return nil, fmt.Errorf("%w: %s", ErrImportFile, read.broken)
	}
	return f.pack()
}

// fileProblem makes the reader's refusal of a file an ErrImportFile.
func fileProblem(err error) error {
	if errors.Is(err, sheetimport.ErrUnreadable) {
		return fmt.Errorf("%w: %s", ErrImportFile, strings.TrimPrefix(err.Error(), sheetimport.ErrUnreadable.Error()+": "))
	}
	return err
}

// importFile is what is stored of an upload.
type importFile struct {
	Sheet  sheetimport.Sheet
	Others []string `json:",omitempty"` // worksheets that aren't imported
}

// pack writes the file as packJSON would, one row at a time: in one piece it
// would be in memory twice more.
func (f importFile) pack() ([]byte, error) {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	name, err := json.Marshal(f.Sheet.Name)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(z, `{"Sheet":{"Name":%s,"Rows":[`, name)
	for n, r := range f.Sheet.Rows {
		row, err := json.Marshal(r)
		if err != nil {
			return nil, err
		}
		if n > 0 {
			z.Write([]byte{','})
		}
		z.Write(row)
	}
	others, err := json.Marshal(f.Others)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(z, `]},"Others":%s}`, others)
	if err := z.Close(); err != nil { // reports any write that failed
		return nil, err
	}
	return b.Bytes(), nil
}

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

// unpackFile reads what pack wrote, also one row at a time.
func unpackFile(stored []byte) (f importFile, err error) {
	z, err := gzip.NewReader(bytes.NewReader(stored))
	if err != nil {
		return f, fmt.Errorf("read stored import: %w", err)
	}
	d := json.NewDecoder(z)
	object := func(field func(string) error) error {
		if t, err := d.Token(); err != nil || t != json.Delim('{') {
			return fmt.Errorf("found %v: %v", t, err)
		}
		for d.More() {
			t, err := d.Token()
			if err != nil {
				return err
			}
			name, _ := t.(string)
			if err := field(name); err != nil {
				return err
			}
		}
		_, err := d.Token()
		return err
	}
	rows := func() error {
		t, err := d.Token()
		if err != nil || t == nil { // null
			return err
		}
		if t != json.Delim('[') {
			return fmt.Errorf("found %v", t)
		}
		for d.More() {
			var r sheetimport.Row
			if err := d.Decode(&r); err != nil {
				return err
			}
			f.Sheet.Rows = append(f.Sheet.Rows, r)
		}
		_, err = d.Token()
		return err
	}
	var skip json.RawMessage
	err = object(func(name string) error {
		switch name {
		case "Sheet":
			return object(func(name string) error {
				switch name {
				case "Name":
					return d.Decode(&f.Sheet.Name)
				case "Rows":
					return rows()
				}
				return d.Decode(&skip)
			})
		case "Others":
			return d.Decode(&f.Others)
		}
		return d.Decode(&skip)
	})
	if err == nil {
		// To the end, where the checksum is.
		_, err = io.Copy(io.Discard, io.MultiReader(d.Buffered(), z))
	}
	if err != nil {
		return f, fmt.Errorf("read stored import: %w", err)
	}
	return f, nil
}

// unpackedSize is what a gzip stream made by packJSON says at its end.
func unpackedSize(stored []byte) int64 {
	if len(stored) < 4 {
		return 0
	}
	return int64(binary.LittleEndian.Uint32(stored[len(stored)-4:]))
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

// Review works out what a draft would do. It changes nothing.
func (s *ProductImports) Review(ctx context.Context, i domain.ProductImport) (ImportReview, error) {
	done, err := readSlot(ctx, unpackedSize(i.File))
	if err != nil {
		return ImportReview{}, err
	}
	defer done()
	return s.review(ctx, i)
}

func (s *ProductImports) review(ctx context.Context, i domain.ProductImport) (ImportReview, error) {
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
		return out, fmt.Errorf("%w: it has more than 100,000 products. Split it into smaller files", ErrImportFile)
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

// SetColumns saves the owner's choice of columns for a draft.
func (s *ProductImports) SetColumns(ctx context.Context, workspaceID int, id int64, m ImportMapping) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return s.repo.SetMapping(ctx, workspaceID, id, b)
}

// Updates are the figures of existing products that an import changes.
func (s *ProductImports) Updates(i domain.ProductImport) map[string]bool {
	var m ImportMapping
	_ = json.Unmarshal(i.Mapping, &m)
	return m.Update
}

// SetUpdates saves which figures of products already in the catalog a draft
// changes.
func (s *ProductImports) SetUpdates(ctx context.Context, i domain.ProductImport, fields map[string]bool) error {
	var m ImportMapping
	if err := json.Unmarshal(i.Mapping, &m); err != nil {
		return fmt.Errorf("read import columns: %w", err)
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

// Start has the products of a draft, as shown at revision, added in the
// background, or continues an import that stopped. seen is the Digest of the
// changes to existing products that the owner was shown.
func (s *ProductImports) Start(ctx context.Context, i domain.ProductImport, revision int, seen string) error {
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
	// The app may be stopping, so ctx may be over: finish or hand back the
	// import regardless, for another machine to go on at once.
	end, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	switch {
	case err == nil:
		return true, s.repo.Finish(end, i, done)
	case errors.Is(err, errYield):
		return true, s.repo.Yield(end, i)
	case errors.Is(err, repository.ErrImportLeaseLost):
		return true, err
	}
	err = fmt.Errorf("import %d, attempt %d: %w", i.ID, i.Attempts, err)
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

// errYield ends a turn early because another import waits.
var errYield = errors.New("another import waits")

// yield returns errYield once a turn that began at began has been long
// enough and another import, usually another business's, could be worked on.
func (s *ProductImports) yield(ctx context.Context, i domain.ProductImport, began time.Time) error {
	if time.Since(began) < importTurn {
		return nil
	}
	waiting, err := s.repo.OthersWaiting(ctx, i)
	if err != nil {
		return err
	}
	if waiting {
		return errYield
	}
	return nil
}

// add creates the import's products. A batch is saved together with the
// record of it, and each row has its own one-time key, so nothing is added
// twice whenever the machine stops.
func (s *ProductImports) add(ctx context.Context, i *domain.ProductImport) error {
	plan, err := s.Review(ctx, *i)
	if err != nil {
		return err
	}
	i.File = nil // done with; it can be freed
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
		i.Basis = nil
	}
	began := time.Now()
	saved := began.Round(0) // wall clock: it also runs while a machine sleeps
	for from := 0; from < len(plan.Rows); from += importBatch {
		var changes, others []int
		for n := from; n < min(from+importBatch, len(plan.Rows)); n++ {
			if _, ok := approved[n]; recorded[n] {
				continue
			} else if ok {
				changes = append(changes, n)
			} else {
				others = append(others, n)
			}
		}
		if len(changes)+len(others) == 0 {
			continue
		}
		if time.Now().Round(0).Sub(saved) > importStall {
			return repository.ErrImportLeaseLost
		}
		if len(changes) > 0 {
			var rows []domain.ProductImportRow
			for _, n := range changes {
				rows = append(rows, importedRow(n, plan.Rows[n]))
			}
			if err := s.repo.ApplyChanges(ctx, *i, rows, approved); err != nil {
				return err
			}
			i.Attempts = 1 // it moved on, so earlier failures no longer count
		}
		if len(others) > 0 {
			if err := s.addRows(ctx, i, others, plan.Rows, saved); err != nil {
				return err
			}
		}
		saved = time.Now().Round(0)
		if err := s.yield(ctx, *i, began); err != nil {
			return err
		}
	}
	return nil
}

// addRows adds the rows at positions: all at once, or one at a time when the
// database refuses one of them, such as for a code taken in the meantime.
func (s *ProductImports) addRows(ctx context.Context, i *domain.ProductImport, positions []int, plan []ImportRow, saved time.Time) error {
	var keys []string
	for _, n := range positions {
		keys = append(keys, importRowKey(i.ID, n))
	}
	made, err := s.products.repo.ByRequestKeys(ctx, i.WorkspaceID, keys)
	if err != nil {
		return err
	}
	var rows []domain.ProductImportRow
	products := map[int]domain.Product{}
	for _, n := range positions {
		row, add := plannedRow(i.ID, n, plan[n], made)
		if add {
			p := *plan[n].product
			p.RequestKey = importRowKey(i.ID, n)
			if p, err = prepareNew(p); err != nil {
				products = nil // it gets its reason below
				break
			}
			products[n] = p
		}
		rows = append(rows, row)
	}
	if products != nil {
		err := s.repo.AddRows(ctx, *i, rows, products)
		if err == nil {
			i.Attempts = 1
		}
		if !errors.Is(err, repository.ErrImportBatch) {
			return err
		}
	}

	rows = nil
	for _, n := range positions {
		if time.Now().Round(0).Sub(saved) > importStall {
			return repository.ErrImportLeaseLost
		}
		row, err := s.addRow(ctx, *i, n, plan[n], made)
		if err != nil {
			// Keep what this batch did add on record.
			if len(rows) > 0 {
				if saveErr := s.repo.SaveRows(context.WithoutCancel(ctx), *i, rows); saveErr == nil {
					i.Attempts = 1
				}
			}
			return err
		}
		rows = append(rows, row)
	}
	if err := s.repo.SaveRows(ctx, *i, rows); err != nil {
		return err
	}
	i.Attempts = 1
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

// plannedRow is what becomes of a row. add is true for one whose product is
// still to be added.
func plannedRow(id int64, position int, r ImportRow, made map[string]int) (out domain.ProductImportRow, add bool) {
	out = importedRow(position, r)
	if product, ok := made[importRowKey(id, position)]; ok {
		out.Outcome, out.Reason, out.ProductID = domain.ImportRowCreated, "", product
		return out, false
	}
	switch r.Outcome {
	case ImportUpdate: // not among the changes that were approved
		out.Outcome, out.Reason = domain.ImportRowSkipped, "This product changed after you checked the file. It is left as it is."
	case ImportSkip:
		out.Outcome = domain.ImportRowSkipped
	case ImportError:
		out.Outcome = domain.ImportRowFailed
	default:
		out.Outcome = domain.ImportRowCreated
		return out, true
	}
	return out, false
}

func (s *ProductImports) addRow(ctx context.Context, i domain.ProductImport, position int, r ImportRow, made map[string]int) (domain.ProductImportRow, error) {
	out, add := plannedRow(i.ID, position, r, made)
	if !add {
		return out, nil
	}
	p := *r.product
	p.RequestKey = importRowKey(i.ID, position)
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
	began := time.Now()
	for last := -1; ; {
		next, more, err := s.repo.RestoreBatch(ctx, *i, last, importBatch)
		if err != nil {
			return err
		}
		if !more {
			break
		}
		last = next
		i.Attempts = 1
		if err := s.yield(ctx, *i, began); err != nil {
			return err
		}
	}
	for from := 0; from < i.Total; from += undoBatch {
		if err := s.repo.UndoBatch(ctx, *i, from, min(from+undoBatch, i.Total)); err != nil {
			return err
		}
		i.Attempts = 1
		if err := s.yield(ctx, *i, began); err != nil {
			return err
		}
	}
	return s.repo.CountCreated(ctx, *i)
}
