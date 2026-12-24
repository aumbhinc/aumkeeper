package services

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/sheetimport"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func newImports(pool *pgxpool.Pool) *ProductImports {
	repos := repository.New(pool)
	return NewProductImports(repository.NewProductImportRepository(repos), NewProductService(repository.NewProductRepository(repos)))
}

// manyProducts is a list of n products with 2 units each.
func manyProducts(n int, price string) string {
	var b strings.Builder
	b.WriteString("SKU,Name,Price,On hand,UPC\n")
	for k := range n {
		fmt.Fprintf(&b, "S-%d,Product %d,%s,2,%d\n", k, k, price, 400000000000+k)
	}
	return b.String()
}

// exactly checks that a business has n products of the import, each with its
// one opening movement, one barcode and one line of history.
func exactly(t *testing.T, ctx context.Context, pool *pgxpool.Pool, ws, n int) {
	t.Helper()
	var products, names, units, moves, codes, events int
	if err := pool.QueryRow(ctx, `SELECT count(*), count(DISTINCT name), COALESCE(sum(stock_quantity), 0),
		(SELECT count(*) FROM stock_movements WHERE workspace_id = $1), (SELECT count(*) FROM product_codes WHERE workspace_id = $1),
		(SELECT count(*) FROM product_events WHERE workspace_id = $1) FROM products WHERE workspace_id = $1`, ws).Scan(&products, &names, &units, &moves, &codes, &events); err != nil {
		t.Fatal(err)
	}
	if products != n || names != n || units != 2*n || moves != n || codes != n || events != n {
		t.Fatalf("%d products, %d names, %d units, %d movements, %d barcodes, %d events; want %d products", products, names, units, moves, codes, events, n)
	}
}

// A product added in a batch is stored exactly as one added on its own.
func TestImportBatchAddsWhatOneAtATimeDoes(t *testing.T) {
	ctx, pool, ws, other := importTestDB(t)
	s := newImports(pool)
	src := "SKU,Name,Price,Unit Cost,On hand,UPC,Category,Vendor,Family,Variant,Description,Brand\n" +
		"a-1,Tea,2.99,1.005,12,400000000001,Drinks,Acme,,,Green tea,Leaf\n" +
		"a-2,Cup,0.1,0,0,,,,Cups,Red,,\n" +
		"a-3,Cup,1234567.89,0.07,3,\"400000000002, 400000000003\",,,cups,Blue,,\n" +
		",Café crème ☕,19.95,3.333,1,,Ünique,Müller & Co,,,\"two\nlines\",\n" +
		"a-5,Plate,,,1000000000,,,,,,,\n"
	started := startImport(t, ctx, s, ws, src)
	work(t, ctx, s)
	if i := getImport(t, ctx, s, ws, started.ID); i.Created != 5 || i.Status != domain.ImportDone {
		t.Fatalf("%+v", i)
	}
	single := startImport(t, ctx, s, other, src)
	i, err := s.repo.Claim(ctx, "one by one")
	if err != nil || i.ID != single.ID {
		t.Fatalf("%+v %v", i, err)
	}
	plan, err := s.Review(ctx, i)
	if err != nil {
		t.Fatal(err)
	}
	for n, r := range plan.Rows {
		if row, err := s.addRow(ctx, i, n, r, nil); err != nil || row.Outcome != domain.ImportRowCreated {
			t.Fatalf("row %d: %+v %v", n, row, err)
		}
	}
	stored := func(ws int) (out []string) {
		t.Helper()
		rows, err := pool.Query(ctx, `
			SELECT (to_jsonb(p) - ARRAY['id', 'workspace_id', 'family_id', 'created_at', 'updated_at', 'request_key', 'sku'])::text
				|| CASE WHEN p.sku LIKE 'SKU-%' THEN 'generated' ELSE p.sku END || (p.updated_at = p.created_at)::text || COALESCE(f.name, '')
				|| (SELECT COALESCE(string_agg(c.kind || c.code || COALESCE(c.pack_id, 0), ',' ORDER BY c.code), '') FROM product_codes c WHERE c.product_id = p.id AND c.workspace_id = $1)
				|| (SELECT COALESCE(string_agg((to_jsonb(m) - ARRAY['id', 'workspace_id', 'product_id', 'created_at'])::text, ','), '') FROM stock_movements m WHERE m.product_id = p.id AND m.workspace_id = $1)
				|| (SELECT string_agg((to_jsonb(e) - ARRAY['id', 'workspace_id', 'product_id', 'created_at'])::text, ',') FROM product_events e WHERE e.product_id = p.id AND e.workspace_id = $1)
			FROM products p LEFT JOIN product_families f ON f.id = p.family_id WHERE p.workspace_id = $1 ORDER BY p.id`, ws)
		if err != nil {
			t.Fatal(err)
		}
		if out, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			t.Fatal(err)
		}
		return out
	}
	batch, one := stored(ws), stored(other)
	if len(batch) != 5 || len(one) != 5 {
		t.Fatalf("%d and %d products", len(batch), len(one))
	}
	for n := range batch {
		if batch[n] != one[n] {
			t.Errorf("product %d\nin a batch %s\non its own %s", n, batch[n], one[n])
		}
	}
}

