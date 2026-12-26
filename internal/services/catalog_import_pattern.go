package services

// Rows whose mistakes cancel out (#1420). A comma too many and one too few
// on the same line of a CSV file leave it with as many values as the
// headings, so it passes the check that refuses damaged files: under
// name,price,stock,notes the line "TV,2,99,5" reads as a price of 2 and 99
// in stock. Such a row still looks unlike the rest of its file, or unlike
// the product in the catalog. It is pointed out on the check page with the
// reason, never refused: many such rows are right, and the owner decides.

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/sheetimport"
)

var (
	// bareNumber is a cell that holds only a number, as "5", "250" or "2,99".
	bareNumber = regexp.MustCompile(`^[-+]?\d+(?:[.,]\d+)*$`)
	// codeHeading is a column of codes, where a number among words is usual.
	codeHeading = regexp.MustCompile(`(?i)sku|code|upc|ean|gtin|isbn|barcode|\bid\b|number|\bno\b|#|size|option|variant|qty|quantity|stock|price|cost|weight|grams`)
)

// fewAgainst reports whether odd is few enough, beside three or more usual
// ones, to be the exception to a pattern: one, or at most one for every
// share of the usual ones. Fewer exceptions keep the notes short enough to
// be read.
func fewAgainst(odd, usual, share int) bool {
	return odd > 0 && usual >= 3 && odd <= max(1, usual/share)
}

// fewRows is how many rows one pattern may point out one by one. More are
// usual, not mistakes: a spreadsheet saved as CSV writes 3.00 as 3, so a
// shop with some whole prices has one on every few rows (review of #1776).
// They are then one line in the file's notes, with the first lines named.
const fewRows = 5

// patternDoubts says, by line of the file, why a CSV row breaks its own
// file's pattern: a whole price or cost where nearly all have cents, or a
// number in a column that otherwise holds words. A pattern broken by more
// than fewRows rows is one note on t instead, and only a row that breaks
// both kinds of pattern, as a split price does, is still pointed out. A
// workbook's cells can't move, so it has none, and neither has a
// register's or shop's own export, which quotes what it writes. t is read
// and tidied; body is the rows under the headings as they are in the file,
// names the columns' names, and mapped the columns read as a figure or a
// code.
func patternDoubts(t *importTable, body []sheetimport.Row, names []string, mapped map[int]bool) map[int]string {
	if t.source != "" {
		return nil
	}
	csv := false
	for _, r := range body {
		csv = csv || r.Width > 0
	}
	if !csv {
		return nil
	}
	// A pattern: the lines that break it, why each one does, the note for
	// many of them, and its kind, so that a row breaking two kinds stands out.
	type pattern struct {
		kind  int
		lines []int
		why   map[int]string
		note  func(lines string) string
	}
	const wholeAmount, numberInWords = 1, 2
	var patterns []pattern
	// A whole amount among amounts with cents.
	for _, f := range []struct{ field, word string }{{"price", "price"}, {"cost", "cost"}} {
		c, ok := t.cols[f.field]
		if !ok {
			continue
		}
		cents, whole := 0, []int{}
		for n, rec := range t.body {
			v := rec[c]
			if t.skipped[n] != "" || v == "" {
				continue
			}
			if _, err := strconv.ParseFloat(v, 64); err != nil {
				continue
			}
			if strings.Contains(v, ".") {
				cents++
			} else {
				whole = append(whole, n)
			}
		}
		if !fewAgainst(len(whole), cents, 10) {
			continue
		}
		p := pattern{kind: wholeAmount, why: map[int]string{}, note: func(lines string) string {
			return fmt.Sprintf("%d %ss in your file have no cents, though most have them, for example on %s. A spreadsheet saved as CSV writes 3.00 as 3, and then they are right. If one should be 2.99 or the like, a comma may have split it, and the values after it are in the wrong columns.", len(whole), f.word, lines)
		}}
		for _, n := range whole {
			p.lines = append(p.lines, t.lines[n])
			p.why[t.lines[n]] = fmt.Sprintf("Its %s, %s, has no cents, though nearly every %s in your file has them. If it should be %s.99 or the like, a comma may have split it, and the values after it are then in the wrong columns.", f.word, t.body[n][c], f.word, t.body[n][c])
		}
		patterns = append(patterns, p)
	}
	// A number in a column of words.
	for c := range len(names) {
		if mapped[c] || codeHeading.MatchString(names[c]) {
			continue
		}
		words, numbers := 0, []sheetimport.Row{}
		for _, r := range body {
			if c >= len(r.Cells) || r.Cells[c] == "" {
				continue
			}
			if bareNumber.MatchString(r.Cells[c]) {
				numbers = append(numbers, r)
			} else {
				words++
			}
		}
		if !fewAgainst(len(numbers), words, 4) {
			continue
		}
		p := pattern{kind: numberInWords, why: map[int]string{}, note: func(lines string) string {
			return fmt.Sprintf("%d rows have a number in “%s”, where most rows have words, for example on %s. If you didn't expect that, a comma too many or too few on those lines moves values into the wrong columns.", len(numbers), names[c], lines)
		}}
		for _, r := range numbers {
			p.lines = append(p.lines, r.Line)
			p.why[r.Line] = fmt.Sprintf("It has %s in “%s”, where the other rows have words. A comma too many or too few on this line moves values into the wrong columns.", r.Cells[c], names[c])
		}
		patterns = append(patterns, p)
	}
	kinds := map[int]int{} // by line, the kinds of pattern it breaks
	for _, p := range patterns {
		for _, l := range p.lines {
			kinds[l] |= p.kind
		}
	}
	out := map[int]string{}
	for _, p := range patterns {
		few := len(p.lines) <= fewRows
		if !few {
			t.notes = append(t.notes, p.note(someLines(p.lines)))
		}
		for _, l := range p.lines {
			if out[l] == "" && (few || kinds[l] == wholeAmount|numberInWords) {
				out[l] = p.why[l]
			}
		}
	}
	return out
}

// someLines names the first three of a file's lines: "lines 4, 9 and 12".
func someLines(lines []int) string {
	var s []string
	for _, l := range lines[:min(len(lines), 3)] {
		s = append(s, strconv.Itoa(l))
	}
	switch len(s) {
	case 1:
		return "line " + s[0]
	case 2:
		return "lines " + s[0] + " and " + s[1]
	}
	return "lines " + strings.Join(s[:len(s)-1], ", ") + " and " + s[len(s)-1]
}

// farFrom reports an amount that differs from another by 30% of the larger
// or more. That is a lower bar than the bold on a change to a product (more
// than half the smaller): a price of 2.99 read as 2 is a third lower.
func farFrom(was, now float64) bool {
	return was > 0 && now > 0 && math.Abs(now-was) >= 0.3*math.Max(was, now)
}

// catalogDoubt says why a row's price or cost is far from that of the
// product it names in the catalog, when the import doesn't change it: a
// change is shown, in bold when it is that large.
func catalogDoubt(old, file domain.Product, read func(string) bool, change *domain.ImportChange) string {
	for _, f := range []struct {
		field, word string
		was, now    float64
		changed     bool
	}{
		{"price", "price", old.Price, file.Price, change != nil && change.Price != nil},
		{"cost", "cost", old.Cost, file.Cost, change != nil && change.Cost != nil},
	} {
		if read(f.field) && !f.changed && farFrom(f.was, f.now) {
			return fmt.Sprintf("Its %s here is %.2f, far from %.2f for %s in your catalog. Check that the values on this line are in the right columns.", f.word, f.now, f.was, old.Name)
		}
	}
	return ""
}
