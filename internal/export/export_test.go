package export

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"io"
	"strings"
	"testing"
	"time"
)

func TestZip(t *testing.T) {
	now := time.Date(2026, 12, 8, 20, 0, 0, 0, time.UTC)
	tables := []Table{
		{Name: "customers", Header: []string{"id", "first_name", "notes"}, Rows: [][]string{
			{"1", "Carl", "=HYPERLINK(\"http://evil\")"},
			{"2", "Dana, Jr.", "multi\nline"},
		}},
		{Name: "invoice_payments", Header: []string{"id", "amount"}, Rows: [][]string{{"9", "-12.50"}}},
		{Name: "ratings", Header: []string{"id"}},
	}
	data, err := Zip(tables, "Rivera  Coffee", now)
	if err != nil {
		t.Fatal(err)
	}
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
	if !strings.Contains(files["invoice_payments.csv"], "9,-12.50") {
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