// One row of a batch that can't be added gets its reason; the others are in.
func TestImportBatchWithOneRefusedRow(t *testing.T) {
	ctx, pool, ws, _ := importTestDB(t)
	s := newImports(pool)
	i := startImport(t, ctx, s, ws, "SKU,Name,UPC\nA1,Tea,\nA2,Cup,A1\nA3,Mug,\n") // Cup's barcode is Tea's SKU
	work(t, ctx, s)
	i = getImport(t, ctx, s, ws, i.ID)
	left, err := s.Problems(ctx, ws, i.ID, 10)
	if err != nil || i.Created != 2 || i.Skipped != 1 || len(left) != 1 || left[0].Name != "Cup" || !strings.Contains(left[0].Reason, "already used by Tea") {
		t.Fatalf("%+v %+v %v", i, left, err)
	}
}

// The app is stopped in the middle, again and again, while it adds, changes,
// changes back and removes products. Nothing is done twice or left out.
func TestLargeImportContinuesAfterRestarts(t *testing.T) {
	ctx, pool, ws, _ := importTestDB(t)
	const n = 1000
	// Stops the worker each time it has got on by 150 rows or more.
	restarts := 0
	finish := func(id int64) domain.ProductImport {
		t.Helper()
		for range 50 {
			before := getImport(t, ctx, newImports(pool), ws, id)
			run, stop := context.WithCancel(ctx)
			over := make(chan struct{})
			go func() {
				defer close(over)
				for run.Err() == nil {
					i, err := newImports(pool).Get(ctx, ws, id)
					if err == nil && i.Processed()+i.Restored+i.Removed-before.Processed()-before.Restored-before.Removed >= 150 {
						stop()
					}
				}
			}()
			newImports(pool).Work(run) // a new process each time
			if run.Err() != nil {
				restarts++
			}
			stop()
			<-over
			if i := getImport(t, ctx, newImports(pool), ws, id); !i.Active() {
				return i
			}
		}
		t.Fatalf("it never finished: %+v", getImport(t, ctx, newImports(pool), ws, id))
		return domain.ProductImport{}
	}
	s := newImports(pool)
	added := startImport(t, ctx, s, ws, manyProducts(n, "2.99"))
	if i := finish(added.ID); i.Status != domain.ImportDone || i.Created != n || i.Attempts > maxImportAttempts {
		t.Fatalf("%+v", i)
	}
	exactly(t, ctx, pool, ws, n)
	id, err := s.Upload(ctx, ws, domain.User{}, "new.csv", strings.NewReader(manyProducts(n, "3.09")))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetUpdates(ctx, getImport(t, ctx, s, ws, id), map[string]bool{"price": true}); err != nil {
		t.Fatal(err)
	}
	i := getImport(t, ctx, s, ws, id)
	r, err := s.Review(ctx, i)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(ctx, i, i.Revision, r.Digest()); err != nil {
		t.Fatal(err)
	}
	events := func(like string, price string) {
		t.Helper()
		var at, lines int
		if err := pool.QueryRow(ctx, `SELECT count(*), (SELECT count(*) FROM product_events WHERE workspace_id = $1 AND summary LIKE $2) FROM products WHERE workspace_id = $1 AND price = $3::text::numeric`,
			ws, like, price).Scan(&at, &lines); err != nil || at != n || lines != n {
			t.Fatalf("%d at %s, %d changes in their history, %v", at, price, lines, err)
		}
	}
	if i = finish(id); i.Updated != n || i.Processed() != n {
		t.Fatalf("%+v", i)
	}
	events("Price 2.99 → 3.09%", "3.09")
	if err := s.Undo(ctx, ws, id); err != nil {
		t.Fatal(err)
	}
	if i = finish(id); i.Restored != n || i.Status != domain.ImportUndone {
		t.Fatalf("%+v", i)
	}
	events("Price 3.09 → 2.99%", "2.99")
	// Every edit moves updated_at; without the edits the products are as
	// they were added.
	if _, err := pool.Exec(ctx, `UPDATE products SET updated_at = created_at`); err != nil {
		t.Fatal(err)
	}
	if err := s.Undo(ctx, ws, added.ID); err != nil {
		t.Fatal(err)
	}
	if i = finish(added.ID); i.Removed != n || i.Created != n {
		t.Fatalf("%+v", i)
	}
	exactly(t, ctx, pool, ws, 0)
	if restarts < 4 {
		t.Fatalf("only %d restarts", restarts)
	}
}

