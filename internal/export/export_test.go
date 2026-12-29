package export

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/currency"
)

func TestZip(t *testing.T) {
	now := time.Date(2026, 12, 8, 20, 0, 0, 0, time.UTC)
	var buf bytes.Buffer
	e := NewWriter(&buf, "Rivera  Coffee", now, currency.Locale{})
	for _, err := range []error{
		e.File("customers", []string{"id", "first_name", "notes"}),
		e.Row([]string{"1", "Carl", "=HYPERLINK(\"http://evil\")"}),
		e.Row([]string{"2", "Dana, Jr.", "multi\nline"}),
		e.File("invoice_payments", []string{"id", "amount"}),
		e.Row([]string{"9", "-12.50"}),
		e.File("ratings", []string{"id"}),
		e.Close(),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	data := buf.Bytes()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		rc.Close()
		files[f.Name] = string(b)
	}
	if len(files) != 4 {
		t.Fatalf("files %v", keys(files))
	}
	rows, err := csv.NewReader(strings.NewReader(files["customers.csv"])).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if rows[0][1] != "first_name" || rows[1][2] != "'=HYPERLINK(\"http://evil\")" || rows[2][1] != "Dana, Jr." || rows[2][2] != "multi\nline" {
		t.Errorf("customers %q", rows)
	}
	if !strings.Contains(files["invoice_payments.csv"], "9,-12.50,USD\n") {
		t.Errorf("negative amounts stay numbers: %q", files["invoice_payments.csv"])
	}
	if files["ratings.csv"] != "id\n" {
		t.Errorf("empty table still has its header: %q", files["ratings.csv"])
	}
	readme := files["README.txt"]
	for _, want := range []string{"Rivera Coffee", "customers.csv: 2 rows", "ratings.csv: 0 rows", "Social Security numbers are not included"} {
		if !strings.Contains(readme, want) {
			t.Errorf("README missing %q:\n%s", want, readme)
		}
	}
}

// Rows go out as they come in: what the writer keeps doesn't grow with the
// number of rows, and until Close the output is not a ZIP anyone can open.
func TestWriterKeepsNoRows(t *testing.T) {
	var out tail
	e := NewWriter(&out, "Rivera Coffee", time.Now(), currency.Locale{})
	if err := e.File("stock_movements", []string{"id", "note"}); err != nil {
		t.Fatal(err)
	}
	const rows = 200_000
	start := liveHeap()
	for i := range rows {
		// The number makes each note different, so rows can't share memory.
		if err := e.Row([]string{strconv.Itoa(i), fmt.Sprintf("counted by hand, note %d, %x", i, i*7919)}); err != nil {
			t.Fatal(err)
		}
	}
	grew := liveHeap() - start
	t.Logf("%d rows: %d bytes sent, live heap grew %d bytes", rows, out.n, grew)
	if grew > 4<<20 {
		t.Errorf("the writer holds %d bytes after %d rows", grew, rows)
	}
	if out.n < rows {
		t.Errorf("only %d bytes were sent before Close", out.n)
	}
	if bytes.Contains(out.last, []byte("PK\x05\x06")) {
		t.Error("the ZIP directory was written before Close")
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out.last, []byte("PK\x05\x06")) {
		t.Error("Close must write the ZIP directory")
	}
}

// A failed write stops the export instead of being passed over.
func TestWriterReportsFailedWrites(t *testing.T) {
	e := NewWriter(failing{}, "Rivera Coffee", time.Now(), currency.Locale{})
	err := e.File("customers", []string{"id"})
	for i := 0; err == nil && i < 1_000_000; i++ {
		err = e.Row([]string{strconv.Itoa(i * 7919)})
	}
	if !errors.Is(err, errFull) {
		t.Fatalf("got %v, want the write error", err)
	}
}

var errFull = errors.New("connection gone")

type failing struct{}

func (failing) Write([]byte) (int, error) { return 0, errFull }

// tail counts what is written and keeps only the end of it.
type tail struct {
	n    int
	last []byte
}

func (w *tail) Write(p []byte) (int, error) {
	w.n += len(p)
	w.last = append(w.last, p...)
	if extra := len(w.last) - 1024; extra > 0 {
		w.last = append([]byte(nil), w.last[extra:]...)
	}
	return len(p), nil
}

func liveHeap() int64 {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc)
}

func TestCellAndSlug(t *testing.T) {
	for in, want := range map[string]string{"-5": "-5", "3.10": "3.10", "-x": "'-x", "@me": "'@me", "+1 555": "'+1 555", "plain": "plain", "": ""} {
		if got := Cell(in); got != want {
			t.Errorf("Cell(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"Rivera Coffee & Co.": "rivera-coffee-co", "  !!": "", "Kim's Tools 24/7": "kim-s-tools-24-7"} {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// Files with amounts gain a last column naming their currency (#1336).
// AumKeeper's own plan prices stay in dollars.
func TestWriterNamesTheCurrency(t *testing.T) {
	for _, tc := range []struct {
		in     currency.Locale
		code   string
		readme string
	}{
		{currency.Locale{}, "USD", "Money is in dollars, or in cents where a column name ends in cents; times are UTC."},
		{currency.Locale{Country: "NP", Currency: "NPR"}, "NPR", "Money is in NPR, or in hundredths of NPR"},
	} {
		var buf bytes.Buffer
		e := NewWriter(&buf, "Himal", time.Now(), tc.in)
		header := []string{"total"}
		for _, err := range []error{
			e.File("orders", header), e.Row([]string{"5.00"}),
			e.File("plan_orders", []string{"unit_price_cents"}), e.Row([]string{"6900"}),
			e.File("customers", []string{"id"}), e.Row([]string{"1"}),
			e.Close(),
		} {
			if err != nil {
				t.Fatal(err)
			}
		}
		zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
		if err != nil {
			t.Fatal(err)
		}
		files := map[string]string{}
		for _, f := range zr.File {
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(rc)
			rc.Close()
			files[f.Name] = string(b)
		}
		for name, want := range map[string]string{
			"orders.csv":      "total,currency\n5.00," + tc.code + "\n",
			"plan_orders.csv": "unit_price_cents,currency\n6900,USD\n",
			"customers.csv":   "id\n1\n",
		} {
			if files[name] != want {
				t.Errorf("%s %s = %q, want %q", tc.code, name, files[name], want)
			}
		}
		if !strings.Contains(files["README.txt"], tc.readme) {
			t.Errorf("%s README: %s", tc.code, files["README.txt"])
		}
		if len(header) != 1 || header[0] != "total" {
			t.Error("the caller's header must not change")
		}
	}
}

// A case line of a purchase order counts and costs cases (#1743), which its
// column names don't say.
func TestReadmeExplainsCaseLines(t *testing.T) {
	var buf bytes.Buffer
	w := NewWriter(&buf, "Corner shop", time.Now(), currency.Locale{})
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	f, err := zr.Open("README.txt")
	if err != nil {
		t.Fatal(err)
	}
	readme, err := io.ReadAll(f)
	if err != nil || !strings.Contains(string(readme), "with pack_units above 1 counts cases of that many units, and its unit_cost_cents is the cost of one case") {
		t.Errorf("README: %s, %v", readme, err)
	}
}