// Two machines work at the same time, and one is taken for dead again and
// again while it still runs, so both work on the same import.
func TestLargeImportWithTwoWorkers(t *testing.T) {
	ctx, pool, ws, other := importTestDB(t)
	const n = 2000
	s := newImports(pool)
	a, b := startImport(t, ctx, s, ws, manyProducts(n, "2.99")), startImport(t, ctx, s, other, manyProducts(n, "2.99"))
	run, stop := context.WithTimeout(ctx, 2*time.Minute)
	defer stop()
	var workers sync.WaitGroup
	for range 2 {
		workers.Go(func() { newImports(pool).Run(run, 5*time.Millisecond) })
	}
	taken := 0
	for run.Err() == nil {
		i, j := getImport(t, ctx, s, ws, a.ID), getImport(t, ctx, s, other, b.ID)
		if !i.Active() && !j.Active() {
			break
		}
		if taken < 10 {
			tag, err := pool.Exec(ctx, `UPDATE product_imports SET lease_until = NOW() - interval '1 second' WHERE id = $1 AND status = 'running' AND created > 0`, a.ID)
			if err != nil {
				t.Fatal(err)
			}
			taken += int(tag.RowsAffected())
		}
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	workers.Wait()
	for _, x := range []struct {
		ws int
		id int64
	}{{ws, a.ID}, {other, b.ID}} {
		if i := getImport(t, ctx, s, x.ws, x.id); i.Status != domain.ImportDone || i.Created != n || i.Processed() != n {
			t.Fatalf("%+v", i)
		}
		exactly(t, ctx, pool, x.ws, n)
	}
	if taken < 3 {
		t.Fatalf("the import was taken over only %d times", taken)
	}
}

// With one machine, another business's small import doesn't wait for a large
// one to finish, and the large one goes on after it.
func TestSmallImportDoesNotWaitForALargeOne(t *testing.T) {
	ctx, pool, ws, other := importTestDB(t)
	defer func(d time.Duration) { importTurn = d }(importTurn)
	importTurn = 0
	s := newImports(pool)
	large := startImport(t, ctx, s, ws, manyProducts(1000, "2.99"))
	work(t, ctx, s) // nobody waits, so it isn't interrupted
	exactly(t, ctx, pool, ws, 1000)
	if err := s.Undo(ctx, ws, large.ID); err != nil {
		t.Fatal(err)
	}
	small := startImport(t, ctx, s, other, manyProducts(5, "1.00"))
	// The small one was queued last and has no attempts behind it either.
	for turn := 0; getImport(t, ctx, s, other, small.ID).Status != domain.ImportDone; turn++ {
		if turn == 2 {
			t.Fatal("the small import still waits after two turns")
		}
		work(t, ctx, s)
	}
	if i := getImport(t, ctx, s, ws, large.ID); i.Status != domain.ImportUndoing || i.Removed >= 1000 || i.Attempts != 0 && i.Removed > 0 {
		t.Fatalf("the large import: %+v", i)
	}
	exactly(t, ctx, pool, other, 5)
	for range 100 {
		if !getImport(t, ctx, s, ws, large.ID).Active() {
			break
		}
		if worked, err := s.Work(ctx); err != nil {
			t.Fatal(err)
		} else if !worked {
			time.Sleep(50 * time.Millisecond) // it waits a second behind the others
		}
	}
	if i := getImport(t, ctx, s, ws, large.ID); i.Status != domain.ImportUndone || i.Removed != 1000 {
		t.Fatalf("%+v", i)
	}
}

// Someone else's large file doesn't keep an ordinary one waiting.
func TestOrdinaryFilesDoNotWaitForALargeOne(t *testing.T) {
	done, err := readSlot(context.Background(), largeFile+1)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := readUploaded(ctx, strings.NewReader("name\nTea\n")); err != nil {
		t.Fatalf("an ordinary file: %v", err)
	}
	soon, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := readUploaded(soon, strings.NewReader("name\n"+strings.Repeat("A product with a name\n", largeFile/20))); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a second large file: %v", err)
	}
}

// A file with more products than the limit is refused in plain words, and
// nothing of it is added.
func TestImportRefusesMoreThanTheLimit(t *testing.T) {
	ctx, pool, ws, _ := importTestDB(t)
	s := newImports(pool)
	for _, over := range []int{1, 1000} { // found at the check, and while reading
		id, err := s.Upload(ctx, ws, domain.User{}, "big.csv", strings.NewReader("name\n"+strings.Repeat("Tea\n", MaxUploadRows+over)))
		if err == nil {
			_, err = s.Review(ctx, getImport(t, ctx, s, ws, id))
		}
		if !errors.Is(err, ErrImportFile) || !strings.Contains(err.Error(), "more than 100,000 products") {
			t.Fatalf("%d too many: %v", over, err)
		}
		if id != 0 { // approving it anyway adds nothing
			if err := s.Start(ctx, getImport(t, ctx, s, ws, id), 1, ""); !errors.Is(err, ErrImportFile) {
				t.Fatalf("start: %v", err)
			}
		}
	}
	exactly(t, ctx, pool, ws, 0)
}

// Drafts stored before rows were written one at a time read the same.
func TestStoredImportFileKeepsItsForm(t *testing.T) {
	f := importFile{Others: []string{"Notes"}, Sheet: sheetimport.Sheet{Name: `Stock "A"`, Rows: []sheetimport.Row{
		{Line: 1, Cells: []string{"name", "price"}, Width: 2}, {Line: 3, Cells: []string{"Tea <b>", "2.5"}, Numbers: []bool{false, true}, Joined: 1}}}}
	old, err := packJSON(f)
	if err != nil {
		t.Fatal(err)
	}
	now, err := f.pack()
	if err != nil {
		t.Fatal(err)
	}
	for _, stored := range [][]byte{old, now} {
		if got, err := unpackFile(stored); err != nil || !reflect.DeepEqual(got, f) {
			t.Fatalf("%+v %v", got, err)
		}
		if _, err := unpackFile(stored[:len(stored)/2]); err == nil {
			t.Fatal("half a file was read")
		}
		var back importFile
		if err := unpackJSON(stored, &back); err != nil || !reflect.DeepEqual(back, f) { // the version before this one
			t.Fatalf("%+v %v", back, err)
		}
	}
	damaged := slices.Clone(now)
	damaged[len(damaged)-6] ^= 1 // in the checksum
	if _, err := unpackFile(damaged); err == nil || bytes.Equal(damaged, now) {
		t.Fatal("a damaged file was read")
	}
	empty, _ := importFile{}.pack()
	if got, err := unpackFile(empty); err != nil || len(got.Sheet.Rows) != 0 {
		t.Fatalf("%+v %v", got, err)
	}
}

// An import whose machine crashed gets its turn even while two large ones
// keep taking turns.
func TestCrashedImportDoesNotWaitForever(t *testing.T) {
	ctx, pool, ws, other := importTestDB(t)
	s := newImports(pool)
	var third int
	if err := pool.QueryRow(ctx, `INSERT INTO workspaces (name) VALUES ('Third Store') RETURNING id`).Scan(&third); err != nil {
		t.Fatal(err)
	}
	crashed := startImport(t, ctx, s, ws, "name\nTea\n")
	if i, err := s.repo.Claim(ctx, "dies"); err != nil || i.ID != crashed.ID {
		t.Fatalf("%+v %v", i, err)
	}
	startImport(t, ctx, s, other, "name\nTea\n")
	startImport(t, ctx, s, third, "name\nTea\n")
	sql := func(q string, id int64) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, id); err != nil {
			t.Fatal(err)
		}
	}
	for turn := range 10 {
		if turn == 2 { // its lease ends after both have had a turn
			sql(`UPDATE product_imports SET lease_until = NOW() - interval '1 millisecond' WHERE id = $1`, crashed.ID)
		}
		i, err := s.repo.Claim(ctx, fmt.Sprint("turn ", turn))
		if err != nil {
			t.Fatal(err)
		}
		if i.ID == crashed.ID {
			if turn > 4 {
				t.Fatalf("it waited until turn %d", turn)
			}
			return
		}
		if err := s.repo.Yield(ctx, i); err != nil {
			t.Fatal(err)
		}
		// As if the turn had taken longer than the second it now waits.
		sql(`UPDATE product_imports SET lease_until = NOW() WHERE id = $1`, i.ID)
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("the crashed import never got a turn")
}

// Uploads that are weighed take turns, and a workbook with a hundred
// thousand parts is refused as any other bad file is.
func TestUploadsAreWeighedInTurn(t *testing.T) {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for n := range 100_000 {
		if _, err := z.CreateRaw(&zip.FileHeader{Name: fmt.Sprint(n)}); err != nil {
			t.Fatal(err)
		}
	}
	z.Close()
	if _, err := readUploaded(context.Background(), bytes.NewReader(b.Bytes())); !errors.Is(err, ErrImportFile) || !strings.Contains(err.Error(), "too many parts") {
		t.Fatalf("a workbook of many parts: %v", err)
	}
	done, err := readSlot(context.Background(), 1)
	if err != nil { // also: the refusal above gave its turn back
		t.Fatal(err)
	}
	soon, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := readUploaded(soon, bytes.NewReader(b.Bytes())); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a file was weighed out of turn: %v", err)
	}
	done()
}
